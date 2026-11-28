package memory

import (
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	bm25K1            = 1.5
	bm25B             = 0.75
	weightTitle       = 2.0
	weightTags        = 1.5
	weightBody        = 1.0
	subTokenWeight    = 0.9
	prefixMatchWeight = 0.7
	minPrefixRunes    = 3
)

func isArabicDiacritic(r rune) bool {
	return (r >= 0x064B && r <= 0x065F) ||
		r == 0x0670 ||
		(r >= 0x06D6 && r <= 0x06ED)
}

// Tokenize splits text into lowercase Unicode letter/number tokens.
// Arabic vowel diacritics (tashkeel) and tatweel (U+0640) are omitted inside
// tokens during indexing/querying without splitting the word or altering stored
// text. Hamza/alef forms, ta-marbuta, and alef-maqsura remain literal.
func Tokenize(s string) []string {
	var tokens []string
	var cur strings.Builder
	inToken := false

	flush := func() {
		if inToken && cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
		inToken = false
	}

	for _, r := range s {
		if r == '\u0640' { // Arabic tatweel: omit without breaking token
			continue
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			cur.WriteRune(unicode.ToLower(r))
			inToken = true
			continue
		}
		if inToken && unicode.Is(unicode.Mn, r) {
			if isArabicDiacritic(r) {
				continue
			}
			cur.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
	return tokens
}

type scoredEntry struct {
	entry     Entry
	score     float64
	createdAt time.Time
}

type fieldCounts struct {
	exact map[string]int
	sub   map[string]int
}

func (fc fieldCounts) exactScore(term string) float64 {
	return float64(fc.exact[term]) + subTokenWeight*float64(fc.sub[term])
}

type indexedDoc struct {
	entry     Entry
	createdAt time.Time
	title     fieldCounts
	tags      fieldCounts
	body      fieldCounts
	docLen    float64
}

// splitMixedAlnum splits a lowercase token along letter/number boundaries
// (keeping combining non-spacing marks attached to their base run) and
// returns deduplicated sub-parts only when the token mixes letters and numbers.
func splitMixedAlnum(tok string) []string {
	const (
		runNone = iota
		runLetter
		runDigit
	)
	var parts []string
	var cur strings.Builder
	curKind := runNone
	hasLetter := false
	hasDigit := false

	flush := func() {
		if cur.Len() > 0 {
			parts = append(parts, cur.String())
			cur.Reset()
		}
	}

	for _, r := range tok {
		var nextKind int
		switch {
		case unicode.IsNumber(r):
			nextKind = runDigit
			hasDigit = true
		case unicode.IsLetter(r):
			nextKind = runLetter
			hasLetter = true
		case unicode.Is(unicode.Mn, r):
			// Keep non-spacing combining marks attached to the active run.
			if curKind != runNone {
				cur.WriteRune(r)
			}
			continue
		default:
			flush()
			curKind = runNone
			continue
		}
		if curKind != runNone && curKind != nextKind {
			flush()
		}
		curKind = nextKind
		cur.WriteRune(r)
	}
	flush()

	if !hasLetter || !hasDigit || len(parts) < 2 {
		return nil
	}

	seen := make(map[string]struct{}, len(parts))
	unique := parts[:0]
	for _, p := range parts {
		if p == tok {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		unique = append(unique, p)
	}
	return unique
}

func indexFieldTokens(texts ...string) (fieldCounts, int) {
	exact := make(map[string]int)
	var sub map[string]int
	total := 0
	for _, text := range texts {
		for _, tok := range Tokenize(text) {
			exact[tok]++
			total++
			for _, part := range splitMixedAlnum(tok) {
				if sub == nil {
					sub = make(map[string]int)
				}
				sub[part]++
			}
		}
	}
	return fieldCounts{exact: exact, sub: sub}, total
}

func expandQueryTerms(query string) []string {
	rawQ := Tokenize(query)
	if len(rawQ) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(rawQ))
	qTerms := make([]string, 0, len(rawQ))
	add := func(term string) {
		if _, dup := seen[term]; dup {
			return
		}
		seen[term] = struct{}{}
		qTerms = append(qTerms, term)
	}
	for _, qt := range rawQ {
		add(qt)
		for _, part := range splitMixedAlnum(qt) {
			add(part)
		}
	}
	return qTerms
}

func countPrefixMatches(exactTF map[string]int, queryTerm string) int {
	total := 0
	for tok, cnt := range exactTF {
		if strings.HasPrefix(tok, queryTerm) {
			total += cnt
			continue
		}
		// Only inspect sub-parts if the full token itself did not start with queryTerm
		// so a mixed token like "qwen3" is never counted twice for "qwe".
		for _, sub := range splitMixedAlnum(tok) {
			if strings.HasPrefix(sub, queryTerm) {
				total += cnt
				break
			}
		}
	}
	return total
}

func (d indexedDoc) exactPseudoTF(term string) float64 {
	return weightTitle*d.title.exactScore(term) +
		weightTags*d.tags.exactScore(term) +
		weightBody*d.body.exactScore(term)
}

func (d indexedDoc) prefixPseudoTF(term string) float64 {
	return weightTitle*float64(countPrefixMatches(d.title.exact, term)) +
		weightTags*float64(countPrefixMatches(d.tags.exact, term)) +
		weightBody*float64(countPrefixMatches(d.body.exact, term))
}

func bm25TFNorm(pseudoTF, docLen, avgdl float64) float64 {
	normFactor := 1.0 - bm25B + bm25B*(docLen/avgdl)
	return (pseudoTF * (bm25K1 + 1.0)) / (pseudoTF + bm25K1*normFactor)
}

func scoreQueryTerm(
	docs []indexedDoc,
	avgdl float64,
	qt string,
	exactTFs, prefixTFs, prefixScores, docScores []float64,
) {
	clear(exactTFs)
	clear(prefixTFs)
	clear(prefixScores)

	allowPrefix := utf8.RuneCountInString(qt) >= minPrefixRunes
	docFreq := 0
	for i := range docs {
		if tf := docs[i].exactPseudoTF(qt); tf > 0 {
			exactTFs[i] = tf
			docFreq++
			continue
		}
		if allowPrefix {
			if tf := docs[i].prefixPseudoTF(qt); tf > 0 {
				prefixTFs[i] = tf
				docFreq++
			}
		}
	}
	if docFreq == 0 {
		return
	}

	nDocs := float64(len(docs))
	idf := math.Log((nDocs-float64(docFreq)+0.5)/(float64(docFreq)+0.5) + 1.0)

	var minExact, maxPrefix float64
	for i := range docs {
		if exactTFs[i] > 0 {
			s := idf * bm25TFNorm(exactTFs[i], docs[i].docLen, avgdl)
			docScores[i] += s
			if minExact == 0 || s < minExact {
				minExact = s
			}
			continue
		}
		if prefixTFs[i] > 0 {
			s := prefixMatchWeight * idf * bm25TFNorm(prefixTFs[i], docs[i].docLen, avgdl)
			prefixScores[i] = s
			if s > maxPrefix {
				maxPrefix = s
			}
		}
	}
	if maxPrefix == 0 {
		return
	}

	scale := 1.0
	if minExact > 0 {
		// Cap prefix matches strictly below the weakest exact match for this term
		// regardless of document length or field weights.
		if capScore := prefixMatchWeight * minExact; maxPrefix > capScore {
			scale = capScore / maxPrefix
		}
	}
	for i, ps := range prefixScores {
		if ps > 0 {
			docScores[i] += ps * scale
		}
	}
}

// SearchEntries ranks entries matching query using field-weighted Okapi BM25
// (k1=1.5, b=0.75; weights title=2.0, tags=1.5, body=1.0), expanding mixed
// letter/number boundaries and falling back to prefix matching for >=3-rune terms.
// Ordering is deterministic: score desc, created_at desc, id asc.
func SearchEntries(entries []Entry, query, kindFilter string, maxResults int) ([]SearchMatch, int) {
	if maxResults <= 0 {
		maxResults = DefaultSearchResults
	}
	if maxResults > MaxSearchResults {
		maxResults = MaxSearchResults
	}

	qTerms := expandQueryTerms(query)
	if len(qTerms) == 0 {
		return []SearchMatch{}, 0
	}

	docs := make([]indexedDoc, 0, len(entries))
	var totalDocLen float64
	for _, e := range entries {
		if kindFilter != "" && string(e.Kind) != kindFilter {
			continue
		}
		titleCounts, titleLen := indexFieldTokens(e.Title)
		tagsCounts, tagsLen := indexFieldTokens(e.Tags...)
		bodyCounts, bodyLen := indexFieldTokens(e.Body)
		dLen := weightTitle*float64(titleLen) + weightTags*float64(tagsLen) + weightBody*float64(bodyLen)
		parsedAt, _ := time.Parse(time.RFC3339, e.CreatedAt)
		docs = append(docs, indexedDoc{
			entry:     e,
			createdAt: parsedAt,
			title:     titleCounts,
			tags:      tagsCounts,
			body:      bodyCounts,
			docLen:    dLen,
		})
		totalDocLen += dLen
	}

	nDocs := len(docs)
	if nDocs == 0 {
		return []SearchMatch{}, 0
	}
	avgdl := totalDocLen / float64(nDocs)
	if avgdl <= 0 {
		avgdl = 1
	}

	docScores := make([]float64, nDocs)
	exactTFs := make([]float64, nDocs)
	prefixTFs := make([]float64, nDocs)
	prefixScores := make([]float64, nDocs)
	for _, qt := range qTerms {
		scoreQueryTerm(docs, avgdl, qt, exactTFs, prefixTFs, prefixScores, docScores)
	}

	scored := make([]scoredEntry, 0, nDocs)
	for i := range docs {
		if docScores[i] > 0 {
			scored = append(scored, scoredEntry{
				entry:     docs[i].entry,
				score:     docScores[i],
				createdAt: docs[i].createdAt,
			})
		}
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		if !scored[i].createdAt.Equal(scored[j].createdAt) {
			return scored[i].createdAt.After(scored[j].createdAt)
		}
		return scored[i].entry.ID < scored[j].entry.ID
	})

	totalMatches := len(scored)
	limit := min(maxResults, totalMatches)
	results := make([]SearchMatch, 0, limit)
	for i := 0; i < limit; i++ {
		e := scored[i].entry
		results = append(results, SearchMatch{
			ID:        e.ID,
			Kind:      e.Kind,
			Title:     e.Title,
			Body:      e.Body,
			Tags:      append([]string(nil), e.Tags...),
			CreatedAt: e.CreatedAt,
			Score:     math.Round(scored[i].score*1e6) / 1e6,
		})
	}
	return results, totalMatches
}

// MarshalSearchResponse builds a SearchResponse whose JSON encoding strictly fits
// within MaxSearchOutputBytes (8 KiB) with UTF-8-safe truncation.
func MarshalSearchResponse(totalMatches int, matches []SearchMatch) (SearchResponse, []byte, error) {
	if matches == nil {
		matches = []SearchMatch{}
	}
	resp := SearchResponse{
		SecurityNotice: SecurityNotice,
		TotalMatches:   totalMatches,
		Returned:       len(matches),
		Truncated:      totalMatches > len(matches),
		Results:        append([]SearchMatch(nil), matches...),
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		return SearchResponse{}, nil, err
	}
	if len(encoded) <= MaxSearchOutputBytes {
		return resp, encoded, nil
	}

	// Step 1: shrink body fields in UTF-8-safe steps before dropping whole matches.
	for _, bodyCap := range []int{512, 256, 128, 64} {
		changed := false
		for i := range resp.Results {
			if len(resp.Results[i].Body) > bodyCap {
				resp.Results[i].Body = truncateUTF8WithEllipsis(resp.Results[i].Body, bodyCap)
				changed = true
			}
		}
		if !changed {
			continue
		}
		resp.Truncated = true
		encoded, err = json.Marshal(resp)
		if err != nil {
			return SearchResponse{}, nil, err
		}
		if len(encoded) <= MaxSearchOutputBytes {
			return resp, encoded, nil
		}
	}

	// Step 2: drop trailing matches until valid JSON fits inside MaxSearchOutputBytes.
	for len(encoded) > MaxSearchOutputBytes && len(resp.Results) > 0 {
		resp.Results = resp.Results[:len(resp.Results)-1]
		resp.Returned = len(resp.Results)
		resp.Truncated = true
		encoded, err = json.Marshal(resp)
		if err != nil {
			return SearchResponse{}, nil, err
		}
	}
	return resp, encoded, nil
}

func truncateUTF8WithEllipsis(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - 3
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

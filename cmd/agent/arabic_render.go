package main

import (
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
)

const arabicReshapeEnv = "NABD_ARABIC_RESHAPE"

// arabicReshapeEnabled reports whether practical Arabic contextual shaping and
// line-level BiDi reordering should be applied to display streams.
//
// Precedence:
//  1. NABD_ARABIC_RESHAPE=1 forces enabled; =0 forces disabled (on any platform).
//  2. Any other value (including empty/invalid) falls back to environment heuristic.
//  3. Default: enabled on Termux unless an SSH session is active.
//
// Note: These environment variables are heuristics and do not prove terminal
// capabilities. Terminals that already perform shaping/BiDi (or SSH clients)
// may require NABD_ARABIC_RESHAPE=0 to avoid double shaping or double reversal.
func arabicReshapeEnabled() bool {
	return arabicReshapeEnabledWithEnv(os.Getenv)
}

func arabicReshapeEnabledWithEnv(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.TrimSpace(getenv(arabicReshapeEnv)) {
	case "1":
		return true
	case "0":
		return false
	}
	if !isTermuxEnv(getenv) {
		return false
	}
	if getenv("SSH_TTY") != "" || getenv("SSH_CLIENT") != "" || getenv("SSH_CONNECTION") != "" {
		return false
	}
	return true
}

// isArabicOrRTLRune reports whether r falls in Arabic blocks or common RTL script ranges.
func isArabicOrRTLRune(r rune) bool {
	return (r >= 0x0600 && r <= 0x06FF) ||
		(r >= 0x0750 && r <= 0x077F) ||
		(r >= 0x08A0 && r <= 0x08FF) ||
		(r >= 0xFB50 && r <= 0xFDFF) ||
		(r >= 0xFE70 && r <= 0xFEFF) ||
		(r >= 0x0590 && r <= 0x05FF) ||
		(r >= 0x0700 && r <= 0x074F)
}

// needsArabicDisplay is the fast-path check after sanitizeForDisplay.
// Non-Arabic/non-RTL text bypasses shaping and BiDi reordering completely.
func needsArabicDisplay(s string) bool {
	for _, r := range s {
		if isArabicOrRTLRune(r) {
			return true
		}
	}
	return false
}

// Arabic Joining_Type classification based on Unicode ArabicShaping.txt. The Urdu letters
// (ٹ ڈ ڑ ں ھ ہ ے) were verified against ArabicShaping-18.0.0 and UnicodeData 18.0.0
// (https://www.unicode.org/Public/UCD/latest/ucd/); the earlier entries are stable across
// Unicode 15.1-18.0.
// Coverage includes standard Arabic letters mapped to Arabic Presentation Forms-B
// (U+FE80..U+FEFC), common extended Arabic-script letters (چ گ پ ژ ک ی ڤ and the Urdu
// letters above) mapped to Presentation Forms-A (U+FB50..U+FDFF), Tatweel (U+0640), and
// Lam-Alef ligatures.
// Extended Arabic-script letters outside this table are preserved at their logical
// codepoints (never dropped).
type arabicJoinType uint8

const (
	joinNone arabicJoinType = iota
	joinRight
	joinDual
	joinCausing
	joinTransparent
)

type arabicGlyphForms struct {
	join     arabicJoinType
	isolated rune
	final    rune
	initial  rune
	medial   rune
}

// arabicFormsTable maps U+0621..U+064A and U+0640 to Unicode Arabic Presentation Forms-B
// (U+FE80..U+FEFC), plus common extended Arabic-script letters (پ چ ژ ڤ ک گ ی) to
// Presentation Forms-A (U+FB56..U+FBFF). Unmapped runes fall back to their original
// logical codepoint.
var arabicFormsTable = map[rune]arabicGlyphForms{
	0x0621: {joinNone, 0xFE80, 0, 0, 0},                   // ء HAMZA
	0x0622: {joinRight, 0xFE81, 0xFE82, 0, 0},             // آ ALEF WITH MADDA ABOVE
	0x0623: {joinRight, 0xFE83, 0xFE84, 0, 0},             // أ ALEF WITH HAMZA ABOVE
	0x0624: {joinRight, 0xFE85, 0xFE86, 0, 0},             // ؤ WAW WITH HAMZA ABOVE
	0x0625: {joinRight, 0xFE87, 0xFE88, 0, 0},             // إ ALEF WITH HAMZA BELOW
	0x0626: {joinDual, 0xFE89, 0xFE8A, 0xFE8B, 0xFE8C},    // ئ YEH WITH HAMZA ABOVE
	0x0627: {joinRight, 0xFE8D, 0xFE8E, 0, 0},             // ا ALEF
	0x0628: {joinDual, 0xFE8F, 0xFE90, 0xFE91, 0xFE92},    // ب BEH
	0x0629: {joinRight, 0xFE93, 0xFE94, 0, 0},             // ة TEH MARBUTA
	0x062A: {joinDual, 0xFE95, 0xFE96, 0xFE97, 0xFE98},    // ت TEH
	0x062B: {joinDual, 0xFE99, 0xFE9A, 0xFE9B, 0xFE9C},    // ث THEH
	0x062C: {joinDual, 0xFE9D, 0xFE9E, 0xFE9F, 0xFEA0},    // ج JEEM
	0x062D: {joinDual, 0xFEA1, 0xFEA2, 0xFEA3, 0xFEA4},    // ح HAH
	0x062E: {joinDual, 0xFEA5, 0xFEA6, 0xFEA7, 0xFEA8},    // خ KHAH
	0x062F: {joinRight, 0xFEA9, 0xFEAA, 0, 0},             // د DAL
	0x0630: {joinRight, 0xFEAB, 0xFEAC, 0, 0},             // ذ THAL
	0x0631: {joinRight, 0xFEAD, 0xFEAE, 0, 0},             // ر REH
	0x0632: {joinRight, 0xFEAF, 0xFEB0, 0, 0},             // ز ZAIN
	0x0633: {joinDual, 0xFEB1, 0xFEB2, 0xFEB3, 0xFEB4},    // س SEEN
	0x0634: {joinDual, 0xFEB5, 0xFEB6, 0xFEB7, 0xFEB8},    // ش SHEEN
	0x0635: {joinDual, 0xFEB9, 0xFEBA, 0xFEBB, 0xFEBC},    // ص SAD
	0x0636: {joinDual, 0xFEBD, 0xFEBE, 0xFEBF, 0xFEC0},    // ض DAD
	0x0637: {joinDual, 0xFEC1, 0xFEC2, 0xFEC3, 0xFEC4},    // ط TAH
	0x0638: {joinDual, 0xFEC5, 0xFEC6, 0xFEC7, 0xFEC8},    // ظ ZAH
	0x0639: {joinDual, 0xFEC9, 0xFECA, 0xFECB, 0xFECC},    // ع AIN
	0x063A: {joinDual, 0xFECD, 0xFECE, 0xFECF, 0xFED0},    // غ GHAIN
	0x0640: {joinCausing, 0x0640, 0x0640, 0x0640, 0x0640}, // ـ TATWEEL
	0x0641: {joinDual, 0xFED1, 0xFED2, 0xFED3, 0xFED4},    // ف FEH
	0x0642: {joinDual, 0xFED5, 0xFED6, 0xFED7, 0xFED8},    // ق QAF
	0x0643: {joinDual, 0xFED9, 0xFEDA, 0xFEDB, 0xFEDC},    // ك KAF
	0x0644: {joinDual, 0xFEDD, 0xFEDE, 0xFEDF, 0xFEE0},    // ل LAM
	0x0645: {joinDual, 0xFEE1, 0xFEE2, 0xFEE3, 0xFEE4},    // م MEEM
	0x0646: {joinDual, 0xFEE5, 0xFEE6, 0xFEE7, 0xFEE8},    // ن NOON
	0x0647: {joinDual, 0xFEE9, 0xFEEA, 0xFEEB, 0xFEEC},    // ه HEH
	0x0648: {joinRight, 0xFEED, 0xFEEE, 0, 0},             // و WAW
	0x0649: {joinRight, 0xFEEF, 0xFEF0, 0, 0},             // ى ALEF MAKSURA
	0x064A: {joinDual, 0xFEF1, 0xFEF2, 0xFEF3, 0xFEF4},    // ي YEH
	0x0679: {joinDual, 0xFB66, 0xFB67, 0xFB68, 0xFB69},    // ٹ TTEH
	0x067E: {joinDual, 0xFB56, 0xFB57, 0xFB58, 0xFB59},    // پ PEH
	0x0686: {joinDual, 0xFB7A, 0xFB7B, 0xFB7C, 0xFB7D},    // چ TCHEH
	0x0688: {joinRight, 0xFB88, 0xFB89, 0, 0},             // ڈ DDAL
	0x0691: {joinRight, 0xFB8C, 0xFB8D, 0, 0},             // ڑ RREH
	0x0698: {joinRight, 0xFB8A, 0xFB8B, 0, 0},             // ژ JEH
	0x06A4: {joinDual, 0xFB6A, 0xFB6B, 0xFB6C, 0xFB6D},    // ڤ VEH
	0x06A9: {joinDual, 0xFB8E, 0xFB8F, 0xFB90, 0xFB91},    // ک KEHEH
	0x06AF: {joinDual, 0xFB92, 0xFB93, 0xFB94, 0xFB95},    // گ GAF
	0x06BA: {joinDual, 0xFB9E, 0xFB9F, 0, 0},              // ں NOON GHUNNA (no initial/medial forms)
	0x06BE: {joinDual, 0xFBAA, 0xFBAB, 0xFBAC, 0xFBAD},    // ھ HEH DOACHASHMEE
	0x06C1: {joinDual, 0xFBA6, 0xFBA7, 0xFBA8, 0xFBA9},    // ہ HEH GOAL
	0x06CC: {joinDual, 0xFBFC, 0xFBFD, 0xFBFE, 0xFBFF},    // ی FARSI YEH
	0x06D2: {joinRight, 0xFBAE, 0xFBAF, 0, 0},             // ے YEH BARREE
}

func lamAlefLigature(alef rune, connectPrev bool) (rune, bool) {
	switch alef {
	case 0x0622: // لآ
		if connectPrev {
			return 0xFEF6, true
		}
		return 0xFEF5, true
	case 0x0623: // لأ
		if connectPrev {
			return 0xFEF8, true
		}
		return 0xFEF7, true
	case 0x0625: // لإ
		if connectPrev {
			return 0xFEFA, true
		}
		return 0xFEF9, true
	case 0x0627: // لا
		if connectPrev {
			return 0xFEFC, true
		}
		return 0xFEFB, true
	default:
		return 0, false
	}
}

func isArabicTransparent(r rune) bool {
	if (r >= 0x064B && r <= 0x065F) || r == 0x0670 || (r >= 0x0610 && r <= 0x061A) ||
		(r >= 0x06D6 && r <= 0x06DC) || (r >= 0x06DF && r <= 0x06E4) ||
		(r >= 0x06E7 && r <= 0x06E8) || (r >= 0x06EA && r <= 0x06ED) {
		return true
	}
	return r == '\u200D' // ZWJ handled transparently if tested directly
}

// isClusterAttachRune reports whether r attaches to the preceding non-whitespace base rune.
// This covers Arabic combining marks/Tashkeel, Unicode Mn/Mc/Me, variation selectors,
// and emoji Fitzpatrick skin-tone modifiers (targeted cluster support, not full UAX #29).
func isClusterAttachRune(r rune) bool {
	if isArabicTransparent(r) {
		return true
	}
	if (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF) {
		return true
	}
	if r >= 0x1F3FB && r <= 0x1F3FF {
		return true
	}
	return unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) || unicode.Is(unicode.Me, r)
}

// clusterRuneEnd returns the exclusive index in runes for the display cluster starting at i.
func clusterRuneEnd(runes []rune, i int) int {
	j := i + 1
	if unicode.IsSpace(runes[i]) {
		return j
	}
	for j < len(runes) && isClusterAttachRune(runes[j]) {
		j++
	}
	return j
}

func runeJoinType(r rune) arabicJoinType {
	if r == '\u200D' {
		return joinCausing
	}
	if isArabicTransparent(r) {
		return joinTransparent
	}
	if entry, ok := arabicFormsTable[r]; ok {
		return entry.join
	}
	return joinNone
}

// effectiveJoinType is runeJoinType adjusted to the presentation forms this renderer can
// actually emit. A Dual_Joining letter that has no initial or medial presentation form
// (currently only U+06BA NOON GHUNNA) cannot connect to the following letter, so it is
// treated as Right_Joining. This keeps its neighbours from choosing connected shapes
// toward a glyph that would render isolated. The logical letter is never changed.
func effectiveJoinType(r rune) arabicJoinType {
	jt := runeJoinType(r)
	if jt == joinDual {
		if entry, ok := arabicFormsTable[r]; ok && (entry.initial == 0 || entry.medial == 0) {
			return joinRight
		}
	}
	return jt
}

func canJoinLeft(j arabicJoinType) bool {
	return j == joinDual || j == joinCausing
}

func canJoinRight(j arabicJoinType) bool {
	return j == joinRight || j == joinDual || j == joinCausing
}

// styledSpan is an internal logical segment with trusted SGR sequence and LTR protection flag.
type styledSpan struct {
	text       string
	sgr        string
	protectLTR bool
}

// styledRune is a single logical rune tagged with its trusted style and protection flag.
type styledRune struct {
	r          rune
	sgr        string
	protectLTR bool
}

// styledCluster is a single display unit (base rune + attached combining marks/Tashkeel)
// with its cached cell width and directional metadata.
type styledCluster struct {
	text       string
	sgr        string
	width      int
	protectLTR bool
	dir        bidiClass
}

type bidiClass uint8

const (
	clsRTL bidiClass = iota
	clsLTR
	clsEN
	clsAN
	clsWS
	clsBracketOpen
	clsBracketClose
	clsNeutral
)

// extractStyleSGR captures the CSI SGR sequences emitted by style.Render on a probe rune.
func extractStyleSGR(style lipgloss.Style) string {
	if isColorDisabled() {
		return ""
	}
	rendered := style.Render("X")
	idx := strings.IndexByte(rendered, 'X')
	if idx <= 0 {
		return ""
	}
	var sgr strings.Builder
	prefix := rendered[:idx]
	for i := 0; i < len(prefix); {
		if prefix[i] == 0x1b && i+1 < len(prefix) && prefix[i+1] == '[' {
			end := i + 2
			for end < len(prefix) && !(prefix[end] >= 0x40 && prefix[end] <= 0x7e) {
				end++
			}
			if end < len(prefix) {
				end++
			}
			seq := prefix[i:end]
			if strings.HasSuffix(seq, "m") {
				sgr.WriteString(seq)
			}
			i = end
			continue
		}
		i++
	}
	return sgr.String()
}

// parseANSIStyledSpans extracts trusted CSI SGR sequences from an already-sanitized
// string styled by Lipgloss into logical styledSpans.
func parseANSIStyledSpans(s string) []styledSpan {
	if s == "" {
		return nil
	}
	var spans []styledSpan
	var cur strings.Builder
	activeSGR := ""

	flush := func() {
		if cur.Len() > 0 {
			spans = append(spans, styledSpan{text: cur.String(), sgr: activeSGR})
			cur.Reset()
		}
	}

	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			end := i + 2
			for end < len(s) && !(s[end] >= 0x40 && s[end] <= 0x7e) {
				end++
			}
			if end < len(s) {
				end++
			}
			seq := s[i:end]
			if strings.HasSuffix(seq, "m") {
				flush()
				if seq == "\x1b[0m" || seq == "\x1b[m" {
					activeSGR = ""
				} else {
					activeSGR += seq
				}
			}
			i = end
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		cur.WriteString(s[i : i+size])
		i += size
	}
	flush()
	return spans
}

// shapeArabicText performs contextual Arabic shaping and Lam-Alef ligature substitution
// on a plain logical string (preserving diacritics and unmapped characters).
func shapeArabicText(s string) string {
	if !needsArabicDisplay(s) {
		return s
	}
	clusters := shapeAndGroupSpans([]styledSpan{{text: s}})
	var b strings.Builder
	b.Grow(len(s))
	for _, c := range clusters {
		b.WriteString(c.text)
	}
	return b.String()
}

// shapeAndGroupSpans runs Arabic contextual shaping across adjacent non-protected runes
// and groups base runes with their following combining marks into styledClusters.
func shapeAndGroupSpans(spans []styledSpan) []styledCluster {
	var runes []styledRune
	for _, sp := range spans {
		for _, r := range sp.text {
			runes = append(runes, styledRune{
				r:          r,
				sgr:        sp.sgr,
				protectLTR: sp.protectLTR,
			})
		}
	}
	if len(runes) == 0 {
		return nil
	}

	n := len(runes)
	joinTypes := make([]arabicJoinType, n)
	for i, sr := range runes {
		if sr.protectLTR {
			joinTypes[i] = joinNone
		} else {
			joinTypes[i] = effectiveJoinType(sr.r)
		}
	}

	prevJoinable := func(idx int) bool {
		for j := idx - 1; j >= 0; j-- {
			if runes[j].protectLTR {
				return false
			}
			jt := joinTypes[j]
			if jt == joinTransparent {
				continue
			}
			return canJoinLeft(jt)
		}
		return false
	}

	nextJoinable := func(idx int) bool {
		for j := idx + 1; j < n; j++ {
			if runes[j].protectLTR {
				return false
			}
			jt := joinTypes[j]
			if jt == joinTransparent {
				continue
			}
			return canJoinRight(jt)
		}
		return false
	}

	shapedRunes := make([]styledRune, 0, n)
	for i := 0; i < n; i++ {
		sr := runes[i]
		if sr.protectLTR {
			shapedRunes = append(shapedRunes, sr)
			continue
		}

		// ZWJ acts solely as a join-causing control and is not emitted as a visible rune.
		// ZWNJ (Joining_Type U) already broke joining above because runeJoinType reports
		// joinNone for it; it is dropped from the visual output only after neighbours
		// have been shaped. Marks that follow it attach to the previous base cluster.
		if sr.r == '\u200D' || sr.r == '\u200C' {
			continue
		}

		// Check Lam-Alef ligature: ل + optional transparent marks + Alef variant.
		if sr.r == 0x0644 {
			j := i + 1
			for j < n && !runes[j].protectLTR && joinTypes[j] == joinTransparent {
				j++
			}
			if j < n && !runes[j].protectLTR {
				if lig, ok := lamAlefLigature(runes[j].r, prevJoinable(i)); ok {
					shapedRunes = append(shapedRunes, styledRune{
						r:          lig,
						sgr:        sr.sgr,
						protectLTR: false,
					})
					for k := i + 1; k < j; k++ {
						if runes[k].r != '\u200D' {
							shapedRunes = append(shapedRunes, runes[k])
						}
					}
					i = j
					continue
				}
			}
		}

		entry, ok := arabicFormsTable[sr.r]
		if !ok {
			shapedRunes = append(shapedRunes, sr)
			continue
		}

		connPrev := canJoinRight(entry.join) && prevJoinable(i)
		connNext := canJoinLeft(entry.join) && nextJoinable(i)

		out := entry.isolated
		switch {
		case connPrev && connNext && entry.medial != 0:
			out = entry.medial
		case connPrev && entry.final != 0:
			out = entry.final
		case connNext && entry.initial != 0:
			out = entry.initial
		}
		if out == 0 {
			out = sr.r
		}
		sr.r = out
		shapedRunes = append(shapedRunes, sr)
	}

	// Group into display clusters (base rune + attached combining marks).
	clusters := make([]styledCluster, 0, len(shapedRunes))
	for i := 0; i < len(shapedRunes); {
		base := shapedRunes[i]
		var cb strings.Builder
		cb.WriteRune(base.r)
		j := i + 1
		// Keep combining marks attached to their non-whitespace base rune when they share
		// protectLTR; never fold marks into whitespace clusters that wrapping may drop.
		if !unicode.IsSpace(base.r) {
			for j < len(shapedRunes) && shapedRunes[j].protectLTR == base.protectLTR && isClusterAttachRune(shapedRunes[j].r) {
				cb.WriteRune(shapedRunes[j].r)
				j++
			}
		}
		text := cb.String()
		clusters = append(clusters, styledCluster{
			text:       text,
			sgr:        base.sgr,
			width:      lipgloss.Width(text),
			protectLTR: base.protectLTR,
			dir:        classifyCluster(base.r, base.protectLTR),
		})
		i = j
	}
	return clusters
}

func classifyCluster(r rune, protectLTR bool) bidiClass {
	// Whitespace is classified first, even inside protected LTR text, so it stays a
	// wrap opportunity. Protected clusters keep LTR ordering in reorderLinePracticalBiDi
	// through their protectLTR flag, not through this class.
	if unicode.IsSpace(r) {
		return clsWS
	}
	if protectLTR {
		return clsLTR
	}
	if r >= 0x0660 && r <= 0x0669 || r >= 0x06F0 && r <= 0x06F9 {
		return clsAN
	}
	if r >= '0' && r <= '9' {
		return clsEN
	}
	switch r {
	case '(', '[', '{':
		return clsBracketOpen
	case ')', ']', '}':
		return clsBracketClose
	}
	if isArabicOrRTLRune(r) {
		return clsRTL
	}
	if unicode.IsLetter(r) {
		return clsLTR
	}
	return clsNeutral
}

// isEuropeanTerminatorRune reports the small set of Bidi_Class ET symbols this renderer
// glues to adjacent digits. The set is intentionally limited; currency signs and the
// rest of ET are not handled. Source: UnicodeData 18.0.0.
func isEuropeanTerminatorRune(r rune) bool {
	switch r {
	case '%', '\u2030', '\u2031', '\u00B0', '\u00B1', '\u066A':
		return true
	}
	return false
}

func mirrorBracketRune(r rune) rune {
	switch r {
	case '(':
		return ')'
	case ')':
		return '('
	case '[':
		return ']'
	case ']':
		return '['
	case '{':
		return '}'
	case '}':
		return '{'
	default:
		return r
	}
}

func matchingBracketRune(open, close rune) bool {
	return (open == '(' && close == ')') ||
		(open == '[' && close == ']') ||
		(open == '{' && close == '}')
}

// detectBaseRTL determines the paragraph/line base direction from the first strong
// directional cluster (RTL vs LTR).
func detectBaseRTL(clusters []styledCluster) bool {
	for _, c := range clusters {
		if c.protectLTR {
			return false
		}
		switch c.dir {
		case clsRTL:
			return true
		case clsLTR:
			return false
		}
	}
	return false
}

// wrapClustersByWidth wraps a shaped logical cluster slice to maxWidth cells using
// lipgloss.Width, breaking at whitespace when possible and otherwise at cluster boundaries.
func wrapClustersByWidth(clusters []styledCluster, maxWidth int) [][]styledCluster {
	if maxWidth <= 0 {
		maxWidth = 1
	}
	if len(clusters) == 0 {
		return [][]styledCluster{nil}
	}

	// Tokenize into alternating non-whitespace words and whitespace runs.
	type token struct {
		clusters []styledCluster
		isSpace  bool
		width    int
	}
	var tokens []token
	for i := 0; i < len(clusters); {
		isSpace := clusters[i].dir == clsWS
		j := i + 1
		w := clusters[i].width
		for j < len(clusters) && (clusters[j].dir == clsWS) == isSpace {
			w += clusters[j].width
			j++
		}
		tokens = append(tokens, token{
			clusters: clusters[i:j],
			isSpace:  isSpace,
			width:    w,
		})
		i = j
	}

	var lines [][]styledCluster
	var cur []styledCluster
	curW := 0
	var pendingSpaces []styledCluster
	pendingSpaceW := 0

	flushLine := func() {
		lines = append(lines, cur)
		cur = nil
		curW = 0
		pendingSpaces = nil
		pendingSpaceW = 0
	}

	appendWordHardWrapped := func(word []styledCluster) {
		for _, c := range word {
			if c.width > 0 && curW > 0 && curW+c.width > maxWidth {
				flushLine()
			}
			cur = append(cur, c)
			curW += c.width
		}
	}

	for _, tok := range tokens {
		if tok.isSpace {
			if curW == 0 && len(lines) > 0 {
				// Drop leading break-whitespace at the start of wrapped lines.
				continue
			}
			pendingSpaces = append(pendingSpaces, tok.clusters...)
			pendingSpaceW += tok.width
			continue
		}

		if curW == 0 {
			// Line starts with leading spaces (only possible on line 0 if input had leading spaces).
			if pendingSpaceW > 0 && pendingSpaceW+tok.width <= maxWidth {
				cur = append(cur, pendingSpaces...)
				curW += pendingSpaceW
			}
			pendingSpaces = nil
			pendingSpaceW = 0

			if tok.width <= maxWidth {
				cur = append(cur, tok.clusters...)
				curW += tok.width
			} else {
				appendWordHardWrapped(tok.clusters)
			}
			continue
		}

		if curW+pendingSpaceW+tok.width <= maxWidth {
			cur = append(cur, pendingSpaces...)
			cur = append(cur, tok.clusters...)
			curW += pendingSpaceW + tok.width
			pendingSpaces = nil
			pendingSpaceW = 0
			continue
		}

		flushLine()
		if tok.width <= maxWidth {
			cur = append(cur, tok.clusters...)
			curW += tok.width
		} else {
			appendWordHardWrapped(tok.clusters)
		}
	}

	if cur != nil || len(lines) == 0 {
		lines = append(lines, cur)
	}
	return lines
}

// reorderLinePracticalBiDi applies practical line-level RTL/LTR visual reordering to a single
// already-wrapped logical line.
//
// Supported:
//   - Pure RTL and mixed RTL/LTR lines with baseRTL direction.
//   - Preserving LTR order of European digits (123, 11s), Arabic-Indic digits (١٢٣),
//     LTR identifiers (NabdCoder), paths (cmd/agent/main.go), and attached flags (--inline).
//   - Paired bracket resolution and mirroring for (), [], {} on the line.
//
// Known limitations (not full UAX #9):
//   - Nested multi-level embeddings/isolates and complex neutral runs not adjacent to strong
//     LTR/RTL runs follow simplified line heuristics.
//   - Brackets split across a line wrap fall back to baseRTL.
func reorderLinePracticalBiDi(clusters []styledCluster, baseRTL bool) []styledCluster {
	n := len(clusters)
	if n == 0 {
		return nil
	}

	out := make([]styledCluster, n)
	copy(out, clusters)

	// Step 1: Identify protected LTR spans, LTR compound tokens (paths like cmd/agent/main.go,
	// numbers like 11s / 3.14 / 10:30, and attached CLI flags like --inline / -v / ./path).
	isLTRToken := make([]bool, n)
	for i := 0; i < n; i++ {
		if out[i].protectLTR || out[i].dir == clsLTR || out[i].dir == clsEN || out[i].dir == clsAN {
			isLTRToken[i] = true
		}
	}

	isNumericConnector := func(r rune) bool {
		return r == '.' || r == ':' || r == '-' || r == '/' || r == ','
	}
	isPathConnector := func(r rune) bool {
		return r == '/' || r == '\\' || r == '.' || r == '_' || r == '-' || r == ':' || r == '@'
	}
	isFlagPrefixRune := func(r rune) bool {
		return r == '-' || r == '/' || r == '\\' || r == '.' || r == '$' || r == '~'
	}
	isStrongOrNumLTR := func(c styledCluster) bool {
		return c.protectLTR || c.dir == clsLTR || c.dir == clsEN || c.dir == clsAN
	}

	// Practical numeric adjacency (not a full UAX #9 W4/W5 implementation):
	//   - A European Terminator (Bidi_Class ET in UnicodeData 18.0.0: % U+0025, U+2030, U+2031,
	//     U+00B0, U+00B1, U+066A) directly adjacent to an EN/AN cluster, or to an already
	//     glued terminator, joins that number's LTR run on either side. Spaces break adjacency.
	//   - '+' (Bidi_Class ES, not ET) is not a terminator. As a project policy it is kept
	//     attached to a following EN/AN number (+966) unless it directly follows another
	//     LTR/number token, which leaves sums such as 1+2 on the existing behavior.
	isNumberCluster := func(c styledCluster) bool {
		return !c.protectLTR && (c.dir == clsEN || c.dir == clsAN)
	}
	isTerminatorCluster := func(c styledCluster) bool {
		if c.protectLTR || c.dir == clsLTR || c.dir == clsEN || c.dir == clsAN || c.dir == clsWS {
			return false
		}
		r, size := utf8.DecodeRuneInString(c.text)
		return size == len(c.text) && isEuropeanTerminatorRune(r)
	}
	for changed := true; changed; {
		changed = false
		for i := 0; i < n; i++ {
			if isLTRToken[i] || !isTerminatorCluster(out[i]) {
				continue
			}
			if (i > 0 && isLTRToken[i-1] && (isNumberCluster(out[i-1]) || isTerminatorCluster(out[i-1]))) ||
				(i+1 < n && (isNumberCluster(out[i+1]) || (isLTRToken[i+1] && isTerminatorCluster(out[i+1])))) {
				isLTRToken[i] = true
				changed = true
			}
		}
	}
	for i := 0; i+1 < n; i++ {
		if isLTRToken[i] || out[i].protectLTR || out[i].text != "+" {
			continue
		}
		if isNumberCluster(out[i+1]) && (i == 0 || !isLTRToken[i-1]) {
			isLTRToken[i] = true
		}
	}

	// Glue path/numeric connectors flanked by LTR/digit tokens.
	changed := true
	for changed {
		changed = false
		for i := 1; i < n-1; i++ {
			if isLTRToken[i] || out[i].dir != clsNeutral {
				continue
			}
			r, _ := utf8.DecodeRuneInString(out[i].text)
			if isLTRToken[i-1] && isLTRToken[i+1] {
				if isPathConnector(r) || isNumericConnector(r) {
					isLTRToken[i] = true
					changed = true
				}
			}
		}
	}

	// Glue attached flag/path prefixes directly preceding an LTR/EN token (e.g., --inline, -v, ./main.go, ../a).
	for i := n - 2; i >= 0; i-- {
		if isLTRToken[i] || out[i].dir != clsNeutral {
			continue
		}
		if !isLTRToken[i+1] {
			continue
		}
		r, _ := utf8.DecodeRuneInString(out[i].text)
		if !isFlagPrefixRune(r) {
			continue
		}
		// Walk backward across contiguous flag/path prefix runes to verify the run
		// starts at start-of-line, whitespace, an opening bracket, or an LTR token.
		start := i
		validStart := false
		for start >= 0 {
			if start == 0 {
				validStart = true
				break
			}
			prev := out[start-1]
			if prev.dir == clsWS || prev.dir == clsBracketOpen || isLTRToken[start-1] {
				validStart = true
				break
			}
			if prev.dir == clsNeutral {
				pr, _ := utf8.DecodeRuneInString(prev.text)
				if isFlagPrefixRune(pr) {
					start--
					continue
				}
			}
			break
		}
		if validStart {
			hasAnchor := false
			for j := i + 1; j < n && isLTRToken[j]; j++ {
				if isStrongOrNumLTR(out[j]) {
					hasAnchor = true
					break
				}
			}
			if hasAnchor {
				for k := start; k <= i; k++ {
					isLTRToken[k] = true
				}
				i = start
			}
		}
	}

	// Glue LTR-flanked paired brackets like foo(bar) where '(' follows an LTR token and
	// the matching ')' closes an LTR-only interior.
	// Step 2: Resolve directional level (false = LTR even level, true = RTL odd level) per cluster.
	isRTL := make([]bool, n)
	for i := 0; i < n; i++ {
		switch {
		case out[i].protectLTR:
			isRTL[i] = false
		case isLTRToken[i]:
			isRTL[i] = false
		case out[i].dir == clsRTL:
			isRTL[i] = true
		case out[i].dir == clsWS || out[i].dir == clsNeutral:
			isRTL[i] = baseRTL
		default:
			isRTL[i] = baseRTL
		}
	}

	// Resolve whitespace/neutral clusters sitting strictly between two LTR tokens to LTR,
	// or strictly between two RTL tokens to RTL (so multi-word Arabic spans stay contiguous
	// even on an LTR-base line like "hello مرحبا بكم world").
	for i := 1; i < n-1; i++ {
		if out[i].dir == clsWS || out[i].dir == clsNeutral {
			j := i + 1
			for j < n && (out[j].dir == clsWS || out[j].dir == clsNeutral) {
				j++
			}
			if j < n {
				if isLTRToken[i-1] && isLTRToken[j] && !isRTL[i-1] && !isRTL[j] {
					for k := i; k < j; k++ {
						isRTL[k] = false
					}
				} else if out[i-1].dir == clsRTL && out[j].dir == clsRTL && isRTL[i-1] && isRTL[j] {
					for k := i; k < j; k++ {
						isRTL[k] = true
					}
				}
			}
			i = j - 1
		}
	}

	// Paired bracket resolution for () [] {} on this line.
	type bracketEntry struct {
		idx int
		r   rune
	}
	var stack []bracketEntry
	for i := 0; i < n; i++ {
		if out[i].protectLTR {
			continue
		}
		r, _ := utf8.DecodeRuneInString(out[i].text)
		switch out[i].dir {
		case clsBracketOpen:
			stack = append(stack, bracketEntry{idx: i, r: r})
		case clsBracketClose:
			matchPos := -1
			for s := len(stack) - 1; s >= 0; s-- {
				if matchingBracketRune(stack[s].r, r) {
					matchPos = s
					break
				}
			}
			if matchPos < 0 {
				isRTL[i] = baseRTL
				continue
			}
			openIdx := stack[matchPos].idx
			stack = stack[:matchPos]

			// Determine bracket direction:
			// 1. If flanked directly on the outside by LTR call syntax (e.g. foo(bar), foo(123)), keep LTR.
			// 2. Else if any RTL exists inside and baseRTL is true, use RTL.
			// 3. Else if interior has strong chars matching baseRTL (or only LTR in LTR base), use that.
			hasInnerRTL := false
			hasInnerLTR := false
			hasInnerNum := false
			for k := openIdx + 1; k < i; k++ {
				if out[k].dir == clsRTL {
					hasInnerRTL = true
				} else if out[k].dir == clsLTR || out[k].protectLTR {
					hasInnerLTR = true
				} else if out[k].dir == clsEN || out[k].dir == clsAN {
					hasInnerNum = true
				}
			}
			pairRTL := baseRTL
			if openIdx > 0 && isLTRToken[openIdx-1] && (hasInnerLTR || hasInnerNum) && !hasInnerRTL {
				pairRTL = false
			} else if baseRTL {
				pairRTL = true
			} else if hasInnerRTL && !hasInnerLTR {
				pairRTL = true
			} else if hasInnerLTR && !hasInnerRTL {
				pairRTL = false
			}
			isRTL[openIdx] = pairRTL
			isRTL[i] = pairRTL
		}
	}
	for _, unclosed := range stack {
		isRTL[unclosed.idx] = baseRTL
	}

	// Mirror brackets that resolved to RTL (odd level).
	for i := 0; i < n; i++ {
		if isRTL[i] && (out[i].dir == clsBracketOpen || out[i].dir == clsBracketClose) {
			r, _ := utf8.DecodeRuneInString(out[i].text)
			mr := mirrorBracketRune(r)
			if mr != r {
				out[i].text = string(mr)
			}
		}
	}

	// Step 3: Build contiguous directional runs and reorder visually.
	type dirRun struct {
		start int
		end   int
		rtl   bool
	}
	var runs []dirRun
	for i := 0; i < n; {
		j := i + 1
		for j < n && isRTL[j] == isRTL[i] {
			j++
		}
		runs = append(runs, dirRun{start: i, end: j, rtl: isRTL[i]})
		i = j
	}

	// Reverse clusters inside every RTL run so the LTR terminal renders each RTL run right-to-left.
	reversedRun := func(r dirRun) []styledCluster {
		seg := make([]styledCluster, r.end-r.start)
		if r.rtl {
			for k := 0; k < len(seg); k++ {
				seg[k] = out[r.end-1-k]
			}
		} else {
			copy(seg, out[r.start:r.end])
		}
		return seg
	}

	visual := make([]styledCluster, 0, n)
	if baseRTL {
		// In an RTL base line, runs themselves are placed right-to-left.
		for idx := len(runs) - 1; idx >= 0; idx-- {
			visual = append(visual, reversedRun(runs[idx])...)
		}
	} else {
		// In an LTR base line, runs stay left-to-right while internal RTL runs are reversed.
		for idx := 0; idx < len(runs); idx++ {
			visual = append(visual, reversedRun(runs[idx])...)
		}
	}

	return visual
}

// formatVisualClusters serializes visual clusters back to a string, coalescing adjacent
// SGR styles and closing any active SGR with \x1b[0m.
func formatVisualClusters(clusters []styledCluster) string {
	if len(clusters) == 0 {
		return ""
	}
	var b strings.Builder
	activeSGR := ""
	for _, c := range clusters {
		if c.sgr != activeSGR {
			if activeSGR != "" {
				b.WriteString("\x1b[0m")
			}
			if c.sgr != "" {
				b.WriteString(c.sgr)
			}
			activeSGR = c.sgr
		}
		b.WriteString(c.text)
	}
	if activeSGR != "" {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

// renderArabicParagraphSpans runs:
//
//	Shape+Cluster -> Width-Measured Wrap (avail) -> Practical Line BiDi Reorder
//
// on a single logical paragraph (no embedded '\n') and returns visual lines <= avail.
//
// One case is deliberate: a grapheme cluster is indivisible. When a single
// cluster is wider than avail (a two-column East Asian ideograph at avail == 1,
// for example) it is emitted alone on its own line, and that line may exceed
// avail. Splitting it would emit half a glyph and dropping it would lose text,
// so the width target yields to cluster integrity in exactly this case. Every
// other line stays <= avail.
func renderArabicParagraphSpans(spans []styledSpan, avail int) []string {
	if avail <= 0 {
		avail = 1
	}
	var normalizedSpans []styledSpan
	for i, sp := range spans {
		if strings.ContainsRune(sp.text, '\t') {
			if normalizedSpans == nil {
				normalizedSpans = append([]styledSpan(nil), spans...)
			}
			normalizedSpans[i].text = expandDisplayTabs(sp.text)
		}
	}
	if normalizedSpans != nil {
		spans = normalizedSpans
	}
	clusters := shapeAndGroupSpans(spans)
	if len(clusters) == 0 {
		return []string{""}
	}
	baseRTL := detectBaseRTL(clusters)
	wrapped := wrapClustersByWidth(clusters, avail)
	out := make([]string, len(wrapped))
	for i, line := range wrapped {
		reordered := reorderLinePracticalBiDi(line, baseRTL)
		lineStr := formatVisualClusters(reordered)
		// Guard against any rare width discrepancy by clamping at cluster boundaries.
		if lipgloss.Width(lineStr) > avail {
			reordered = clampClustersToWidth(reordered, avail, baseRTL)
			lineStr = formatVisualClusters(reordered)
		}
		out[i] = lineStr
	}
	return out
}

// clampClustersToWidth trims visual-order clusters (left to right, as produced by
// reorderLinePracticalBiDi) to at most maxWidth cells at cluster boundaries. In an LTR
// base line the overflow is removed from the visual right, keeping the start of the
// sentence. In an RTL base line the sentence starts at the visual right, so the overflow
// is removed from the visual left instead. Clusters are never split, so combining marks
// stay with their base and every kept cluster keeps its own SGR.
func clampClustersToWidth(clusters []styledCluster, maxWidth int, baseRTL bool) []styledCluster {
	if maxWidth <= 0 {
		return nil
	}
	w := 0
	if baseRTL {
		start := len(clusters)
		for start > 0 {
			c := clusters[start-1]
			if c.width > 0 && w > 0 && w+c.width > maxWidth {
				break
			}
			w += c.width
			start--
		}
		return append([]styledCluster(nil), clusters[start:]...)
	}
	var res []styledCluster
	for _, c := range clusters {
		if c.width > 0 && w > 0 && w+c.width > maxWidth {
			break
		}
		res = append(res, c)
		w += c.width
	}
	return res
}

const displayTabSpaces = "    "

// expandDisplayTabs replaces horizontal tabs with fixed spaces so lipgloss.Width
// matches terminal cell advance and never treats tabs as zero-width.
func expandDisplayTabs(s string) string {
	if !strings.ContainsRune(s, '\t') {
		return s
	}
	return strings.ReplaceAll(s, "\t", displayTabSpaces)
}

// renderArabicStyledText transforms an already-sanitized multi-line string using a base
// lipgloss.Style, wrapping to avail columns while preserving newlines and SGR styles.
// Lines are <= avail except for the single indivisible wide cluster described on
// renderArabicParagraphSpans.
func renderArabicStyledText(sanitized string, style lipgloss.Style, hasStyle bool, avail int) []string {
	if avail <= 0 {
		avail = 1
	}
	sanitized = expandDisplayTabs(sanitized)
	var sgr string
	if hasStyle {
		sgr = extractStyleSGR(style)
	}
	rawLines := strings.Split(sanitized, "\n")
	var allLines []string
	for _, rl := range rawLines {
		if rl == "" {
			allLines = append(allLines, "")
			continue
		}
		if !needsArabicDisplay(rl) {
			plain := rl
			if sgr != "" {
				plain = sgr + rl + "\x1b[0m"
			}
			if lipgloss.Width(plain) <= avail {
				allLines = append(allLines, plain)
			} else {
				allLines = append(allLines, wrapClustersByWidthPlain(plain, avail)...)
			}
			continue
		}
		allLines = append(allLines, renderArabicParagraphSpans([]styledSpan{{text: rl, sgr: sgr}}, avail)...)
	}
	return allLines
}

// wrapClustersByWidthPlain wraps a single ANSI-styled non-Arabic line while respecting
// grapheme clusters and active SGR state.
func wrapClustersByWidthPlain(s string, maxWidth int) []string {
	if maxWidth <= 0 {
		maxWidth = 1
	}
	if lipgloss.Width(s) <= maxWidth {
		return []string{s}
	}
	spans := parseANSIStyledSpans(s)
	var clusters []styledCluster
	for _, sp := range spans {
		runes := []rune(sp.text)
		for i := 0; i < len(runes); {
			j := clusterRuneEnd(runes, i)
			t := string(runes[i:j])
			clusters = append(clusters, styledCluster{
				text:  t,
				sgr:   sp.sgr,
				width: lipgloss.Width(t),
				dir:   classifyCluster(runes[i], true),
			})
			i = j
		}
	}
	wrapped := wrapClustersByWidth(clusters, maxWidth)
	out := make([]string, len(wrapped))
	for i, line := range wrapped {
		out[i] = formatVisualClusters(line)
	}
	return out
}

// wrapIndentedArabic wraps an already-sanitized text with prefix/indent using
// Arabic shaping + width wrapping + line BiDi reordering when arabicReshapeEnabled()
// is active and the line contains Arabic/RTL runes.
func wrapIndentedArabic(prefix, indent, sanitized string, style lipgloss.Style, hasStyle bool, totalWidth int) string {
	if totalWidth <= 0 {
		totalWidth = 80
	}
	pw := lipgloss.Width(prefix)
	iw := lipgloss.Width(indent)
	avail := max(1, totalWidth-max(pw, iw))

	lines := renderArabicStyledText(sanitized, style, hasStyle, avail)
	if len(lines) == 0 {
		return prefix
	}
	var b strings.Builder
	b.WriteString(prefix + lines[0])
	for i := 1; i < len(lines); i++ {
		b.WriteString("\n" + indent + lines[i])
	}
	return b.String()
}

// parseInlineMarkdownSpans splits a single sanitized markdown line into semantic styledSpans,
// protecting `inline code` from Arabic shaping/BiDi reversal while allowing **bold** text
// to shape and reorder. If the line has unmatched backticks, it returns (nil, false) so the
// caller applies a conservative non-transforming fallback.
func parseInlineMarkdownSpans(line string, baseSGR string) ([]styledSpan, bool) {
	// Conservative fallback: if backticks are unbalanced, do not guess code boundaries.
	if strings.Count(line, "`")%2 != 0 {
		return nil, false
	}

	codeSGR := extractStyleSGR(mdInlineCodeStyle)
	boldSGR := extractStyleSGR(lipgloss.NewStyle().Bold(true))

	var spans []styledSpan
	appendBoldAware := func(seg string) {
		if seg == "" {
			return
		}
		matches := boldRegex.FindAllStringSubmatchIndex(seg, -1)
		if len(matches) == 0 {
			spans = append(spans, styledSpan{text: seg, sgr: baseSGR})
			return
		}
		last := 0
		for _, m := range matches {
			if m[0] > last {
				spans = append(spans, styledSpan{text: seg[last:m[0]], sgr: baseSGR})
			}
			inner := seg[m[2]:m[3]]
			sgr := boldSGR
			if baseSGR != "" && sgr != "" {
				sgr = baseSGR + sgr
			} else if sgr == "" {
				sgr = baseSGR
			}
			spans = append(spans, styledSpan{text: inner, sgr: sgr})
			last = m[1]
		}
		if last < len(seg) {
			spans = append(spans, styledSpan{text: seg[last:], sgr: baseSGR})
		}
	}

	codeMatches := inlineCodeRegex.FindAllStringSubmatchIndex(line, -1)
	if len(codeMatches) == 0 {
		appendBoldAware(line)
		return spans, true
	}

	last := 0
	for _, m := range codeMatches {
		if m[0] > last {
			appendBoldAware(line[last:m[0]])
		}
		inner := line[m[2]:m[3]]
		sgr := codeSGR
		if baseSGR != "" && sgr != "" {
			sgr = baseSGR + sgr
		} else if sgr == "" {
			sgr = baseSGR
		}
		spans = append(spans, styledSpan{text: inner, sgr: sgr, protectLTR: true})
		last = m[1]
	}
	if last < len(line) {
		appendBoldAware(line[last:])
	}
	return spans, true
}

// splitByVisualWidthClusters splits a single line into chunks each at most maxWidth
// cells wide according to lipgloss.Width, without separating combining marks from their
// base runes or breaking CSI SGR sequences.
func splitByVisualWidthClusters(s string, maxWidth int) []string {
	if maxWidth <= 0 {
		maxWidth = 1
	}
	if lipgloss.Width(s) <= maxWidth {
		return []string{s}
	}

	var chunks []string
	var cur strings.Builder
	curWidth := 0
	var activeSGR strings.Builder

	flush := func() {
		if cur.Len() == 0 {
			return
		}
		if activeSGR.Len() > 0 {
			cur.WriteString("\x1b[0m")
		}
		chunks = append(chunks, cur.String())
		cur.Reset()
		if activeSGR.Len() > 0 {
			cur.WriteString(activeSGR.String())
		}
		curWidth = 0
	}

	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			end := i + 2
			for end < len(s) && !(s[end] >= 0x40 && s[end] <= 0x7e) {
				end++
			}
			if end < len(s) {
				end++
			}
			seq := s[i:end]
			cur.WriteString(seq)
			if strings.HasSuffix(seq, "m") {
				if seq == "\x1b[0m" || seq == "\x1b[m" {
					activeSGR.Reset()
				} else {
					activeSGR.WriteString(seq)
				}
			}
			i = end
			continue
		}

		// Read one base rune plus any immediately following combining/attach runes.
		r0, size := utf8.DecodeRuneInString(s[i:])
		end := i + size
		if !unicode.IsSpace(r0) {
			for end < len(s) {
				if s[end] == 0x1b {
					break
				}
				nr, nsize := utf8.DecodeRuneInString(s[end:])
				if !isClusterAttachRune(nr) {
					break
				}
				end += nsize
			}
		}
		cluster := s[i:end]
		cw := lipgloss.Width(cluster)
		if cw > 0 && curWidth > 0 && curWidth+cw > maxWidth {
			flush()
		}
		cur.WriteString(cluster)
		curWidth += cw
		i = end
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

type styledSpanSpec struct {
	text       string
	style      lipgloss.Style
	hasStyle   bool
	protectLTR bool
}

// renderDisplayLine renders a logical UI string through sanitizeForDisplay and, when
// arabicReshapeEnabled() is active and the text contains Arabic/RTL runes, applies
// single-pass Arabic shaping and practical line-level BiDi reordering within maxWidth.
// When singleLineTruncate is true, text exceeding maxWidth is truncated with the active
// ellipsis glyph before shaping/reordering so it fits cleanly on one line.
func renderDisplayLine(text string, style lipgloss.Style, hasStyle bool, maxWidth int, singleLineTruncate bool) string {
	clean := sanitizeForDisplay(text)
	if singleLineTruncate {
		clean = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(clean)
	}
	if !arabicReshapeEnabled() || !needsArabicDisplay(clean) {
		if singleLineTruncate && maxWidth > 0 && lipgloss.Width(clean) > maxWidth {
			clean = truncateEndWithEllipsis(clean, maxWidth)
		}
		styled := clean
		if hasStyle {
			styled = renderStyledSpan(style, clean)
		}
		if !singleLineTruncate && maxWidth > 0 {
			return wrapIndented("", "", styled, maxWidth)
		}
		return styled
	}

	clean = expandDisplayTabs(clean)
	avail := maxWidth
	if avail <= 0 {
		avail = max(80, lipgloss.Width(clean)*2+8)
	}
	var sgr string
	if hasStyle {
		sgr = extractStyleSGR(style)
	}
	if singleLineTruncate {
		if lipgloss.Width(clean) > avail {
			clean = truncateEndWithEllipsis(clean, avail)
		}
		lines := renderArabicParagraphSpans([]styledSpan{{text: clean, sgr: sgr}}, avail)
		if len(lines) > 0 {
			return lines[0]
		}
		return ""
	}
	lines := renderArabicStyledText(clean, style, hasStyle, avail)
	return strings.Join(lines, "\n")
}

// renderDisplaySpansLine renders multiple logical styled spans on a single paragraph line,
// reshaping and BiDi-reordering them together in a single pass when Arabic/RTL is present
// and arabicReshapeEnabled() is active.
func renderDisplaySpansLine(specs []styledSpanSpec, maxWidth int) string {
	if len(specs) == 0 {
		return ""
	}
	anyArabic := false
	cleaned := make([]styledSpanSpec, len(specs))
	for i, sp := range specs {
		c := sanitizeForDisplay(sp.text)
		if needsArabicDisplay(c) {
			anyArabic = true
		}
		sp.text = c
		cleaned[i] = sp
	}
	if !arabicReshapeEnabled() || !anyArabic {
		var b strings.Builder
		for _, sp := range cleaned {
			if sp.hasStyle {
				b.WriteString(renderStyledSpan(sp.style, sp.text))
			} else {
				b.WriteString(sp.text)
			}
		}
		return b.String()
	}

	spans := make([]styledSpan, 0, len(cleaned))
	for _, sp := range cleaned {
		var sgr string
		if sp.hasStyle {
			sgr = extractStyleSGR(sp.style)
		}
		spans = append(spans, styledSpan{
			text:       expandDisplayTabs(sp.text),
			sgr:        sgr,
			protectLTR: sp.protectLTR,
		})
	}
	avail := maxWidth
	if avail <= 0 {
		avail = 80
	}
	return strings.Join(renderArabicParagraphSpans(spans, avail), "\n")
}

func renderStyledBox(base lipgloss.Style, width int, content string) string {
	s := activeBoxStyle(base)
	if isColorDisabled() {
		s = s.UnsetBorderForeground().UnsetForeground().UnsetBold()
	}
	return s.Width(width).Render(content)
}

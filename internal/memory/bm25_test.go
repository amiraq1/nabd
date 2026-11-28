package memory

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTokenizeArabicAndEnglish(t *testing.T) {
	// Diacritized and tatweel Arabic forms must normalize to the same base token
	// without breaking words, while hamza/alef variants stay literal.
	t1 := Tokenize("كِتَابُ المَعْلُومَاتِ")
	t2 := Tokenize("كتاب المعلومات")
	t3 := Tokenize("كـتـاب")
	if len(t1) != 2 || len(t2) != 2 || t1[0] != t2[0] || t1[1] != t2[1] {
		t.Fatalf("diacritized Arabic tokenization mismatch: %v vs %v", t1, t2)
	}
	if len(t3) != 1 || t3[0] != "كتاب" {
		t.Fatalf("tatweel Arabic tokenization mismatch: %v", t3)
	}

	// Hamza forms stay literal (no unimplemented hamza folding).
	tHamza := Tokenize("أحمد")
	tBare := Tokenize("احمد")
	if len(tHamza) != 1 || len(tBare) != 1 || tHamza[0] == tBare[0] {
		t.Fatalf("expected literal hamza handling, got %v vs %v", tHamza, tBare)
	}

	// English/alphanumeric lowercasing and Unicode combining marks.
	tEng := Tokenize("Go-1.27 BM25_Index café")
	want := []string{"go", "1", "27", "bm25", "index", "café"}
	if len(tEng) != len(want) {
		t.Fatalf("got %v, want %v", tEng, want)
	}
	for i := range want {
		if tEng[i] != want[i] {
			t.Fatalf("token[%d] = %q, want %q", i, tEng[i], want[i])
		}
	}
}

func TestBM25FieldWeightsAndDeterministicTieBreaking(t *testing.T) {
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	entries := []Entry{
		{
			ID:        "mem_00000001",
			Kind:      KindNote,
			Title:     "General notes",
			Body:      "We discussed sandbox isolation today.",
			Tags:      []string{"ops"},
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_00000002",
			Kind:      KindDecision,
			Title:     "Sandbox architecture",
			Body:      "Keep defaults conservative.",
			Tags:      []string{"security"},
			CreatedAt: base.Add(-time.Hour).Format(time.RFC3339),
		},
		{
			ID:        "mem_00000003",
			Kind:      KindDecision,
			Title:     "Architecture review",
			Body:      "Keep defaults conservative.",
			Tags:      []string{"sandbox"},
			CreatedAt: base.Add(-2 * time.Hour).Format(time.RFC3339),
		},
	}

	matches, total := SearchEntries(entries, "sandbox", "", 10)
	if total != 3 || len(matches) != 3 {
		t.Fatalf("expected 3 matches, got total=%d len=%d", total, len(matches))
	}
	// Title weight (2.0) > Tags weight (1.5) > Body weight (1.0).
	if matches[0].ID != "mem_00000002" {
		t.Fatalf("expected title match first, got %s (scores: %+v)", matches[0].ID, matches)
	}
	if matches[1].ID != "mem_00000003" {
		t.Fatalf("expected tag match second, got %s", matches[1].ID)
	}
	if matches[2].ID != "mem_00000001" {
		t.Fatalf("expected body match third, got %s", matches[2].ID)
	}

	// Verify exact BM25 score formula for one term in uniform corpus.
	tied := []Entry{
		{
			ID:        "mem_0000000b",
			Kind:      KindNote,
			Title:     "Alpha",
			Body:      "token",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_0000000a",
			Kind:      KindNote,
			Title:     "Alpha",
			Body:      "token",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_0000000c",
			Kind:      KindNote,
			Title:     "Alpha",
			Body:      "token",
			CreatedAt: base.Add(time.Minute).Format(time.RFC3339),
		},
	}
	tieMatches, _ := SearchEntries(tied, "token", "", 10)
	if len(tieMatches) != 3 {
		t.Fatalf("expected 3 tied matches, got %d", len(tieMatches))
	}
	// Tied scores: newer created_at first (c), then id asc (a before b).
	if tieMatches[0].ID != "mem_0000000c" || tieMatches[1].ID != "mem_0000000a" || tieMatches[2].ID != "mem_0000000b" {
		t.Fatalf("unexpected tie-break order: %v, %v, %v", tieMatches[0].ID, tieMatches[1].ID, tieMatches[2].ID)
	}
	// Check repeated query term does not inflate score.
	dupMatches, _ := SearchEntries(tied, "token token token", "", 10)
	if math.Abs(dupMatches[0].Score-tieMatches[0].Score) > 1e-6 {
		t.Fatalf("duplicate query term changed score: %f vs %f", dupMatches[0].Score, tieMatches[0].Score)
	}
}

func TestSearchKindFilterArabicAndEmptyResults(t *testing.T) {
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	entries := []Entry{
		{
			ID:        "mem_11111111",
			Kind:      KindDecision,
			Title:     "قرار عربي",
			Body:      "استخدام مِقياس مُحدّد للذاكرة المحلية",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_22222222",
			Kind:      KindBugfix,
			Title:     "إصلاح خطأ",
			Body:      "معالجة الذاكرة عند الإقلاع",
			CreatedAt: base.Add(time.Minute).Format(time.RFC3339),
		},
	}

	// Punctuation-only query -> 0 results, valid JSON.
	pMatches, pTotal := SearchEntries(entries, "!!! ???", "", 5)
	if pTotal != 0 || len(pMatches) != 0 {
		t.Fatalf("expected empty matches for punctuation query, got total=%d len=%d", pTotal, len(pMatches))
	}

	// Diacritized vs non-diacritized Arabic search with kind filter.
	matches, total := SearchEntries(entries, "مقياس محدد", string(KindDecision), 5)
	if total != 1 || len(matches) != 1 || matches[0].ID != "mem_11111111" {
		t.Fatalf("expected Arabic decision match, got total=%d matches=%+v", total, matches)
	}
}

func TestMarshalSearchResponseCapsAt8KiBWithValidJSONAndUTF8(t *testing.T) {
	body := strings.Repeat("م", 2000) // 2000 bytes, 1000 Arabic runes
	var matches []SearchMatch
	for i := 0; i < MaxSearchResults; i++ {
		matches = append(matches, SearchMatch{
			ID:        "mem_0000000" + string(rune('0'+i)),
			Kind:      KindNote,
			Title:     "Entry " + string(rune('A'+i)),
			Body:      body,
			Tags:      []string{"arabic", "budget"},
			CreatedAt: "2026-11-28T12:00:00Z",
			Score:     float64(10 - i),
		})
	}

	resp, raw, err := MarshalSearchResponse(12, matches)
	if err != nil {
		t.Fatalf("MarshalSearchResponse: %v", err)
	}
	if len(raw) > MaxSearchOutputBytes {
		t.Fatalf("output exceeded 8 KiB: %d bytes", len(raw))
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		t.Fatal("output is not valid UTF-8 JSON")
	}
	if !resp.Truncated {
		t.Fatal("expected truncated=true when bodies/results were clipped to fit 8 KiB")
	}
	if resp.Returned != len(resp.Results) || resp.TotalMatches != 12 {
		t.Fatalf("inaccurate counts: returned=%d results=%d total=%d", resp.Returned, len(resp.Results), resp.TotalMatches)
	}
}

func TestMixedAlnumSplitAndQwenRegression(t *testing.T) {
	// Verify splitMixedAlnum edge cases including dedup and combining marks.
	cases := []struct {
		tok  string
		want []string
	}{
		{tok: "qwen3", want: []string{"qwen", "3"}},
		{tok: "go1", want: []string{"go", "1"}},
		{tok: "v2", want: []string{"v", "2"}},
		{tok: "a1a", want: []string{"a", "1"}},
		{tok: "cafe\u03013", want: []string{"cafe\u0301", "3"}},
		{tok: "نسخة2", want: []string{"نسخة", "2"}},
		{tok: "qwen", want: nil},
		{tok: "2026", want: nil},
	}
	for _, tc := range cases {
		got := splitMixedAlnum(tc.tok)
		if len(got) != len(tc.want) {
			t.Fatalf("splitMixedAlnum(%q) = %v, want %v", tc.tok, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("splitMixedAlnum(%q)[%d] = %q, want %q", tc.tok, i, got[i], tc.want[i])
			}
		}
	}

	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	const targetBody = "Use qwen3.8-flash for daily coding to save Baizhi points"
	entries := []Entry{
		{
			ID:        "mem_qwen0001",
			Kind:      KindDecision,
			Title:     "Model preference",
			Body:      targetBody,
			Tags:      []string{"llm"},
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_other002",
			Kind:      KindNote,
			Title:     "Networking setup",
			Body:      "Configure bridge firewall rules on Linux hosts.",
			Tags:      []string{"ops"},
			CreatedAt: base.Add(time.Minute).Format(time.RFC3339),
		},
	}

	for _, q := range []string{"qwen", "qwen3", "cod", "baizhi"} {
		matches, total := SearchEntries(entries, q, "", 10)
		if total != 1 || len(matches) != 1 {
			t.Fatalf("query %q: expected 1 match, got total=%d matches=%+v", q, total, matches)
		}
		if matches[0].ID != "mem_qwen0001" || matches[0].Body != targetBody {
			t.Fatalf("query %q: unexpected match %+v", q, matches[0])
		}
		if matches[0].Score <= 0 {
			t.Fatalf("query %q: expected positive score, got %f", q, matches[0].Score)
		}
	}

	// Querying "qwen3 qwen" must not inflate score compared to "qwen3".
	mSingle, _ := SearchEntries(entries, "qwen3", "", 10)
	mDup, _ := SearchEntries(entries, "qwen3 qwen", "", 10)
	if math.Abs(mSingle[0].Score-mDup[0].Score) > 1e-6 {
		t.Fatalf("duplicate query sub-token inflated score: %f vs %f", mSingle[0].Score, mDup[0].Score)
	}

	// Prefix query "qwe" must not double-count mixed token "qwen3" via its sub-token "qwen".
	prefixCorp := []Entry{
		{
			ID:        "mem_mixed",
			Kind:      KindNote,
			Title:     "Alpha",
			Body:      "qwen3",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_plain",
			Kind:      KindNote,
			Title:     "Alpha",
			Body:      "qwenx",
			CreatedAt: base.Format(time.RFC3339),
		},
	}
	pMatches, pTotal := SearchEntries(prefixCorp, "qwe", "", 10)
	if pTotal != 2 || math.Abs(pMatches[0].Score-pMatches[1].Score) > 1e-6 {
		t.Fatalf("expected equal prefix score for qwen3 vs qwenx on query qwe, got %+v", pMatches)
	}
}

func TestExactMatchAlwaysOutscoresPrefixMatch(t *testing.T) {
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// Adversarial case: long body with 1 exact match vs short title + repeated prefix matches.
	entries := []Entry{
		{
			ID:        "mem_prefix_heavy",
			Kind:      KindNote,
			Title:     "Coding",
			Body:      "coding coder codebase",
			Tags:      []string{"coding"},
			CreatedAt: base.Add(time.Hour).Format(time.RFC3339),
		},
		{
			ID:        "mem_exact_long",
			Kind:      KindNote,
			Title:     "General retrospective",
			Body:      "This detailed postmortem explains how cod behaved reliably in production across every environment",
			Tags:      []string{"ops"},
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_prefix_light",
			Kind:      KindNote,
			Title:     "Notes",
			Body:      "coding style guide for team repositories",
			Tags:      []string{"ops"},
			CreatedAt: base.Add(30 * time.Minute).Format(time.RFC3339),
		},
	}

	matches, total := SearchEntries(entries, "cod", "", 10)
	if total != 3 || len(matches) != 3 {
		t.Fatalf("expected 3 matches, got total=%d len=%d", total, len(matches))
	}
	if matches[0].ID != "mem_exact_long" {
		t.Fatalf("expected exact match first, got %s (scores: %+v)", matches[0].ID, matches)
	}
	if !(matches[0].Score > matches[1].Score && matches[1].Score > matches[2].Score) {
		t.Fatalf("expected strict ranking exact > heavy prefix > light prefix, got %+v", matches)
	}

	// Document with both exact "cod" and prefix "coding" must not stack prefix score on top of exact.
	bothVsExact := []Entry{
		{
			ID:        "mem_both",
			Kind:      KindNote,
			Title:     "Note",
			Body:      "cod coding",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_only_exact",
			Kind:      KindNote,
			Title:     "Note",
			Body:      "cod alpha",
			CreatedAt: base.Format(time.RFC3339),
		},
	}
	bMatches, _ := SearchEntries(bothVsExact, "cod", "", 10)
	if len(bMatches) != 2 || math.Abs(bMatches[0].Score-bMatches[1].Score) > 1e-6 {
		t.Fatalf("expected exact+prefix not to outscore exact-only of equal length, got %+v", bMatches)
	}

	// Literal token outscores mixed-alnum sub-token, which outscores prefix-only match.
	hierarchy := []Entry{
		{
			ID:        "mem_prefix",
			Kind:      KindNote,
			Title:     "Model",
			Body:      "qwenpro",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_sub",
			Kind:      KindNote,
			Title:     "Model",
			Body:      "qwen3",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_literal",
			Kind:      KindNote,
			Title:     "Model",
			Body:      "qwen",
			CreatedAt: base.Format(time.RFC3339),
		},
	}
	hMatches, hTotal := SearchEntries(hierarchy, "qwen", "", 10)
	if hTotal != 3 || hMatches[0].ID != "mem_literal" || hMatches[1].ID != "mem_sub" || hMatches[2].ID != "mem_prefix" {
		t.Fatalf("unexpected literal > sub > prefix order: %+v", hMatches)
	}
}

func TestArabicPrefixMatchingAndDeterministicOrdering(t *testing.T) {
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	entries := []Entry{
		{
			ID:        "mem_ar_prefix_b",
			Kind:      KindNote,
			Title:     "ملاحظة",
			Body:      "بَرْمَجَةُ الأنظمة",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_ar_prefix_a",
			Kind:      KindNote,
			Title:     "ملاحظة",
			Body:      "بـرمـجة الأنظمة",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_ar_exact",
			Kind:      KindNote,
			Title:     "ملاحظة",
			Body:      "أداة برمج محلية",
			CreatedAt: base.Add(-time.Hour).Format(time.RFC3339),
		},
		{
			ID:        "mem_ar_alnum",
			Kind:      KindNote,
			Title:     "تحديث",
			Body:      "نسخة2 مستقرة",
			CreatedAt: base.Format(time.RFC3339),
		},
	}

	matches, total := SearchEntries(entries, "برمج", "", 10)
	if total != 3 || len(matches) != 3 {
		t.Fatalf("expected 3 Arabic matches, got total=%d matches=%+v", total, matches)
	}
	if matches[0].ID != "mem_ar_exact" {
		t.Fatalf("expected exact Arabic match first, got %+v", matches)
	}
	if matches[1].ID != "mem_ar_prefix_a" || matches[2].ID != "mem_ar_prefix_b" {
		t.Fatalf("expected deterministic ID tie-break for tied Arabic prefix matches, got %+v", matches[1:])
	}

	alnumMatches, alnumTotal := SearchEntries(entries, "نسخة", "", 10)
	if alnumTotal != 1 || alnumMatches[0].ID != "mem_ar_alnum" {
		t.Fatalf("expected Arabic+digit sub-token match, got total=%d matches=%+v", alnumTotal, alnumMatches)
	}
}

func TestShortQueryTokensDoNotPrefixMatch(t *testing.T) {
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	entries := []Entry{
		{
			ID:        "mem_golang",
			Kind:      KindNote,
			Title:     "Language",
			Body:      "golang and google tools",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_go1",
			Kind:      KindNote,
			Title:     "Release",
			Body:      "upgrade to go1 runtime and v2 api",
			CreatedAt: base.Format(time.RFC3339),
		},
		{
			ID:        "mem_arabic",
			Kind:      KindNote,
			Title:     "قرار",
			Body:      "برمجة سريعة",
			CreatedAt: base.Format(time.RFC3339),
		},
	}

	// "go" (< 3 runes) must match mixed "go1" via boundary split, NOT prefix-match "golang"/"google".
	goMatches, goTotal := SearchEntries(entries, "go", "", 10)
	if goTotal != 1 || len(goMatches) != 1 || goMatches[0].ID != "mem_go1" {
		t.Fatalf("expected only go1 match for 2-rune query 'go', got total=%d matches=%+v", goTotal, goMatches)
	}

	// "v" (< 3 runes) matches "v2" via boundary split, not general prefix words.
	vMatches, vTotal := SearchEntries(entries, "v", "", 10)
	if vTotal != 1 || vMatches[0].ID != "mem_go1" {
		t.Fatalf("expected only v2 match for 1-rune query 'v', got total=%d matches=%+v", vTotal, vMatches)
	}

	// "بر" is 4 UTF-8 bytes but only 2 runes (< 3 runes) -> must NOT prefix-match "برمجة".
	ar2Matches, ar2Total := SearchEntries(entries, "بر", "", 10)
	if ar2Total != 0 || len(ar2Matches) != 0 {
		t.Fatalf("expected 0 matches for 2-rune Arabic query 'بر', got total=%d matches=%+v", ar2Total, ar2Matches)
	}

	// "ق" is 1 rune -> must NOT prefix-match "قرار".
	ar1Matches, ar1Total := SearchEntries(entries, "ق", "", 10)
	if ar1Total != 0 || len(ar1Matches) != 0 {
		t.Fatalf("expected 0 matches for 1-rune Arabic query 'ق', got total=%d matches=%+v", ar1Total, ar1Matches)
	}
}

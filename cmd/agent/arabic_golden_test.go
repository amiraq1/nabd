package main

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
)

func hexRunesForTest(s string) string {
	var parts []string
	for _, r := range s {
		parts = append(parts, fmt.Sprintf("%04X", r))
	}
	return strings.Join(parts, " ")
}

// canonicalArabicLogicalRunes normalizes Presentation Forms-A/B and Lam-Alef ligatures
// produced by arabic_render.go back to their logical codepoints without importing x/text.
func canonicalArabicLogicalRunes(s string) []rune {
	rev := make(map[rune]string, len(arabicFormsTable)*4+8)
	for base, forms := range arabicFormsTable {
		logical := string(base)
		for _, form := range []rune{forms.isolated, forms.final, forms.initial, forms.medial} {
			if form != 0 {
				rev[form] = logical
			}
		}
	}
	// Lam-Alef ligatures (isolated and final) expand back to Lam + Alef variant.
	rev[0xFEF5] = "\u0644\u0622"
	rev[0xFEF6] = "\u0644\u0622"
	rev[0xFEF7] = "\u0644\u0623"
	rev[0xFEF8] = "\u0644\u0623"
	rev[0xFEF9] = "\u0644\u0625"
	rev[0xFEFA] = "\u0644\u0625"
	rev[0xFEFB] = "\u0644\u0627"
	rev[0xFEFC] = "\u0644\u0627"

	var out []rune
	for _, r := range s {
		if r == '\u200D' {
			continue
		}
		if expanded, ok := rev[r]; ok {
			out = append(out, []rune(expanded)...)
			continue
		}
		out = append(out, r)
	}
	return out
}

func sortedNonSpaceLogicalRunes(s string) string {
	runes := canonicalArabicLogicalRunes(s)
	filtered := runes[:0]
	for _, r := range runes {
		if r == ' ' || r == '\t' || r == '\n' {
			continue
		}
		filtered = append(filtered, r)
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i] < filtered[j] })
	return string(filtered)
}

func TestArabicGoldenVectors(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantShape string
		wantVis   string
		wantUTF8  []byte
	}{
		{
			name:      "marhaba",
			in:        "مرحبا",
			wantShape: "\uFEE3\uFEAE\uFEA3\uFE92\uFE8E",
			wantVis:   "\uFE8E\uFE92\uFEA3\uFEAE\uFEE3",
			wantUTF8:  []byte{0xef, 0xba, 0x8e, 0xef, 0xba, 0x92, 0xef, 0xba, 0xa3, 0xef, 0xba, 0xae, 0xef, 0xbb, 0xa3},
		},
		{
			name:      "salam",
			in:        "سلام",
			wantShape: "\uFEB3\uFEFC\uFEE1",
			wantVis:   "\uFEE1\uFEFC\uFEB3",
		},
		{
			name:      "la",
			in:        "لا",
			wantShape: "\uFEFB",
			wantVis:   "\uFEFB",
		},
		{
			name:      "wala",
			in:        "ولا",
			wantShape: "\uFEED\uFEFB",
			wantVis:   "\uFEFB\uFEED",
		},
		{
			name:      "bala",
			in:        "بلا",
			wantShape: "\uFE91\uFEFC",
			wantVis:   "\uFEFC\uFE91",
		},
		{
			name:      "tatweel",
			in:        "بـب",
			wantShape: "\uFE91\u0640\uFE90",
			wantVis:   "\uFE90\u0640\uFE91",
		},
		{
			name:      "lam_alef_variants",
			in:        "لأ لإ لآ",
			wantShape: "\uFEF7 \uFEF9 \uFEF5",
			wantVis:   "\uFEF5 \uFEF9 \uFEF7",
		},
		{
			name:      "allah_with_shadda_cluster_order",
			in:        "اللّه",
			wantShape: "\uFE8D\uFEDF\uFEE0\u0651\uFEEA",
			wantVis:   "\uFEEA\uFEE0\u0651\uFEDF\uFE8D",
			wantUTF8:  []byte{0xef, 0xbb, 0xaa, 0xef, 0xbb, 0xa0, 0xd9, 0x91, 0xef, 0xbb, 0x9f, 0xef, 0xba, 0x8d},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shaped := shapeArabicText(tc.in)
			if shaped != tc.wantShape {
				t.Fatalf("shapeArabicText(%q) = %s, want %s", tc.in, hexRunesForTest(shaped), hexRunesForTest(tc.wantShape))
			}
			lines := renderArabicParagraphSpans([]styledSpan{{text: tc.in}}, 80)
			if len(lines) != 1 {
				t.Fatalf("expected 1 line, got %d (%q)", len(lines), lines)
			}
			if lines[0] != tc.wantVis {
				t.Fatalf("visual(%q) = %s, want %s", tc.in, hexRunesForTest(lines[0]), hexRunesForTest(tc.wantVis))
			}
			if tc.wantUTF8 != nil && !bytes.Equal([]byte(lines[0]), tc.wantUTF8) {
				t.Fatalf("visual UTF-8(%q) = % x, want % x", tc.in, []byte(lines[0]), tc.wantUTF8)
			}
			if sortedNonSpaceLogicalRunes(shaped) != sortedNonSpaceLogicalRunes(tc.in) {
				t.Fatalf("logical rune multiset mismatch after shaping %q", tc.in)
			}
		})
	}
}

func TestArabicGoldenCallWithDigitsAndBrackets(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "ltr_call_with_european_digits_in_rtl",
			in:   "شغّل foo(123) الآن",
			want: "\uFEE5\uFEF5\uFE8D foo(123) \uFEDE\uFED0\u0651\uFEB7",
		},
		{
			name: "ltr_call_with_comma_separated_digits_in_rtl",
			in:   "شغّل foo(123, 456) الآن",
			want: "\uFEE5\uFEF5\uFE8D foo(123, 456) \uFEDE\uFED0\u0651\uFEB7",
		},
		{
			name: "ltr_call_with_arabic_indic_digits_in_rtl",
			in:   "شغّل foo(١٢٣) الآن",
			want: "\uFEE5\uFEF5\uFE8D foo(١٢٣) \uFEDE\uFED0\u0651\uFEB7",
		},
		{
			name: "standalone_parenthesized_digits_in_rtl",
			in:   "العدد (123) هنا",
			want: "\uFE8E\uFEE8\uFEEB (123) \uFEA9\uFEAA\uFECC\uFEDF\uFE8D",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := renderArabicParagraphSpans([]styledSpan{{text: tc.in}}, 80)
			if len(lines) != 1 || lines[0] != tc.want {
				t.Fatalf("renderArabicParagraphSpans(%q) =\n  got:  %q (%s)\n  want: %q (%s)",
					tc.in, lines, hexRunesForTest(strings.Join(lines, "\n")), tc.want, hexRunesForTest(tc.want))
			}
		})
	}
}

func TestArabicGoldenExtendedFormsALetters(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantShape string
		wantVis   string
	}{
		{
			name:      "tcheh_joins_alef_in_chay",
			in:        "چاي",
			wantShape: "\uFB7C\uFE8E\uFEF1",
			wantVis:   "\uFEF1\uFE8E\uFB7C",
		},
		{
			name:      "veh_joins_yeh_medially_in_video",
			in:        "ڤيديو",
			wantShape: "\uFB6C\uFEF4\uFEAA\uFEF3\uFEEE",
			wantVis:   "\uFEEE\uFEF3\uFEAA\uFEF4\uFB6C",
		},
		{
			name:      "peh_and_jeh_in_prozheh",
			in:        "پروژه",
			wantShape: "\uFB58\uFEAE\uFEED\uFB8A\uFEE9",
			wantVis:   "\uFEE9\uFB8A\uFEED\uFEAE\uFB58",
		},
		{
			name:      "keheh_and_farsi_yeh_in_kurdi",
			in:        "کوردی",
			wantShape: "\uFB90\uFEEE\uFEAD\uFEA9\uFBFC",
			wantVis:   "\uFBFC\uFEA9\uFEAD\uFEEE\uFB90",
		},
		{
			name:      "gaf_peh_tcheh_jeh_connected",
			in:        "گپچژ",
			wantShape: "\uFB94\uFB59\uFB7D\uFB8B",
			wantVis:   "\uFB8B\uFB7D\uFB59\uFB94",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shaped := shapeArabicText(tc.in)
			if shaped != tc.wantShape {
				t.Fatalf("shapeArabicText(%q) = %s, want %s", tc.in, hexRunesForTest(shaped), hexRunesForTest(tc.wantShape))
			}
			lines := renderArabicParagraphSpans([]styledSpan{{text: tc.in}}, 80)
			if len(lines) != 1 || lines[0] != tc.wantVis {
				t.Fatalf("visual(%q) = %s, want %s", tc.in, hexRunesForTest(strings.Join(lines, "\n")), hexRunesForTest(tc.wantVis))
			}
			if sortedNonSpaceLogicalRunes(shaped) != sortedNonSpaceLogicalRunes(tc.in) {
				t.Fatalf("logical rune multiset mismatch for %q", tc.in)
			}
		})
	}
}

func TestArabicGoldenMultiDigitOrderedListsAndTabs(t *testing.T) {
	t.Setenv(arabicReshapeEnv, "1")

	t.Run("multi_digit_ordered_list_keeps_prefix_left_and_wraps_arabic", func(t *testing.T) {
		md := "10. بند رقم عشرة عربي\n12. خطوة رقم اثنا عشر مع NabdCoder"
		rendered := stripTestANSI(renderMarkdownSafe(md, 24))
		lines := strings.Split(rendered, "\n")
		if len(lines) < 2 {
			t.Fatalf("expected wrapped ordered list lines, got %q", rendered)
		}
		if !strings.HasPrefix(lines[0], "  10. ") {
			t.Fatalf("expected line 0 to keep left prefix \"  10. \", got %q", lines[0])
		}
		if !strings.Contains(rendered, "  12. ") {
			t.Fatalf("expected \"  12. \" ordered prefix in output:\n%s", rendered)
		}
		// Ensure the dot did not reorder to ".10" as a raw RTL paragraph would.
		if strings.Contains(rendered, ".10") || strings.Contains(rendered, ".12") {
			t.Fatalf("ordered list marker reordered like plain paragraph:\n%s", rendered)
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > 24 {
				t.Fatalf("line %d exceeded width 24 (%d): %q", i, w, l)
			}
		}
	})

	t.Run("tabs_expanded_for_accurate_width_in_wrapIndentedArabic", func(t *testing.T) {
		in := "مرحبا\tعالم\tNabdCoder"
		for _, totalW := range []int{16, 20, 40} {
			out := wrapIndentedArabic(">  ", "   ", in, userTextStyle, true, totalW)
			plain := stripTestANSI(out)
			if strings.ContainsRune(plain, '\t') {
				t.Fatalf("width=%d raw tab survived in output: %q", totalW, plain)
			}
			for i, l := range strings.Split(out, "\n") {
				if w := lipgloss.Width(l); w > totalW {
					t.Fatalf("width=%d line %d exceeded width (%d): %q", totalW, i, w, stripTestANSI(l))
				}
			}
		}
		// Specifically verify a narrow width wraps instead of assuming tab is 0 columns.
		narrow := stripTestANSI(wrapIndentedArabic(">  ", "   ", "مرحبا\tعالم", userTextStyle, true, 14))
		if strings.Count(narrow, "\n") < 1 {
			t.Fatalf("expected tab expansion (4 spaces) to force wrap at width 14, got single line: %q", narrow)
		}
	})
}

func TestArabicGoldenInvariantsAndPreservation(t *testing.T) {
	samples := []string{
		"مرحبا بالعالم! (اختبار 123) [foo/bar] {x: 1}",
		"اللّه يبارك في main.go: خطوة 1 و ٢",
		"شغّل foo(123) مع چاي وڤيديو وپروژه وكوردی",
		"لا لأ لإ لآ بلا ولا بـب",
		"ب\u064E\u0651ت\u0650ث\u064F",
		"مقتطف `foo(123)` و **نص عربي**",
	}

	for _, s := range samples {
		for _, avail := range []int{12, 18, 36, 80} {
			lines := renderArabicParagraphSpans([]styledSpan{{text: s}}, avail)
			for i, l := range lines {
				if !utf8.ValidString(l) {
					t.Fatalf("avail=%d line %d invalid UTF-8 for %q", avail, i, s)
				}
				if w := lipgloss.Width(l); w > avail {
					t.Fatalf("avail=%d line %d exceeded width (%d > %d): %q", avail, i, w, avail, l)
				}
				if strings.ContainsRune(l, '\x1b') {
					t.Fatalf("unexpected ESC in plain span output: %q", l)
				}
			}
			joined := strings.Join(lines, "")
			if sortedNonSpaceLogicalRunes(joined) != sortedNonSpaceLogicalRunes(s) {
				t.Fatalf("avail=%d logical rune multiset changed for %q:\n  got:  %q\n  want: %q",
					avail, s, sortedNonSpaceLogicalRunes(joined), sortedNonSpaceLogicalRunes(s))
			}
		}
	}
}

func countNonZeroClustersForTest(s string) (total int, nonZero int) {
	runes := []rune(s)
	for i := 0; i < len(runes); {
		var cb strings.Builder
		cb.WriteRune(runes[i])
		j := i + 1
		for j < len(runes) && isClusterAttachRune(runes[j]) {
			cb.WriteRune(runes[j])
			j++
		}
		total++
		if lipgloss.Width(cb.String()) > 0 {
			nonZero++
		}
		i = j
	}
	return total, nonZero
}

func assertWrappedLineWidthInvariant(t *testing.T, line string, width int, contextLabel string) {
	t.Helper()
	w := lipgloss.Width(line)
	if w <= width {
		return
	}
	plain := stripTestANSI(line)
	_, nonZero := countNonZeroClustersForTest(plain)
	if nonZero != 1 {
		t.Fatalf("%s: line exceeded width %d (got %d) with %d non-zero clusters: %q", contextLabel, width, w, nonZero, plain)
	}
}

func FuzzArabicRenderInvariants(f *testing.F) {
	seeds := []string{
		"",
		"뱓",
		"뱓a",
		"مرحبا بالعالم",
		"شغّل foo(123) الآن",
		"چاي ڤيديو پروژه کوردی گپچژ",
		"اللّه مَرْحَبًا لا لأ لإ لآ",
		"مرحبا\tعالم\x1b[3",
		"\x1b[31mنص\x1b[0m\u202Eabc\u009b",
		"🎉 مرحبا 漢字",
	}
	for _, s := range seeds {
		f.Add(s, 24)
		f.Add(s, 1)
	}
	// Minimized case from CI: a two-column ideograph at the smallest width.
	f.Add("乹", 1)
	f.Add("乹乹", 1)
	f.Fuzz(func(t *testing.T, raw string, width int) {
		if width < 1 {
			width = 1
		}
		if width > 120 {
			width = 120
		}
		clean := sanitizeForDisplay(raw)
		if !utf8.ValidString(clean) {
			t.Fatalf("sanitizeForDisplay returned invalid UTF-8")
		}
		lines := renderArabicStyledText(clean, userTextStyle, true, width)
		for i, l := range lines {
			if !utf8.ValidString(l) {
				t.Fatalf("line %d invalid UTF-8", i)
			}
 audit/remediate-20261203
			assertWrappedLineWidthInvariant(t, l, width, fmt.Sprintf("line %d", i))
			plain := stripTestANSI(l)

			plain := stripTestANSI(l)
			if w := lipgloss.Width(l); w > width {
				// A grapheme cluster cannot be split: a two-column rune never fits
				// in one terminal column. The renderer emits such a cluster alone
				// on its own line, and that line alone may exceed width. Any other
				// overflow is a wrapping bug.
				if widths := displayClusterWidths(plain); len(widths) != 1 || widths[0] != w {
					t.Fatalf("line %d exceeded width %d (got %d across %d clusters: %v)", i, width, w, len(widths), widths)
				}
			}
 main
			for _, r := range plain {
				if (r >= 0 && r < 0x20) || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
					t.Fatalf("line %d leaked control rune %U", i, r)
				}
			}
		}
	})
}

func TestF006UnicodeWrappingBoundaryAndWideClusterInvariants(t *testing.T) {
	t.Setenv(arabicReshapeEnv, "1")

	cases := []struct {
		name  string
		in    string
		width int
	}{
		{name: "empty_width_1", in: "", width: 1},
		{name: "empty_width_0", in: "", width: 0},
		{name: "single_wide_hangul_width_1", in: "뱓", width: 1},
		{name: "wide_hangul_and_ascii_width_1", in: "뱓a", width: 1},
		{name: "wide_cjk_sequence_width_1", in: "漢字テスト", width: 1},
		{name: "wide_cjk_sequence_width_2", in: "漢字テスト", width: 2},
		{name: "wide_cjk_sequence_width_3", in: "漢字テスト", width: 3},
		{name: "emoji_clusters_width_1", in: "🎉🚀✅", width: 1},
		{name: "emoji_clusters_width_2", in: "🎉🚀✅", width: 2},
		{name: "mixed_arabic_latin_wide_width_1", in: "مرحبا abc 漢字 🎉", width: 1},
		{name: "mixed_arabic_latin_wide_width_4", in: "مرحبا abc 漢字 🎉", width: 4},
		{name: "combining_marks_and_tashkeel_width_1", in: "ب\u064E\u0651ت\u0650\u0301 뱓\u0301", width: 1},
		{name: "combining_marks_only_width_1", in: "\u0301\u064E", width: 1},
		{name: "non_positive_avail_arabic", in: "مرحبا", width: -5},
		{name: "non_positive_avail_plain", in: "hello", width: 0},
		{name: "truncated_utf8_bytes_sanitized", in: string([]byte{'a', 0xff, 0xfe, 'b'}) + " مرحبا", width: 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			effectiveWidth := tc.width
			if effectiveWidth < 1 {
				effectiveWidth = 1
			}
			clean := sanitizeForDisplay(tc.in)
			lines := renderArabicStyledText(clean, userTextStyle, true, tc.width)
			if len(lines) == 0 {
				t.Fatalf("expected at least one line for %q", tc.in)
			}
			for i, l := range lines {
				if !utf8.ValidString(l) {
					t.Fatalf("line %d invalid UTF-8: %q", i, l)
				}
				assertWrappedLineWidthInvariant(t, l, effectiveWidth, fmt.Sprintf("%s line %d", tc.name, i))
			}
			// Verify no content loss on non-positive widths (e.g. Arabic paragraph not wiped out).
			if strings.TrimSpace(clean) != "" {
				joined := stripTestANSI(strings.Join(lines, ""))
				if strings.TrimSpace(joined) == "" {
					t.Fatalf("all visible content dropped for %q at width=%d", tc.in, tc.width)
				}
			}
		})
	}
}

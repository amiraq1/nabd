package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
)

// displayClusterWidths splits plain text into grapheme clusters using the same
// attach rule as the renderer and reports each cluster's terminal width.
func displayClusterWidths(plain string) []int {
	runes := []rune(plain)
	var widths []int
	for i := 0; i < len(runes); {
		j := clusterRuneEnd(runes, i)
		widths = append(widths, lipgloss.Width(string(runes[i:j])))
		i = j
	}
	return widths
}

// TestArabicRenderWideClusterAtNarrowWidth pins the documented edge of the width
// contract: a single grapheme cluster wider than the target width is emitted on
// its own line, because splitting it would corrupt the text, and losing it would
// drop content. Width 1 with a two-column ideograph is the minimized input that
// FuzzArabicRenderInvariants found.
func TestArabicRenderWideClusterAtNarrowWidth(t *testing.T) {
	lines := renderArabicStyledText("乹", userTextStyle, true, 1)
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d: %q", len(lines), lines)
	}
	if got := lipgloss.Width(lines[0]); got != 2 {
		t.Fatalf("wide rune line width = %d, want 2", got)
	}
	if got := stripTestANSI(lines[0]); got != "乹" {
		t.Fatalf("wide rune not preserved: %q", got)
	}

	// Two wide runes at width 3 must still break one per line, never 4 columns.
	two := renderArabicStyledText("乹乹", userTextStyle, true, 3)
	if len(two) != 2 {
		t.Fatalf("expected 2 lines for two wide runes at width 3, got %d: %q", len(two), two)
	}
	for i, l := range two {
		if w := lipgloss.Width(l); w > 3 {
			t.Fatalf("line %d width %d exceeds 3", i, w)
		}
	}

	// Mixed Arabic + wide rune at width 1: each cluster on its own line, and no
	// line is wider than the widest single cluster.
	mixed := renderArabicStyledText("乹ب", userTextStyle, true, 1)
	for i, l := range mixed {
		if w := lipgloss.Width(l); w > 2 {
			t.Fatalf("mixed line %d width %d exceeds widest cluster (2)", i, w)
		}
	}
}

func TestArabicRenderNarrowWidthRegressionCases(t *testing.T) {
	t.Setenv(arabicReshapeEnv, "1")

	cases := []struct {
		name           string
		raw            string
		checkPreserved bool
	}{
		{name: "zero_width_combining_after_newline_before_wide", raw: "a\n\u0300乹", checkPreserved: true},
		{name: "leading_zero_width_combining_before_wide", raw: "\u0300乹", checkPreserved: true},
		{name: "zero_width_combining_after_space_before_wide", raw: "a \u0300乹", checkPreserved: true},
		{name: "zero_width_arabic_mark_after_space_before_wide", raw: "ا \u064E乹", checkPreserved: true},
		{name: "zero_width_format_before_wide", raw: "a\n\u180e乹 a \u2061乹", checkPreserved: true},
		{name: "leading_combining_marks", raw: "\u0300\u0301\u064E", checkPreserved: true},
		{name: "multiple_combining_marks", raw: "ب\u064E\u0651\u0670 e\u0301\u0327", checkPreserved: true},
		{name: "wide_cjk_characters", raw: "乹漢字テスト", checkPreserved: true},
		{name: "emoji_clusters_and_skin_tone", raw: "👍🏽🎉🚀✅☺️", checkPreserved: true},
		{name: "arabic_diacritics", raw: "اللّه مَرْحَبًا بِكُمْ", checkPreserved: true},
		{name: "mixed_arabic_and_latin", raw: "مرحبا NabdCoder 123 乹", checkPreserved: true},
		{name: "malformed_utf8_input", raw: "a\xff\xfe\x80مرحبا\xff乹", checkPreserved: true},
		{name: "terminal_control_characters", raw: "\x1b[31mمرحبا\x1b[0m\x07\x7f\u009b乹\u202Eabc", checkPreserved: true},
	}

	for _, tc := range cases {
		for _, width := range []int{1, 2, 3} {
			t.Run(fmt.Sprintf("%s_w%d", tc.name, width), func(t *testing.T) {
				clean := sanitizeForDisplay(tc.raw)
				lines := renderArabicStyledText(clean, userTextStyle, true, width)
				if len(lines) == 0 {
					t.Fatalf("expected non-empty line slice for %q", tc.raw)
				}
				for i, l := range lines {
					if !utf8.ValidString(l) {
						t.Fatalf("line %d invalid UTF-8: %q", i, l)
					}
					assertWrappedLineWidthInvariant(t, l, width, fmt.Sprintf("%s w=%d line %d", tc.name, width, i))
					plain := stripTestANSI(l)
					for _, r := range plain {
						if (r >= 0 && r < 0x20) || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
							t.Fatalf("line %d leaked control rune %U", i, r)
						}
					}
					if cw := lipgloss.Width(l); cw > width {
						widths := displayClusterWidths(plain)
						nonZero := 0
						for _, w := range widths {
							if w > 0 {
								nonZero++
							}
						}
						if nonZero != 1 {
							t.Fatalf("line %d cluster widths %v exceeded width %d with %d non-zero clusters", i, widths, width, nonZero)
						}
					}
				}
				if tc.checkPreserved {
					joined := stripTestANSI(strings.Join(lines, ""))
					if sortedNonSpaceLogicalRunes(joined) != sortedNonSpaceLogicalRunes(clean) {
						t.Fatalf("logical content changed at width=%d:\n  clean=%q\n  join =%q\n  got  =%q\n  want =%q",
							width, clean, joined,
							sortedNonSpaceLogicalRunes(joined),
							sortedNonSpaceLogicalRunes(clean))
					}
				}
			})
		}
	}

	// Specifically pin single-cluster integrity for emoji + Fitzpatrick skin-tone modifier.
	skinWidths := displayClusterWidths("👍🏽")
	if len(skinWidths) != 1 || skinWidths[0] != 2 {
		t.Fatalf("expected single width-2 cluster for 👍🏽, got %v", skinWidths)
	}
}

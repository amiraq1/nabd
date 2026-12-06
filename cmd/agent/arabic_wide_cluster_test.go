package main

import (
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// displayClusterWidths splits plain text into grapheme clusters using the same
// attach rule as the renderer and reports each cluster's terminal width.
func displayClusterWidths(plain string) []int {
	runes := []rune(plain)
	var widths []int
	for i := 0; i < len(runes); {
		j := i + 1
		for j < len(runes) && isClusterAttachRune(runes[j]) {
			j++
		}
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

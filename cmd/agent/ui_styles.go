package main

import (
	"os"

	"github.com/charmbracelet/lipgloss"
)

// Minimal, quiet design tokens (Claude Code / Codex CLI style).
// TrueColor with ANSI256 and ANSI16 fallbacks for Termux and standard terminal emulators.
var (
	// Base text - conversation text and titles
	colorFg = lipgloss.CompleteColor{TrueColor: "#E6EDF3", ANSI256: "252", ANSI: "15"}
	// Secondary - metadata, hints, and footer
	colorMuted = lipgloss.CompleteColor{TrueColor: "#7D8590", ANSI256: "244", ANSI: "8"}
	// Subtle - horizontal dividers and input frame
	colorSubtle = lipgloss.CompleteColor{TrueColor: "#30363D", ANSI256: "238", ANSI: "8"}
	// Accent - user prompt ❯ and identity ●
	colorAccent = lipgloss.CompleteColor{TrueColor: "#E3A857", ANSI256: "215", ANSI: "3"}
	// Assistant - agent response ● and diff +
	colorAssistant = lipgloss.CompleteColor{TrueColor: "#4ADE80", ANSI256: "78", ANSI: "2"}
	// Danger - errors, warnings, and diff -
	colorDanger = lipgloss.CompleteColor{TrueColor: "#F87171", ANSI256: "203", ANSI: "1"}

	// Quiet category tokens for visual tool badges (non-security indicators).
	colorBadgeRead   = lipgloss.CompleteColor{TrueColor: "#79C0FF", ANSI256: "111", ANSI: "4"}
	colorBadgeWeb    = lipgloss.CompleteColor{TrueColor: "#56D4DD", ANSI256: "80", ANSI: "6"}
	colorBadgeVerify = lipgloss.CompleteColor{TrueColor: "#B392F0", ANSI256: "141", ANSI: "5"}
)

// Glyphs with ASCII fallbacks.
const (
	glyphIdentity      = "●"
	glyphIdentityASCII = "*"
	glyphPrompt        = "❯"
	glyphPromptASCII   = ">"
	glyphBar           = "│"
	glyphBarASCII      = "|"
	glyphDivider       = "─"
	glyphDividerASCII  = "-"
	glyphCheck         = "✓"
	glyphCheckASCII    = "+"
	glyphCross         = "✗"
	glyphCrossASCII    = "x"
	glyphEllipsis      = "…"
	glyphEllipsisASCII = "..."
	glyphTreeLast      = "└─ "
	glyphTreeLastASCII = "+- "
	glyphDotSep        = " · "
	glyphDotSepASCII   = " | "
)

var (
	symIdentity = glyphIdentity
	symPrompt   = glyphPrompt
	symDivider  = glyphDivider
)

func isASCIIMode() bool {
	return os.Getenv("TERM") == "dumb" || os.Getenv("NABD_ASCII") == "1"
}

func isColorDisabled() bool {
	if os.Getenv("TERM") == "dumb" {
		return true
	}
	if v, ok := os.LookupEnv("NO_COLOR"); ok && v != "" {
		return true
	}
	if clicolor, ok := os.LookupEnv("CLICOLOR"); ok && clicolor == "0" {
		if force := os.Getenv("CLICOLOR_FORCE"); force == "" || force == "0" {
			return true
		}
	}
	return false
}

func renderStyledSpan(style lipgloss.Style, text string) string {
	if text == "" || isColorDisabled() {
		return text
	}
	return style.Render(text)
}

func activeIdentityGlyph() string {
	if isASCIIMode() {
		return glyphIdentityASCII
	}
	return glyphIdentity
}

func activePromptGlyph() string {
	if isASCIIMode() {
		return glyphPromptASCII
	}
	return glyphPrompt
}

func activeBarGlyph() string {
	if isASCIIMode() {
		return glyphBarASCII
	}
	return glyphBar
}

func activeCheckGlyph() string {
	if isASCIIMode() {
		return glyphCheckASCII
	}
	return glyphCheck
}

func activeCrossGlyph() string {
	if isASCIIMode() {
		return glyphCrossASCII
	}
	return glyphCross
}

func activeEllipsisGlyph() string {
	if isASCIIMode() {
		return glyphEllipsisASCII
	}
	return glyphEllipsis
}

func activeTreeMidPrefix() string {
	return activeBarGlyph() + " "
}

func activeTreeLastPrefix() string {
	if isASCIIMode() {
		return glyphTreeLastASCII
	}
	return glyphTreeLast
}

func activeInlineSep() string {
	if isASCIIMode() {
		return glyphDotSepASCII
	}
	return glyphDotSep
}

func activeDividerGlyph() string {
	if isASCIIMode() {
		return glyphDividerASCII
	}
	return glyphDivider
}

var asciiBoxBorder = lipgloss.Border{
	Top:         "-",
	Bottom:      "-",
	Left:        "|",
	Right:       "|",
	TopLeft:     "+",
	TopRight:    "+",
	BottomLeft:  "+",
	BottomRight: "+",
}

func activeBoxStyle(base lipgloss.Style) lipgloss.Style {
	if isASCIIMode() {
		return base.Border(asciiBoxBorder)
	}
	return base
}

func init() {
	if isASCIIMode() {
		symIdentity = glyphIdentityASCII
		symPrompt = glyphPromptASCII
		symDivider = glyphDividerASCII
	}
}

// Lipgloss styles for quiet minimal agent UI.
var (
	// Header styles (quiet hairline header)
	headerIdentityStyle     = lipgloss.NewStyle().Foreground(colorAccent)
	headerTitleStyle        = lipgloss.NewStyle().Foreground(colorFg).Bold(true)
	headerMutedStyle        = lipgloss.NewStyle().Foreground(colorMuted)
	headerDividerStyle      = lipgloss.NewStyle().Foreground(colorSubtle)
	headerAutoReadOnlyStyle = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	headerAutoAllStyle      = lipgloss.NewStyle().Foreground(colorDanger).Bold(true)

	// Stream styles (borderless, quiet)
	userPrefixStyle  = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	userTextStyle    = lipgloss.NewStyle().Foreground(colorFg)
	asstPrefixStyle  = lipgloss.NewStyle().Foreground(colorAssistant).Bold(true)
	toolBarStyle     = lipgloss.NewStyle().Foreground(colorMuted)
	toolNameStyle    = lipgloss.NewStyle().Foreground(colorFg).Bold(true)
	toolHintStyle    = lipgloss.NewStyle().Foreground(colorMuted)
	toolSuccessStyle = lipgloss.NewStyle().Foreground(colorAssistant)
	toolErrorStyle   = lipgloss.NewStyle().Foreground(colorDanger)
	toolPendingStyle = lipgloss.NewStyle().Foreground(colorMuted)
	toolTreeStyle    = lipgloss.NewStyle().Foreground(colorMuted)

	toolBadgeReadStyle    = lipgloss.NewStyle().Foreground(colorBadgeRead).Bold(true)
	toolBadgeEditStyle    = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	toolBadgeWebStyle     = lipgloss.NewStyle().Foreground(colorBadgeWeb).Bold(true)
	toolBadgeVerifyStyle  = lipgloss.NewStyle().Foreground(colorBadgeVerify).Bold(true)
	toolBadgeNeutralStyle = lipgloss.NewStyle().Foreground(colorMuted).Bold(true)
	errorBarStyle         = lipgloss.NewStyle().Foreground(colorDanger)
	errorLabelStyle       = lipgloss.NewStyle().Foreground(colorDanger).Bold(true)
	errorTextStyle        = lipgloss.NewStyle().Foreground(colorFg)
	localBarStyle         = lipgloss.NewStyle().Foreground(colorSubtle)
	localTextStyle        = lipgloss.NewStyle().Foreground(colorMuted)

	// Markdown-lite styling (no filled backgrounds)
	mdHeading1Style   = lipgloss.NewStyle().Bold(true).Foreground(colorFg).MarginTop(1)
	mdHeading2Style   = lipgloss.NewStyle().Bold(true).Foreground(colorFg).MarginTop(1)
	mdHeading3Style   = lipgloss.NewStyle().Bold(true).Foreground(colorMuted).MarginTop(1)
	mdBulletStyle     = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	mdInlineCodeStyle = lipgloss.NewStyle().Foreground(colorAccent)
	mdCodeBlockStyle  = lipgloss.NewStyle().Foreground(colorFg).Padding(0, 1)
	mdCodeLangStyle   = lipgloss.NewStyle().Foreground(colorMuted).Italic(true)

	// Diff display styles (quiet foregrounds, no filled colored backgrounds)
	diffAddStyle    = lipgloss.NewStyle().Foreground(colorAssistant)
	diffDelStyle    = lipgloss.NewStyle().Foreground(colorDanger)
	diffHeaderStyle = lipgloss.NewStyle().Foreground(colorMuted).Bold(true)
	diffInfoStyle   = lipgloss.NewStyle().Foreground(colorMuted)

	// Advisory credential warning alert box (only boxed item in stream)
	advisoryAlertBoxStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorDanger).
				Foreground(colorDanger).
				Padding(0, 1).
				MarginBottom(1).
				Bold(true)

	// Composer frame style
	composerBoxStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorSubtle)

	// Footer styles
	footerStatusStyle      = lipgloss.NewStyle().Foreground(colorMuted)
	footerKeyHintStyle     = lipgloss.NewStyle().Foreground(colorMuted)
	scrollPercentStyle     = lipgloss.NewStyle().Foreground(colorMuted)
	scrollBottomReadyStyle = lipgloss.NewStyle().Foreground(colorAssistant)

	// Approval prompt style
	approvalPromptStyle = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)

	// Slash command palette styles
	slashBoxStyle            = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorSubtle)
	slashSelectedPrefixStyle = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	slashSelectedNameStyle   = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	slashSelectedDescStyle   = lipgloss.NewStyle().Foreground(colorFg)
	slashNormalNameStyle     = lipgloss.NewStyle().Foreground(colorFg)
	slashNormalDescStyle     = lipgloss.NewStyle().Foreground(colorMuted)
	slashHintStyle           = lipgloss.NewStyle().Foreground(colorMuted)

	// Welcome screen styles (reusing central tokens)
	welcomeNabdStyle       = lipgloss.NewStyle().Foreground(colorAssistant).Bold(true)
	welcomeCodeStyle       = lipgloss.NewStyle().Foreground(colorFg).Bold(true)
	welcomePulsePeakStyle  = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	welcomePulseLineStyle  = lipgloss.NewStyle().Foreground(colorAssistant)
	welcomeMetaStyle       = lipgloss.NewStyle().Foreground(colorMuted)
	welcomeHintStyle       = lipgloss.NewStyle().Foreground(colorMuted)
	welcomeSandboxOffStyle = lipgloss.NewStyle().Foreground(colorMuted)
	welcomeSandboxOnStyle  = lipgloss.NewStyle().Foreground(colorAssistant)
)

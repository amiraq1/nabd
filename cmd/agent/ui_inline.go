package main

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

const inlineModeEnv = "NABD_INLINE"

// isTermuxEnv reports whether the environment belongs to Termux on Android.
func isTermuxEnv(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	return getenv("TERMUX_VERSION") != "" || strings.Contains(getenv("PREFIX"), "com.termux")
}

// inlineModeEnabled determines whether NabdCoder should run in primary
// scrollback Inline Mode instead of the alternate screen buffer.
// Explicit CLI flags (--inline / --alt-screen / --no-inline) take precedence
// over NABD_INLINE, which takes precedence over Termux auto-detection.
func inlineModeEnabled(args []string, getenv func(string) string) bool {
	flagOverride := 0
	for _, arg := range args {
		switch arg {
		case "--inline":
			flagOverride = 1
		case "--alt-screen", "--no-inline":
			flagOverride = -1
		}
	}
	if flagOverride != 0 {
		return flagOverride > 0
	}
	if getenv != nil {
		switch strings.TrimSpace(getenv(inlineModeEnv)) {
		case "1":
			return true
		case "0":
			return false
		}
	}
	return isTermuxEnv(getenv)
}

func (m *uiModel) renderWidth() int {
	if m.viewport.Width > 0 {
		return m.viewport.Width
	}
	return 80
}

// setInlineMode configures Inline Mode on uiModel, measuring the live TTY
// dimensions when available so the startup banner wraps accurately on narrow screens.
func (m *uiModel) setInlineMode(inline bool) {
	m.inline = inline
	m.pendingInlinePrints = nil
	if !inline {
		m.printedMsgCount = 0
		m.refresh()
		return
	}
	m.textArea.Prompt = activePromptGlyph() + " "
	if f, ok := m.ttyWriter.(interface{ Fd() uintptr }); ok {
		fd := int(f.Fd())
		if term.IsTerminal(fd) {
			if w, h, err := term.GetSize(fd); err == nil && w > 0 {
				m.termHeight = h
				m.viewport.Width = max(20, w)
				m.baseHeight = max(1, h-8)
				m.textInput.Width = max(10, w-4)
				m.textArea.SetWidth(max(10, w-4))
			}
		}
	}
	m.printedMsgCount = len(m.messages)
	m.refresh()
}

// startupInlinePrintCmd builds a single ordered tea.Println command containing
// the compact NABDCODE welcome banner plus any startup local notices.
func (m *uiModel) startupInlinePrintCmd() tea.Cmd {
	if !m.inline {
		return nil
	}
	width := m.renderWidth()
	blocks := []string{renderInlineWelcomeBanner(m, width)}
	toolNamesByID := buildToolNamesByID(m.messages)
	for i := 1; i < len(m.messages); i++ {
		if rendered := renderInlineMessageAt(m.messages, i, toolNamesByID, width); rendered != "" {
			blocks = append(blocks, rendered)
		}
	}
	return tea.Println(strings.Join(blocks, "\n\n"))
}

// renderInlineWelcomeBanner renders the compact NABDCODE welcome banner
// without vertical blank padding for primary-scrollback printing.
func renderInlineWelcomeBanner(m *uiModel, width int) string {
	if width <= 0 {
		width = 80
	}
	height := 6
	if width >= 60 {
		height = 10
	}
	lines := welcomeScreenLines(m, width, height, true)
	divider := renderStyledSpan(headerDividerStyle, strings.Repeat(activeDividerGlyph(), width))
	lines = append(lines, divider)
	return strings.Join(lines, "\n")
}

func renderInlineSessionCleared(width int) string {
	return renderInlineSessionClearedLang(width, langEN)
}

func renderInlineSessionClearedLang(width int, lang uiLang) string {
	if width <= 0 {
		width = 80
	}
	label := tr(lang, msgSessionCleared)
	if isASCIIMode() {
		label = tr(lang, msgSessionClearedASCII)
	}
	return renderDisplayLine(label, toolHintStyle, true, width, true)
}

func renderAssistantInlineMessage(msg Message, width int) string {
	resolved := make(map[string]bool, len(msg.ToolCalls))
	for _, tc := range msg.ToolCalls {
		if tc.ID != "" {
			resolved[tc.ID] = true
		}
	}
	return renderAssistantMessage(msg, resolved, width)
}

func renderInlineMessageAt(messages []Message, idx int, toolNamesByID map[string]string, width int) string {
	if idx < 0 || idx >= len(messages) {
		return ""
	}
	msg := messages[idx]
	switch msg.Role {
	case "system":
		return ""
	case "assistant":
		return renderAssistantInlineMessage(msg, width)
	case "tool":
		toolName := resolveToolName(msg, toolNamesByID)
		return renderToolMessageWithName(msg, toolName, width, isExpandableToolOutput(msg), false)
	default:
		return renderMessageCard(msg, width, false, false)
	}
}

func (m *uiModel) collectInlineMessages() {
	if !m.inline {
		return
	}
	if m.printedMsgCount < 1 && len(m.messages) > 0 && m.messages[0].Role == "system" {
		m.printedMsgCount = 1
	}
	if m.printedMsgCount >= len(m.messages) {
		return
	}
	width := m.renderWidth()
	toolNamesByID := buildToolNamesByID(m.messages)
	for i := m.printedMsgCount; i < len(m.messages); i++ {
		if rendered := renderInlineMessageAt(m.messages, i, toolNamesByID, width); rendered != "" {
			m.pendingInlinePrints = append(m.pendingInlinePrints, rendered)
		}
	}
	m.printedMsgCount = len(m.messages)
}

func (m *uiModel) flushInlineCmd() tea.Cmd {
	if !m.inline {
		return nil
	}
	m.collectInlineMessages()
	if len(m.pendingInlinePrints) == 0 {
		return nil
	}
	// Combine pending blocks into a single tea.Println call so Bubble Tea's
	// concurrent Batch runner can never reorder scrollback output.
	payload := strings.Join(m.pendingInlinePrints, "\n\n")
	m.pendingInlinePrints = nil
	return tea.Println(payload)
}

func (m uiModel) finishInlineCmd(cmd tea.Cmd) (tea.Model, tea.Cmd) {
	printCmd := m.flushInlineCmd()
	if printCmd == nil {
		return m, cmd
	}
	if cmd == nil {
		return m, printCmd
	}
	// Sequence guarantees printLineMessage is processed before cmd (e.g., tea.Quit or startLLM).
	return m, tea.Sequence(printCmd, cmd)
}

func (m *uiModel) pruneMessages(isPending bool) {
	if m.inline {
		m.collectInlineMessages()
	}
	m.messages = pruneSessionMessages(m.messages, defaultSessionUnitsLimit, isPending)
	if m.inline {
		m.printedMsgCount = len(m.messages)
	}
}

func (m *uiModel) queueInlineExpandedTool(idx int) {
	if !m.inline || idx < 0 || idx >= len(m.messages) {
		return
	}
	msg := m.messages[idx]
	if !isExpandableToolOutput(msg) {
		return
	}
	toolNamesByID := buildToolNamesByID(m.messages)
	toolName := resolveToolName(msg, toolNamesByID)
	m.collectInlineMessages()
	m.pendingInlinePrints = append(m.pendingInlinePrints, renderExpandedToolMessage(msg, toolName, m.renderWidth(), false))
}

func (m *uiModel) renderApprovalPrompt(toolName string, width int) string {
	text := m.tf(msgApprovalPrompt, sanitizeForDisplay(toolName))
	if m.activeLang() == langEN {
		return wrapIndented("", "", renderStyledSpan(approvalPromptStyle, text), width)
	}
	return renderDisplayLine(text, approvalPromptStyle, true, width, false)
}

func (m *uiModel) renderDisclosurePrompt(width int) string {
	text := m.t(msgDisclosurePrompt)
	if m.activeLang() == langEN {
		return wrapIndented("", "", renderStyledSpan(approvalPromptStyle, text), width)
	}
	return renderDisplayLine(text, approvalPromptStyle, true, width, false)
}

func (m *uiModel) renderDisclosureAlertBox(width int, warnings []string) string {
	warnWidth := max(10, width-2)
	header := m.t(msgDisclosureAlertHeader)
	if m.activeLang() == langAR && isASCIIMode() {
		header = "[!]  تنبيه إرشادي: احتمال وجود بيانات اعتماد في ناتج الأداة!"
	}
	// Box uses 2 border cols + Padding(0, 1) = 4 horizontal frame cells.
	innerAvail := max(1, warnWidth-4)
	headerRendered := renderDisplayLine(header, lipgloss.Style{}, false, innerAvail, false)
	body := headerRendered + "\n" + strings.Join(warnings, "\n")
	return renderStyledBox(advisoryAlertBoxStyle, warnWidth, body)
}

func (m *uiModel) renderComposerInputView(boxWidth int) string {
	if m.textArea.Value() != "" {
		return m.textArea.View()
	}
	if m.textInput.Value() != "" {
		return m.textInput.View()
	}
	if m.activeLang() != langAR {
		return m.textArea.View()
	}

	promptStr := activePromptGlyph() + " "
	promptRendered := renderStyledSpan(m.textArea.FocusedStyle.Prompt, promptStr)
	promptW := lipgloss.Width(promptStr)
	contentW := boxWidth
	if w := m.textArea.Width(); w > 0 && w < contentW {
		contentW = w
	}
	avail := max(1, contentW-promptW)

	phText := m.t(msgPlaceholderArea)
	if lipgloss.Width(phText) > avail {
		phText = m.t(msgPlaceholderAreaShort)
	}
	phRendered := renderDisplayLine(phText, m.textArea.FocusedStyle.Placeholder, true, avail, true)

	var b strings.Builder
	b.WriteString(promptRendered)
	b.WriteString(phRendered)
	h := max(1, m.textArea.Height())
	for i := 1; i < h; i++ {
		b.WriteByte('\n')
		b.WriteString(promptRendered)
	}
	return b.String()
}

func (m *uiModel) inlineApprovalParts(width int) (prompt string, bodyLines []string, footer string) {
	tc := m.pendingTools[0]
	prompt = m.renderApprovalPrompt(tc.Function.Name, width)
	if m.approval.Summary != "" {
		wrapped := wrapVisualWidth(renderApprovalSummary(m.approval.Summary, width), width)
		bodyLines = strings.Split(wrapped, "\n")
	}
	footer = renderFooter(m, width)
	return prompt, bodyLines, footer
}

func (m *uiModel) queueInlineApprovalOverflowPreview(tc ToolCall) {
	if !m.inline || m.approvalOverflowPrinted || m.termHeight <= 0 || m.approval.Summary == "" {
		return
	}
	width := m.renderWidth()
	prompt, bodyLines, footer := m.inlineApprovalParts(width)
	totalLines := (strings.Count(prompt, "\n") + 1) + len(bodyLines) + (strings.Count(footer, "\n") + 1)
	if totalLines <= m.termHeight {
		return
	}
	m.collectInlineMessages()
	header := renderDisplayLine(m.tf(msgApprovalOverflowHeader, sanitizeSingleLineDisplay(tc.Function.Name)), approvalPromptStyle, true, width, false)
	m.pendingInlinePrints = append(m.pendingInlinePrints, header+"\n"+strings.Join(bodyLines, "\n"))
	m.approvalOverflowPrinted = true
}

// wrapVisualWidth wraps each line by terminal cell width without altering spaces
// or truncating security preview bytes.
func wrapVisualWidth(text string, width int) string {
	if text == "" || width <= 0 {
		return text
	}
	rawLines := strings.Split(text, "\n")
	wrapped := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if lipgloss.Width(line) <= width {
			wrapped = append(wrapped, line)
			continue
		}
		wrapped = append(wrapped, splitByVisualWidth(line, width)...)
	}
	return strings.Join(wrapped, "\n")
}

func (m *uiModel) inlineDisclosureOverhead(width int) int {
	if m.pendingDisclosure == nil {
		return 4
	}
	overhead := 0
	if warnings := advisorySecretWarnings(m.pendingDisclosure.Content); len(warnings) > 0 {
		alert := m.renderDisclosureAlertBox(width, warnings)
		overhead += strings.Count(alert, "\n") + 1
	}
	wrappedPrompt := m.renderDisclosurePrompt(width)
	overhead += strings.Count(wrappedPrompt, "\n") + 1
	footer := renderFooter(m, width)
	overhead += strings.Count(footer, "\n") + 1
	return overhead
}

func (m *uiModel) inlineDisclosureViewportHeight() int {
	if m.termHeight <= 0 {
		if m.viewport.Height > 0 {
			return m.viewport.Height
		}
		return 10
	}
	avail := m.termHeight - m.inlineDisclosureOverhead(m.renderWidth())
	if avail >= 8 {
		return min(12, avail)
	}
	return max(2, avail)
}

func (m *uiModel) inlineView() string {
	width := m.renderWidth()
	var b strings.Builder
	if m.pendingDisclosure != nil {
		b.WriteString(m.viewport.View() + "\n")
		if warnings := advisorySecretWarnings(m.pendingDisclosure.Content); len(warnings) > 0 {
			b.WriteString(m.renderDisclosureAlertBox(width, warnings) + "\n")
		}
		b.WriteString(m.renderDisclosurePrompt(width) + "\n")
		b.WriteString(renderFooter(m, width))
		return b.String()
	}
	if m.awaitingApproval && len(m.pendingTools) > 0 {
		prompt, bodyLines, footer := m.inlineApprovalParts(width)
		promptH := strings.Count(prompt, "\n") + 1
		footerH := strings.Count(footer, "\n") + 1
		b.WriteString(prompt + "\n")
		if len(bodyLines) > 0 {
			if m.termHeight > 0 && promptH+len(bodyLines)+footerH > m.termHeight {
				notice := renderDisplayLine(m.t(msgApprovalOverflowNotice), toolHintStyle, true, width, true)
				avail := m.termHeight - (promptH + footerH + 1)
				if avail > 0 {
					start := len(bodyLines) - avail
					if start < 0 {
						start = 0
					}
					b.WriteString(notice + "\n")
					b.WriteString(strings.Join(bodyLines[start:], "\n") + "\n")
				} else if m.termHeight-promptH-footerH > 0 {
					b.WriteString(notice + "\n")
				}
			} else {
				b.WriteString(strings.Join(bodyLines, "\n") + "\n")
			}
		}
		b.WriteString(footer)
		return b.String()
	}

	if m.streamActive() {
		if preview := m.inlineStreamPreview(width); preview != "" {
			b.WriteString(preview + "\n")
		}
	}
	boxWidth := max(10, width-2)
	inputView := m.renderComposerInputView(boxWidth)
	if m.palette.open {
		b.WriteString(renderSlashPalette(&m.palette, width, m.maxPaletteRows()) + "\n")
	}
	b.WriteString(renderStyledBox(composerBoxStyle, boxWidth, inputView) + "\n")
	b.WriteString(renderFooter(m, width))
	return b.String()
}

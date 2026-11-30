package main

import (
	"context"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/amiraq1/nabd/internal/llm"
)

// streamBaseCache keeps the rendered committed transcript so a tick only
// re-renders the live block, not every earlier message.
type streamBaseCache struct {
	valid   bool
	n       int
	width   int
	expand  bool
	content string
}

func (m *uiModel) streamActive() bool {
	return m.streamBox != nil && m.busy
}

func (m *uiModel) clearStream() {
	m.streamBox = nil
	m.streamText = ""
	m.streamClipped = false
	m.streamChars = 0
	m.streamBase = nil
}

func (m *uiModel) streamClient() (llm.StreamClient, bool) {
	if !m.streamEnabled || m.client == nil {
		return nil, false
	}
	sc, ok := m.client.(llm.StreamClient)
	return sc, ok
}

func (m *uiModel) streamWindow() int {
	if m.inline {
		return streamInlineWindow
	}
	return streamAltWindow
}

// startStream runs the request on a lifecycle-tracked goroutine and returns the
// command that feeds its progress back into Update. The final reply still goes
// through llmResponseMsg, so approvals, disclosure and audit are unchanged.
func (m uiModel) startStream(sc llm.StreamClient, ctx context.Context, gen uint64, req llm.Request) (tea.Model, tea.Cmd) {
	box := newStreamMailbox(ctx)
	m.streamReqID++
	reqID := m.streamReqID
	m.clearStream()
	m.streamBox = box
	started := m.lifecycle.start(func() {
		resp, err := sc.ChatStream(ctx, req, func(d llm.Delta) { box.push(d.Text) })
		box.finish(resp, err)
	})
	if !started {
		m.clearStream()
		return m, m.lifecycle.wrap(func() tea.Msg { return errorMsg{gen: gen, err: context.Canceled} })
	}
	return m, m.lifecycle.wrap(waitStreamCmd(box, gen, reqID))
}

func (m uiModel) handleStreamTick(msg streamTickMsg) (tea.Model, tea.Cmd) {
	if msg.gen != m.taskGen || msg.reqID != m.streamReqID || m.streamBox == nil {
		return m, nil
	}
	snap := m.streamBox.snapshot(m.streamWindow())
	m.streamText, m.streamClipped, m.streamChars = snap.text, snap.clipped, snap.chars
	// Approval and disclosure prompts own the screen. A tick can never arrive
	// while one is open, but if it did it must not repaint over it.
	if m.pendingDisclosure == nil && !m.awaitingApproval {
		m.status = m.tf(msgStatusStreaming, snap.chars)
		m.refreshStreaming()
	}
	return m, m.lifecycle.wrap(waitStreamCmd(m.streamBox, msg.gen, msg.reqID))
}

// liveStreamText is the sanitized text shown in the live block.
func (m *uiModel) liveStreamText() string {
	if m.streamText == "" {
		return ""
	}
	if m.streamClipped {
		return "…\n" + m.streamText
	}
	return m.streamText
}

func (m *uiModel) altStreamBlock() string {
	text := m.liveStreamText()
	if text == "" {
		return ""
	}
	return renderAssistantMessage(Message{Role: "assistant", Content: text}, nil, m.renderWidth())
}

func (m *uiModel) streamBaseContent() string {
	c := m.streamBase
	if c == nil {
		c = &streamBaseCache{}
		m.streamBase = c
	}
	if !c.valid || c.n != len(m.messages) || c.width != m.viewport.Width || c.expand != m.expandLastTool {
		content := renderMessages(m.messages, m.viewport.Width, m.expandLastTool)
		if content != "" {
			content += "\n\n"
		}
		*c = streamBaseCache{valid: true, n: len(m.messages), width: m.viewport.Width, expand: m.expandLastTool, content: content}
	}
	return c.content
}

// refreshStreaming updates the alt-screen viewport for a tick. Unlike refresh
// it follows the bottom only if the user is already there, so reading older
// output is never interrupted.
func (m *uiModel) refreshStreaming() {
	if m.inline || m.pendingDisclosure != nil {
		return
	}
	follow := m.viewport.AtBottom()
	y := m.viewport.YOffset
	content := m.streamBaseContent()
	if block := m.altStreamBlock(); block != "" {
		content += block + "\n\n"
	}
	m.viewport.SetContent(content)
	if follow {
		m.viewport.GotoBottom()
	} else {
		m.viewport.SetYOffset(y)
	}
}

// inlinePreviewRows is the fixed height of the Inline live block. Phones and
// small terminals get none and rely on the status line instead.
func (m *uiModel) inlinePreviewRows() int {
	if m.termHeight < 15 || m.renderWidth() < 30 {
		return 0
	}
	return min(6, max(3, m.termHeight/4))
}

// inlineStreamPreview renders the tail of the live reply in exactly
// inlinePreviewRows lines. Fixed height keeps the composer from jumping, and
// nothing is printed to scrollback until the reply is complete.
func (m *uiModel) inlineStreamPreview(width int) string {
	rows := m.inlinePreviewRows()
	text := m.liveStreamText()
	if rows == 0 || text == "" {
		return ""
	}
	lines := strings.Split(renderAssistantMessage(Message{Role: "assistant", Content: text}, nil, width), "\n")
	if len(lines) > rows {
		lines = lines[len(lines)-rows:]
	}
	for len(lines) < rows {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

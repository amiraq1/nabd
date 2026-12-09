package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/amiraq1/nabd/internal/browser"
	tea "github.com/charmbracelet/bubbletea"
)

// browseApprovalMsg delivers one pending out-of-band browser approval to the
// TUI. The request blocks the browser tool until it is answered.
type browseApprovalMsg struct {
	req *browser.ApprovalRequest
}

// browseApprovalClosedMsg ends the approval listener (manager closed or the
// task context was cancelled).
type browseApprovalClosedMsg struct {
	err error
}

func (m *uiModel) browser() *browser.Manager {
	if m.registry == nil {
		return nil
	}
	return m.registry.BrowserManager()
}

// browseGateCmd arms the listener that turns a browser approval request into
// an approval card. Exactly one listener is outstanding at a time.
func (m *uiModel) browseGateCmd() tea.Cmd {
	mgr := m.browser()
	if mgr == nil || m.lifecycle == nil {
		return nil
	}
	return m.lifecycle.wrap(waitBrowseApproval(mgr, m.lifecycle.ctx))
}

func waitBrowseApproval(mgr *browser.Manager, ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		req, err := mgr.WaitApproval(ctx)
		if err != nil {
			return browseApprovalClosedMsg{err: err}
		}
		return browseApprovalMsg{req: req}
	}
}

// handleBrowseApprovalKey answers the pending browser approval. It returns a
// command that re-arms the listener once the card is dismissed.
func (m *uiModel) handleBrowseApprovalKey(key string, esc bool) tea.Cmd {
	req := m.browseApproval
	if req == nil {
		return nil
	}
	approved := key == "y" || key == "yes"
	rejected := key == "n" || key == "no" || esc
	if !approved && !rejected {
		// Ignore unrelated keys: an approval card cannot be bypassed by typing.
		return nil
	}

	// The decision must reach the blocked tool exactly once; Decide is
	// idempotent, so a double keypress cannot both approve and reject.
	req.Decide(approved)
	m.browseApproval = nil
	m.awaitingApproval = false
	m.approvalOverflowPrinted = false
	m.approval = approvalPreview{}

	if esc {
		m.cancelActiveTask()
		m.status = m.t(msgStatusCancelled)
		m.refresh()
		return m.browseGateCmd()
	}
	if approved {
		if len(m.pendingTools) > 0 {
			m.status = m.tf(msgStatusExecuting, sanitizeForDisplay(m.pendingTools[0].Function.Name))
		}
	} else {
		m.status = m.t(msgStatusCancelled)
	}
	m.refresh()
	return m.browseGateCmd()
}

// handleBrowseCommand is the human-only path for browser state. It never sends
// anything to the model: listings are shown locally, and lifting an
// UNKNOWN_OUTCOME lock requires this explicit TUI command.
func (m *uiModel) handleBrowseCommand(args string) (tea.Model, tea.Cmd) {
	m.clearInput()
	mgr := m.browser()
	if mgr == nil {
		m.messages = append(m.messages, Message{Role: "local", Content: "browse: browser tools are not enabled in this session"})
		m.refresh()
		return *m, nil
	}

	fields := strings.Fields(args)
	if len(fields) > 0 && strings.EqualFold(fields[0], "unknown") {
		if len(fields) < 2 {
			m.messages = append(m.messages, Message{Role: "local", Content: "usage: /browse unknown <session_id> [note]"})
			m.refresh()
			return *m, nil
		}
		sessionID := fields[1]
		note := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(args), fields[0]))
		note = strings.TrimSpace(strings.TrimPrefix(note, sessionID))
		note = sanitizeSingleLineDisplay(note)
		if err := mgr.ResolveUnknownOutcomeFromUI(sessionID, note); err != nil {
			m.messages = append(m.messages, Message{
				Role:    "local",
				Content: "browse: " + sanitizeSingleLineDisplay(err.Error()),
			})
		} else {
			m.messages = append(m.messages, Message{
				Role:    "local",
				Content: fmt.Sprintf("browse: UNKNOWN_OUTCOME lock lifted for session %s", sanitizeForDisplay(sessionID)),
			})
		}
		m.refresh()
		return *m, nil
	}

	infos := mgr.Sessions()
	if len(infos) == 0 {
		m.messages = append(m.messages, Message{Role: "local", Content: "browse: no open browser sessions"})
		m.refresh()
		return *m, nil
	}
	var b strings.Builder
	b.WriteString("browse sessions (host-local):")
	for _, info := range infos {
		state := "ready"
		if info.Locked {
			state = "UNKNOWN_OUTCOME locked (/browse unknown " + info.SessionID + ")"
		}
		fmt.Fprintf(&b, "\n  %s mode=%s %s", info.SessionID, info.Mode, state)
	}
	m.messages = append(m.messages, Message{Role: "local", Content: b.String()})
	m.refresh()
	return *m, nil
}

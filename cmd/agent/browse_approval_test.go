package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nabdbrowse "github.com/amiraq1/nabd-browse"
	"github.com/amiraq1/nabd/internal/browser"
	"github.com/amiraq1/nabd/internal/tools"
	tea "github.com/charmbracelet/bubbletea"
)

// tuiFakeBackend is a scripted browsing session: it asks for out-of-band
// approval on the first click and never launches a browser.
type tuiFakeBackend struct {
	browser.Backend
	id string

	mu         sync.Mutex
	clicks     int
	approved   bool
	approvedID string
	rejected   bool
	unknown    bool
	resolvedBy string
	closed     bool
}

func (b *tuiFakeBackend) ID() string            { return b.id }
func (b *tuiFakeBackend) TargetID() string      { return "target_" + b.id }
func (b *tuiFakeBackend) Mode() nabdbrowse.Mode { return nabdbrowse.ModeInteractiveApproval }
func (b *tuiFakeBackend) Generation() uint64    { return 1 }

func (b *tuiFakeBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	return nil
}

func (b *tuiFakeBackend) Snapshot(ctx context.Context) (*nabdbrowse.Snapshot, error) {
	return b.SnapshotWithOptions(ctx, nabdbrowse.SnapshotOptions{})
}

func (b *tuiFakeBackend) SnapshotWithOptions(_ context.Context, _ nabdbrowse.SnapshotOptions) (*nabdbrowse.Snapshot, error) {
	return &nabdbrowse.Snapshot{
		SchemaVersion: 1,
		SessionID:     b.id,
		TargetID:      "target_" + b.id,
		SnapshotID:    "snap_1",
		Generation:    1,
		URL:           "https://example.test/",
		Title:         "Example",
		UntrustedData: true,
		Nodes: []nabdbrowse.SnapshotNode{
			{Ref: 1, Role: "button", Name: "Submit"},
			{Ref: 2, Role: "textbox", Name: "Email"},
		},
	}, nil
}

func (b *tuiFakeBackend) Extract(ctx context.Context) (*nabdbrowse.ExtractResult, error) {
	return b.ExtractWithOptions(ctx, nabdbrowse.ExtractOptions{Format: nabdbrowse.ExtractFormatText})
}

func (b *tuiFakeBackend) ExtractWithOptions(_ context.Context, opts nabdbrowse.ExtractOptions) (*nabdbrowse.ExtractResult, error) {
	res := &nabdbrowse.ExtractResult{URL: "https://example.test/", Title: "Example", UntrustedData: true,
		Format: string(opts.Format),
		Items:  []nabdbrowse.ExtractItem{{Ref: 1, Role: "heading", Name: "Welcome"}}}
	if opts.Format == nabdbrowse.ExtractFormatMarkdown {
		res.Markdown = "# Welcome"
	}
	return res, nil
}

func (b *tuiFakeBackend) Click(context.Context, nabdbrowse.Ref, ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.clicks++
	if b.unknown {
		return nil, &nabdbrowse.Error{
			Code:      nabdbrowse.ErrCodeUnknownOutcome,
			Reason:    "UNKNOWN_OUTCOME",
			Message:   "page state could not be verified",
			NextStep:  "verify the page read-only and ask a human to lift the lock",
			Retryable: false,
		}
	}
	if !b.approved {
		return nil, &nabdbrowse.Error{
			Code:      nabdbrowse.ErrCodeApprovalRequired,
			Reason:    "HUMAN_APPROVAL_REQUIRED",
			Message:   "action requires out-of-band human approval",
			NextStep:  "obtain out-of-band human approval for approval_id and resubmit",
			Retryable: true,
			Details: map[string]any{
				"approval_id": "apr_tui",
				"summary": nabdbrowse.ApprovalSummary{
					Action:  "click",
					Origin:  "https://example.test",
					Role:    "button",
					Name:    "Submit",
					Reasons: []string{"mutating action"},
				},
			},
		}
	}
	return &nabdbrowse.ActionResult{OK: true, Generation: 1, Settled: true}, nil
}

type tuiFakeControl struct {
	browser.Approver
	b *tuiFakeBackend
}

func (c *tuiFakeControl) Approve(id string) error {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	c.b.approved = true
	c.b.approvedID = id
	return nil
}

func (c *tuiFakeControl) Reject(string) error {
	c.b.mu.Lock()
	c.b.rejected = true
	c.b.mu.Unlock()
	return nil
}

func (c *tuiFakeControl) ResolveUnknownOutcome(res nabdbrowse.UnknownResolution) error {
	c.b.mu.Lock()
	c.b.unknown = false
	c.b.resolvedBy = res.ResolvedBy
	c.b.mu.Unlock()
	return nil
}

func newBrowseTUIModel(t *testing.T, backend *tuiFakeBackend) (uiModel, *tools.Registry) {
	t.Helper()
	dir := t.TempDir()
	reg, err := tools.NewRegistry(dir)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	if err := reg.EnableBrowse(browser.Config{
		Workspace: dir,
		Opener: func(context.Context, nabdbrowse.Options) (browser.Backend, browser.Approver, error) {
			return backend, &tuiFakeControl{b: backend}, nil
		},
	}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}
	return initialModel(reg, &mockClient{}), reg
}

// openBrowseSession starts a fake session and captures its first snapshot, so
// ref-based actions can be issued.
func openBrowseSession(t *testing.T, reg *tools.Registry) (sessionID, snapshotID string) {
	t.Helper()
	mgr := reg.BrowserManager()
	info, err := mgr.Start(context.Background(), browser.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	snap, err := mgr.Snapshot(context.Background(), info.SessionID)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	return info.SessionID, snap.SnapshotID
}

func clickToolCall(sessionID, snapshotID string) ToolCall {
	tc := ToolCall{ID: "call_click", Type: "function"}
	tc.Function.Name = "browser_click"
	tc.Function.Arguments = fmt.Sprintf(`{"session_id":%q,"snapshot_id":%q,"ref":1}`, sessionID, snapshotID)
	return tc
}

func runToolAsync(ctx context.Context, reg *tools.Registry, tc ToolCall) <-chan tea.Msg {
	out := make(chan tea.Msg, 1)
	go func() {
		out <- executeToolCmd(ctx, reg, tc, nil, 0, nil)()
	}()
	return out
}

func TestBrowseApprovalRequiredShowsTUICardAndApproves(t *testing.T) {
	backend := &tuiFakeBackend{id: "sess_tui"}
	m, reg := newBrowseTUIModel(t, backend)
	sessionID, snapshotID := openBrowseSession(t, reg)

	tc := clickToolCall(sessionID, snapshotID)
	m.busy = true
	m.pendingTools = []ToolCall{tc}

	result := runToolAsync(context.Background(), reg, tc)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := reg.BrowserManager().WaitApproval(ctx)
	if err != nil {
		t.Fatalf("WaitApproval: %v", err)
	}
	if m.awaitingApproval {
		t.Fatal("approval card appeared before the TUI received the request")
	}

	updated, _ := m.Update(browseApprovalMsg{req: req})
	um, ok := updated.(uiModel)
	if !ok {
		t.Fatalf("unexpected model type %T", updated)
	}
	if !um.awaitingApproval {
		t.Fatal("APPROVAL_REQUIRED did not stop the tool at the approval gate")
	}
	view := um.View()
	for _, want := range []string{"browser_click", "browse click", "origin=https://example.test", "role=button", "name=Submit"} {
		if !strings.Contains(view, want) {
			t.Fatalf("approval card is missing %q:\n%s", want, view)
		}
	}

	approvedModel, _ := um.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	um2, ok := approvedModel.(uiModel)
	if !ok {
		t.Fatalf("unexpected model type %T", approvedModel)
	}
	if um2.awaitingApproval || um2.browseApproval != nil {
		t.Fatal("approval card did not clear after the human decision")
	}

	var msg tea.Msg
	select {
	case msg = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("approved browser tool did not finish")
	}
	executed, ok := msg.(toolExecutedMsg)
	if !ok {
		t.Fatalf("unexpected tool message %T", msg)
	}
	if strings.HasPrefix(executed.toolMsg.Content, "Error:") || !strings.Contains(executed.toolMsg.Content, `"ok":true`) {
		t.Fatalf("approved action did not succeed: %q", executed.toolMsg.Content)
	}
	if !strings.Contains(executed.toolMsg.Display, "browser_click -> ok") {
		t.Fatalf("unexpected display summary: %q", executed.toolMsg.Display)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.approvedID != "apr_tui" {
		t.Fatalf("HumanControl.Approve was not called with the pending id: %q", backend.approvedID)
	}
	if backend.clicks != 2 {
		t.Fatalf("expected one retry with the single-use approval, got %d attempts", backend.clicks)
	}
}

func TestBrowseApprovalRejectionReachesTheModel(t *testing.T) {
	backend := &tuiFakeBackend{id: "sess_reject"}
	m, reg := newBrowseTUIModel(t, backend)
	sessionID, snapshotID := openBrowseSession(t, reg)

	tc := clickToolCall(sessionID, snapshotID)
	m.busy = true
	m.pendingTools = []ToolCall{tc}
	result := runToolAsync(context.Background(), reg, tc)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := reg.BrowserManager().WaitApproval(ctx)
	if err != nil {
		t.Fatalf("WaitApproval: %v", err)
	}

	updated, _ := m.Update(browseApprovalMsg{req: req})
	um := updated.(uiModel)
	if !um.awaitingApproval {
		t.Fatal("expected an approval card")
	}
	rejectedModel, _ := um.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if rejectedModel.(uiModel).awaitingApproval {
		t.Fatal("approval card did not clear after rejection")
	}

	var msg tea.Msg
	select {
	case msg = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("rejected browser tool did not finish")
	}
	executed := msg.(toolExecutedMsg)
	if !strings.Contains(executed.toolMsg.Content, "rejected by the human operator") {
		t.Fatalf("model was not told about the rejection: %q", executed.toolMsg.Content)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if !backend.rejected {
		t.Fatal("HumanControl.Reject was not called")
	}
	if backend.approved {
		t.Fatal("a rejected action was approved")
	}
	if backend.clicks != 1 {
		t.Fatalf("rejected action ran %d times, want 1", backend.clicks)
	}
}

func TestBrowseUnknownOutcomeStaysLockedAgainstModelTools(t *testing.T) {
	backend := &tuiFakeBackend{id: "sess_unknown", unknown: true}
	m, reg := newBrowseTUIModel(t, backend)
	sessionID, snapshotID := openBrowseSession(t, reg)

	// No model-visible tool can lift the lock.
	for _, name := range []string{"approve", "reject", "resolve_unknown", "eval", "expand",
		"browser_approve", "browser_reject", "browser_resolve_unknown", "browser_eval", "browser_expand"} {
		if reg.Has(name) {
			t.Fatalf("forbidden tool %q is registered", name)
		}
	}
	out := reg.RunHostGated(context.Background(), "browser_resolve_unknown", json.RawMessage(`{"session_id":"`+sessionID+`"}`))
	if !strings.Contains(out, "unknown tool") {
		t.Fatalf("a resolve tool was reachable: %s", out)
	}

	tc := clickToolCall(sessionID, snapshotID)
	msg := (<-runToolAsync(context.Background(), reg, tc)).(toolExecutedMsg)
	if !strings.Contains(msg.toolMsg.Content, "UNKNOWN_OUTCOME") {
		t.Fatalf("expected UNKNOWN_OUTCOME, got %q", msg.toolMsg.Content)
	}

	backend.mu.Lock()
	before := backend.clicks
	backend.mu.Unlock()
	locked := (<-runToolAsync(context.Background(), reg, tc)).(toolExecutedMsg)
	if !strings.Contains(locked.toolMsg.Content, "UNKNOWN_OUTCOME") || !strings.Contains(locked.toolMsg.Content, "locked") {
		t.Fatalf("locked mutation was not explained: %q", locked.toolMsg.Content)
	}
	backend.mu.Lock()
	after := backend.clicks
	backend.mu.Unlock()
	if after != before {
		t.Fatalf("locked mutation reached the browser (%d -> %d)", before, after)
	}

	// Reads stay available.
	readTC := ToolCall{ID: "call_snapshot", Type: "function"}
	readTC.Function.Name = "browser_snapshot"
	readTC.Function.Arguments = fmt.Sprintf(`{"session_id":%q}`, sessionID)
	read := (<-runToolAsync(context.Background(), reg, readTC)).(toolExecutedMsg)
	if !strings.Contains(read.toolMsg.Content, "snap_1") {
		t.Fatalf("snapshot must keep working while locked: %q", read.toolMsg.Content)
	}

	// Only the explicit human TUI command lifts it.
	if next, _ := m.handleBrowseCommand("unknown " + sessionID + " verified the confirmation page"); next == nil {
		t.Fatal("browse command returned no model")
	}
	backend.mu.Lock()
	if backend.resolvedBy != "human-tui" {
		backend.mu.Unlock()
		t.Fatalf("lock was not lifted by the TUI operator: %q", backend.resolvedBy)
	}
	backend.approved = true
	backend.mu.Unlock()

	unlocked := (<-runToolAsync(context.Background(), reg, tc)).(toolExecutedMsg)
	if strings.HasPrefix(unlocked.toolMsg.Content, "Error:") {
		t.Fatalf("click after human resolution failed: %q", unlocked.toolMsg.Content)
	}
}

func TestBrowseApprovalCardIgnoresUnrelatedKeys(t *testing.T) {
	backend := &tuiFakeBackend{id: "sess_keys"}
	m, reg := newBrowseTUIModel(t, backend)
	sessionID, snapshotID := openBrowseSession(t, reg)

	tc := clickToolCall(sessionID, snapshotID)
	m.busy = true
	m.pendingTools = []ToolCall{tc}
	result := runToolAsync(context.Background(), reg, tc)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := reg.BrowserManager().WaitApproval(ctx)
	if err != nil {
		t.Fatalf("WaitApproval: %v", err)
	}
	updated, _ := m.Update(browseApprovalMsg{req: req})
	um := updated.(uiModel)

	other, _ := um.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	umOther := other.(uiModel)
	if !umOther.awaitingApproval || umOther.browseApproval == nil {
		t.Fatal("an unrelated key dismissed the approval card")
	}
	select {
	case msg := <-result:
		t.Fatalf("tool finished before a decision: %#v", msg)
	default:
	}

	// Leave the pending request answered so the manager can shut down cleanly.
	umOther.browseApproval.Decide(false)
	select {
	case msg := <-result:
		if !strings.Contains(msg.(toolExecutedMsg).toolMsg.Content, "rejected") {
			t.Fatalf("unexpected result after reject: %q", msg.(toolExecutedMsg).toolMsg.Content)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rejected tool did not finish")
	}
}

func TestF004HostRejectionLoggedAsDenied(t *testing.T) {
	dir := t.TempDir()
	reg, err := tools.NewRegistry(dir)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	backend := &tuiFakeBackend{id: "sess_audit"}
	if err := reg.EnableBrowse(browser.Config{
		Workspace: dir,
		Opener: func(context.Context, nabdbrowse.Options) (browser.Backend, browser.Approver, error) {
			return backend, &tuiFakeControl{b: backend}, nil
		},
	}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}
	m := initialModel(reg, &mockClient{})
	sessionID, snapshotID := openBrowseSession(t, reg)

	tc := clickToolCall(sessionID, snapshotID)
	m.busy = true
	m.pendingTools = []ToolCall{tc}
	result := runToolAsync(context.Background(), reg, tc)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := reg.BrowserManager().WaitApproval(ctx)
	if err != nil {
		t.Fatalf("WaitApproval: %v", err)
	}
	updated, _ := m.Update(browseApprovalMsg{req: req})
	um := updated.(uiModel)
	um.browseApproval.Decide(false)

	select {
	case msg := <-result:
		if !strings.Contains(msg.(toolExecutedMsg).toolMsg.Content, "rejected") {
			t.Fatalf("unexpected result after reject: %q", msg.(toolExecutedMsg).toolMsg.Content)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rejected tool did not finish")
	}

	auditData, err := os.ReadFile(filepath.Join(dir, ".nabd", "audit.log"))
	if err != nil {
		t.Fatalf("read audit.log: %v", err)
	}
	auditText := string(auditData)
	if !strings.Contains(auditText, `"event":"denied"`) || !strings.Contains(auditText, `"tool":"browser_click"`) {
		t.Fatalf("expected host-gated rejection to be recorded as denied event in audit.log, got:\n%s", auditText)
	}
}

func TestF004FormatToolsDisclosureMatchesRuntimePolicy(t *testing.T) {
	t.Setenv("NABD_WEB_SEARCH", "firecrawl")
	t.Setenv("NABD_FIRECRAWL_API_KEY", "test-key")
	backend := &tuiFakeBackend{id: "sess_tools"}
	m, reg := newBrowseTUIModel(t, backend)

	mutatingBrowser := map[string]bool{
		"browser_goto": true, "browser_click": true, "browser_fill": true,
		"browser_fill_form": true, "browser_select": true, "browser_press": true,
		"browser_scroll": true,
	}
	manualTools := map[string]bool{
		"browser_start": true, "go_verify": true, "mcp_call": true,
		"web_search": true, "web_fetch": true, "memory_save": true,
	}
	readOnlyTools := map[string]bool{
		"read_file": true, "browser_snapshot": true, "browser_extract": true,
		"browser_close": true, "browser_screenshot": true,
	}

	for _, lang := range []uiLang{langEN, langAR} {
		m.lang = lang
		out := m.formatTools()
		roLabel := tr(lang, msgToolsReadOnly)
		hgLabel := tr(lang, msgToolsHostGated)
		manLabel := tr(lang, msgToolsManualApproval)

		lines := strings.Split(out, "\n")
		byName := make(map[string]string)
		for _, line := range lines {
			if !strings.HasPrefix(line, "• ") {
				continue
			}
			rest := strings.TrimPrefix(line, "• ")
			idx := strings.Index(rest, " [")
			if idx > 0 {
				byName[rest[:idx]] = line
			}
		}

		for name := range mutatingBrowser {
			line, ok := byName[name]
			if !ok {
				t.Fatalf("lang=%v missing %s from formatTools:\n%s", lang, name, out)
			}
			if strings.Contains(line, roLabel) {
				t.Fatalf("lang=%v mutating tool %s falsely labeled read-only: %s", lang, name, line)
			}
			if !strings.Contains(line, hgLabel) {
				t.Fatalf("lang=%v mutating tool %s missing host-gated label %q: %s", lang, name, hgLabel, line)
			}
		}
		for name := range manualTools {
			line, ok := byName[name]
			if !ok {
				t.Fatalf("lang=%v missing %s from formatTools", lang, name)
			}
			if strings.Contains(line, roLabel) {
				t.Fatalf("lang=%v manual tool %s falsely labeled read-only: %s", lang, name, line)
			}
			if !strings.Contains(line, manLabel) {
				t.Fatalf("lang=%v manual tool %s missing manual-approval label %q: %s", lang, name, manLabel, line)
			}
		}
		for name := range readOnlyTools {
			line, ok := byName[name]
			if !ok {
				t.Fatalf("lang=%v missing %s from formatTools", lang, name)
			}
			if !reg.IsReadOnly(name) || !strings.Contains(line, roLabel) {
				t.Fatalf("lang=%v read-only tool %s mismatched disclosure: %s", lang, name, line)
			}
		}
	}
}

func TestF004StartupAndAutoAllWarningsReflectRegistryPolicy(t *testing.T) {
	t.Setenv("NABD_WEB_SEARCH", "firecrawl")
	t.Setenv("NABD_FIRECRAWL_API_KEY", "test-key")

	expectedProtected := []string{
		"go_verify", "mcp_call", "browser_start", "memory_save", "web_search", "web_fetch",
		"browser_goto", "browser_click", "browser_fill", "browser_fill_form",
		"browser_select", "browser_press", "browser_scroll",
	}

	for _, lang := range []uiLang{langEN, langAR} {
		backend := &tuiFakeBackend{id: "sess_warn"}
		dir := t.TempDir()
		reg, err := tools.NewRegistry(dir)
		if err != nil {
			t.Fatalf("NewRegistry: %v", err)
		}
		t.Cleanup(func() { _ = reg.Close() })
		if err := reg.EnableBrowse(browser.Config{
			Workspace: dir,
			Opener: func(context.Context, nabdbrowse.Options) (browser.Backend, browser.Approver, error) {
				return backend, &tuiFakeControl{b: backend}, nil
			},
		}); err != nil {
			t.Fatalf("EnableBrowse: %v", err)
		}

		// 1. Startup warning in AutoApproveAll mode.
		mStart := initialModelWithLang(reg, &mockClient{}, lang, AutoApproveAll)
		var startupWarn string
		for _, msg := range mStart.messages {
			if msg.Role == "local" && strings.Contains(msg.Content, "ALL") {
				startupWarn = msg.Content
				break
			}
		}
		for _, toolName := range expectedProtected {
			if !strings.Contains(startupWarn, toolName) {
				t.Fatalf("lang=%v startup AutoApproveAll warning missing %q:\n%s", lang, toolName, startupWarn)
			}
		}

		// 2. /auto help, /auto all prompt, and /auto all activation warning.
		m := initialModelWithLang(reg, &mockClient{}, lang)
		next, _ := m.handleAutoCommand("")
		helpMsg := next.(uiModel).messages[len(next.(uiModel).messages)-1].Content
		for _, toolName := range expectedProtected {
			if !strings.Contains(helpMsg, toolName) {
				t.Fatalf("lang=%v /auto usage missing %q:\n%s", lang, toolName, helpMsg)
			}
		}

		m2 := next.(uiModel)
		next, _ = m2.handleAutoCommand("all")
		promptMsg := next.(uiModel).messages[len(next.(uiModel).messages)-1].Content
		for _, toolName := range expectedProtected {
			if !strings.Contains(promptMsg, toolName) {
				t.Fatalf("lang=%v /auto all confirm prompt missing %q:\n%s", lang, toolName, promptMsg)
			}
		}

		next, _ = next.(uiModel).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		activeWarn := next.(uiModel).messages[len(next.(uiModel).messages)-1].Content
		for _, toolName := range expectedProtected {
			if !strings.Contains(activeWarn, toolName) {
				t.Fatalf("lang=%v /auto all activation warning missing %q:\n%s", lang, toolName, activeWarn)
			}
		}
	}
}

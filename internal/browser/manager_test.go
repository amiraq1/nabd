package browser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	nabdbrowse "github.com/amiraq1/nabd-browse"
)

// fakeBackend is a scripted session that never launches a browser. It mirrors
// the library's contract: mutating actions fail with APPROVAL_REQUIRED until
// the out-of-band control approves them.
type fakeBackend struct {
	id string

	mu            sync.Mutex
	clicks        int
	approved      bool
	approvedID    string
	rejectedID    string
	resolvedBy    string
	unknownClicks bool
	closed        bool
	lastFill      string

	lastSnapshotOpts nabdbrowse.SnapshotOptions
	lastExtractOpts  nabdbrowse.ExtractOptions
	extractCalls     int
	pngBytes         []byte
}

func (f *fakeBackend) ID() string            { return f.id }
func (f *fakeBackend) TargetID() string      { return "target_" + f.id }
func (f *fakeBackend) Mode() nabdbrowse.Mode { return nabdbrowse.ModeInteractiveApproval }
func (f *fakeBackend) Generation() uint64    { return 1 }

func (f *fakeBackend) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeBackend) closedNow() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *fakeBackend) Goto(context.Context, string, ...nabdbrowse.CallOption) (*nabdbrowse.GotoResult, error) {
	return &nabdbrowse.GotoResult{URL: "https://example.test/", Title: "Example", Generation: 1, UntrustedData: true}, nil
}

func (f *fakeBackend) Snapshot(ctx context.Context) (*nabdbrowse.Snapshot, error) {
	return f.SnapshotWithOptions(ctx, nabdbrowse.SnapshotOptions{})
}

func (f *fakeBackend) SnapshotWithOptions(_ context.Context, opts nabdbrowse.SnapshotOptions) (*nabdbrowse.Snapshot, error) {
	f.mu.Lock()
	f.lastSnapshotOpts = opts
	f.mu.Unlock()
	snap := &nabdbrowse.Snapshot{
		SchemaVersion: 1,
		SessionID:     f.id,
		TargetID:      "target_" + f.id,
		SnapshotID:    "snap_1",
		Generation:    1,
		URL:           "https://example.test/",
		Title:         "Example",
		UntrustedData: true,
		Nodes: []nabdbrowse.SnapshotNode{
			{Ref: 1, Role: "button", Name: "Submit"},
			{Ref: 2, Role: "textbox", Name: "Email"},
		},
	}
	if opts.InteractiveOnly {
		snap.FilteredCount = len(snap.Nodes) - 1
		snap.Nodes = snap.Nodes[:1]
	}
	return snap, nil
}

func (f *fakeBackend) Extract(ctx context.Context) (*nabdbrowse.ExtractResult, error) {
	return f.ExtractWithOptions(ctx, nabdbrowse.ExtractOptions{Format: nabdbrowse.ExtractFormatText})
}

func (f *fakeBackend) ExtractWithOptions(_ context.Context, opts nabdbrowse.ExtractOptions) (*nabdbrowse.ExtractResult, error) {
	f.mu.Lock()
	f.lastExtractOpts = opts
	f.extractCalls++
	f.mu.Unlock()
	res := &nabdbrowse.ExtractResult{URL: "https://example.test/", Title: "Example", UntrustedData: true,
		Format: string(opts.Format),
		Items:  []nabdbrowse.ExtractItem{{Ref: 1, Role: "heading", Name: "Welcome"}}}
	if opts.Format == nabdbrowse.ExtractFormatMarkdown {
		res.Markdown = "# Welcome"
	}
	return res, nil
}

func (f *fakeBackend) Click(context.Context, nabdbrowse.Ref, ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clicks++
	if f.unknownClicks {
		return nil, &nabdbrowse.Error{
			Code:      nabdbrowse.ErrCodeUnknownOutcome,
			Reason:    "UNKNOWN_OUTCOME",
			Message:   "page state could not be verified",
			NextStep:  "verify the page read-only and ask a human to lift the lock",
			Retryable: false,
		}
	}
	if !f.approved {
		return nil, &nabdbrowse.Error{
			Code:      nabdbrowse.ErrCodeApprovalRequired,
			Reason:    "HUMAN_APPROVAL_REQUIRED",
			Message:   "action requires out-of-band human approval",
			NextStep:  "obtain out-of-band human approval for approval_id and resubmit",
			Retryable: true,
			Details: map[string]any{
				"approval_id": "apr_1",
				"summary": nabdbrowse.ApprovalSummary{
					Action:      "click",
					Origin:      "https://example.test",
					Role:        "button",
					Name:        "Submit",
					Reasons:     []string{"mutating action"},
					AgentIntent: "submit\nform",
				},
			},
		}
	}
	return &nabdbrowse.ActionResult{OK: true, Generation: 1, Settled: true}, nil
}

func (f *fakeBackend) Fill(_ context.Context, _ nabdbrowse.Ref, value string, _ ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error) {
	f.mu.Lock()
	f.lastFill = value
	f.mu.Unlock()
	return &nabdbrowse.ActionResult{OK: true, Generation: 1, Settled: true}, nil
}

func (f *fakeBackend) FillForm(context.Context, *nabdbrowse.Snapshot, []nabdbrowse.FillFormField, ...nabdbrowse.CallOption) (*nabdbrowse.FillFormResult, error) {
	return &nabdbrowse.FillFormResult{OK: true, Generation: 1, Settled: true}, nil
}

func (f *fakeBackend) Select(context.Context, nabdbrowse.Ref, string, ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error) {
	return &nabdbrowse.ActionResult{OK: true, Generation: 1, Settled: true}, nil
}

func (f *fakeBackend) PressKey(context.Context, nabdbrowse.Ref, string, ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error) {
	return &nabdbrowse.ActionResult{OK: true, Generation: 1, Settled: true}, nil
}

func (f *fakeBackend) Scroll(context.Context, nabdbrowse.Ref, string, ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error) {
	return &nabdbrowse.ActionResult{OK: true, Generation: 1, Settled: true}, nil
}

func (f *fakeBackend) Screenshot(context.Context, ...nabdbrowse.CallOption) (*nabdbrowse.ScreenshotResult, error) {
	f.mu.Lock()
	data := f.pngBytes
	f.mu.Unlock()
	if len(data) == 0 {
		data = []byte("\x89PNG\r\n\x1a\nfake")
	}
	return &nabdbrowse.ScreenshotResult{PNG: data, MimeType: "image/png", UntrustedData: true}, nil
}

type fakeControl struct {
	backend *fakeBackend
	mu      sync.Mutex
}

func (c *fakeControl) Approve(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if id != "apr_1" {
		return errors.New("unknown approval id")
	}
	c.backend.mu.Lock()
	c.backend.approved = true
	c.backend.approvedID = id
	c.backend.mu.Unlock()
	return nil
}

func (c *fakeControl) Reject(id string) error {
	c.backend.mu.Lock()
	c.backend.rejectedID = id
	c.backend.mu.Unlock()
	return nil
}

func (c *fakeControl) Inspect(string) (nabdbrowse.ApprovalSummary, bool) {
	return nabdbrowse.ApprovalSummary{}, false
}

func (c *fakeControl) ResolveUnknownOutcome(res nabdbrowse.UnknownResolution) error {
	c.backend.mu.Lock()
	c.backend.resolvedBy = res.ResolvedBy
	c.backend.unknownClicks = false
	c.backend.mu.Unlock()
	return nil
}

func newFakeManager(t *testing.T, backend *fakeBackend) *Manager {
	t.Helper()
	mgr, err := NewManager(Config{
		Workspace: t.TempDir(),
		Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
			return backend, &fakeControl{backend: backend}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return mgr
}

func startFakeSession(t *testing.T, mgr *Manager) string {
	t.Helper()
	info, err := mgr.Start(context.Background(), StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return info.SessionID
}

func TestApprovalRequiredWaitsForHumanAndRetriesOnce(t *testing.T) {
	backend := &fakeBackend{id: "s1"}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)

	if _, err := mgr.Snapshot(context.Background(), sessionID); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := mgr.Click(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 1})
		done <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := mgr.WaitApproval(ctx)
	if err != nil {
		t.Fatalf("WaitApproval: %v", err)
	}
	summary := req.Summary()
	if strings.ContainsAny(summary, "\r\n") {
		t.Fatalf("approval summary is not a single line: %q", summary)
	}
	if !utf8.ValidString(summary) {
		t.Fatalf("approval summary is not valid UTF-8: %q", summary)
	}
	for _, want := range []string{"browse click", "origin=https://example.test", "role=button", "name=Submit", "session=s1"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("approval summary missing %q: %q", want, summary)
		}
	}

	req.Decide(true)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("approved click failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("approved click did not resume")
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.approvedID != "apr_1" {
		t.Fatalf("Approve was not called with the pending id: %q", backend.approvedID)
	}
	if backend.clicks != 2 {
		t.Fatalf("expected exactly one retry after approval, got %d attempts", backend.clicks)
	}
}

func TestRejectedApprovalDoesNotRunTheAction(t *testing.T) {
	backend := &fakeBackend{id: "s2"}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)
	if _, err := mgr.Snapshot(context.Background(), sessionID); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := mgr.Click(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 1})
		done <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := mgr.WaitApproval(ctx)
	if err != nil {
		t.Fatalf("WaitApproval: %v", err)
	}
	req.Decide(false)

	select {
	case err := <-done:
		if !errors.Is(err, ErrHumanRejected) {
			t.Fatalf("rejected action returned %v, want ErrHumanRejected", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rejected click did not return")
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.clicks != 1 {
		t.Fatalf("rejected action ran %d times, want 1", backend.clicks)
	}
	if backend.rejectedID != "apr_1" {
		t.Fatalf("Reject was not called with the pending id: %q", backend.rejectedID)
	}
}

func TestUnknownOutcomeLocksMutationsAndOnlyHumanResolves(t *testing.T) {
	backend := &fakeBackend{id: "s3", unknownClicks: true}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)
	if _, err := mgr.Snapshot(context.Background(), sessionID); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	if _, err := mgr.Click(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 1}); err == nil || !strings.Contains(err.Error(), "UNKNOWN_OUTCOME") {
		t.Fatalf("expected UNKNOWN_OUTCOME, got %v", err)
	}

	// Mutations stay locked without touching the backend.
	backend.mu.Lock()
	before := backend.clicks
	backend.mu.Unlock()
	if _, err := mgr.Click(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 1}); !errors.Is(err, ErrUnknownOutcomeLocked) {
		t.Fatalf("locked mutation returned %v, want ErrUnknownOutcomeLocked", err)
	}
	backend.mu.Lock()
	if backend.clicks != before {
		t.Fatalf("locked mutation reached the backend (%d -> %d)", before, backend.clicks)
	}
	backend.mu.Unlock()

	// Reads remain available.
	if _, err := mgr.Snapshot(context.Background(), sessionID); err != nil {
		t.Fatalf("snapshot must work while mutations are locked: %v", err)
	}
	if _, err := mgr.Extract(context.Background(), sessionID); err != nil {
		t.Fatalf("extract must work while mutations are locked: %v", err)
	}

	// A resolution without a human identity is refused.
	if err := mgr.ResolveUnknownOutcome(sessionID, nabdbrowse.UnknownResolution{}); err == nil {
		t.Fatal("resolution without resolved_by was accepted")
	}
	if err := mgr.ResolveUnknownOutcomeFromUI(sessionID, "verified the confirmation page"); err != nil {
		t.Fatalf("human resolution failed: %v", err)
	}

	backend.mu.Lock()
	backend.approved = true // the retried click would otherwise ask again
	if backend.resolvedBy != "human-tui" {
		t.Fatalf("resolution was not attributed to the TUI operator: %q", backend.resolvedBy)
	}
	backend.mu.Unlock()

	if _, err := mgr.Click(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 1}); err != nil {
		t.Fatalf("click after human resolution failed: %v", err)
	}
}

func TestStaleSnapshotIsRejectedBeforeTheBackend(t *testing.T) {
	backend := &fakeBackend{id: "s4", approved: true}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)
	if _, err := mgr.Snapshot(context.Background(), sessionID); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	_, err := mgr.Click(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_old", Ref: 1})
	var pub *nabdbrowse.Error
	if !errors.As(err, &pub) || pub.Code != nabdbrowse.ErrCodeStaleRef {
		t.Fatalf("expected STALE_REF, got %v", err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.clicks != 0 {
		t.Fatalf("stale action reached the backend %d times", backend.clicks)
	}
}

func TestSecretsNeverAppearInErrors(t *testing.T) {
	backend := &fakeBackend{id: "s5", approved: true}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)
	if _, err := mgr.Snapshot(context.Background(), sessionID); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	const secret = "SUPER-SECRET-TOKEN"
	_, err := mgr.Fill(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 2, Value: secret, SecretRef: "card"})
	if err == nil {
		t.Fatal("value and secret_ref together were accepted")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked the sensitive value: %v", err)
	}

	_, err = mgr.Fill(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 2, SecretRef: "missing-name"})
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("missing secret_ref error is wrong: %v", err)
	}

	// A configured secret_ref is resolved out-of-band and reaches the browser
	// without being echoed anywhere.
	t.Setenv("NBROWSE_SECRET_CARD", secret)
	if _, err := mgr.Fill(context.Background(), Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 2, SecretRef: "card"}); err != nil {
		t.Fatalf("Fill with secret_ref failed: %v", err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.lastFill != secret {
		t.Fatal("secret_ref was not resolved before the fill")
	}
}

func TestCloseClosesEveryOpenSession(t *testing.T) {
	var (
		mu       sync.Mutex
		backends []*fakeBackend
	)
	next := 0
	mgr, err := NewManager(Config{
		Workspace: t.TempDir(),
		Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
			mu.Lock()
			defer mu.Unlock()
			next++
			b := &fakeBackend{id: fmt.Sprintf("sess_%d", next)}
			backends = append(backends, b)
			return b, &fakeControl{backend: b}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := mgr.Start(context.Background(), StartRequest{}); err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
	}
	if got := len(mgr.Sessions()); got != 2 {
		t.Fatalf("open sessions = %d, want 2", got)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(backends) != 2 {
		t.Fatalf("opened %d backends, want 2", len(backends))
	}
	for _, b := range backends {
		if !b.closedNow() {
			t.Fatalf("session %s was not closed", b.ID())
		}
	}
	if _, err := mgr.Start(context.Background(), StartRequest{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Start after Close returned %v, want ErrClosed", err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestCancelledApprovalRejectsThePendingRequest(t *testing.T) {
	backend := &fakeBackend{id: "s6"}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)
	if _, err := mgr.Snapshot(context.Background(), sessionID); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := mgr.Click(ctx, Action{SessionID: sessionID, SnapshotID: "snap_1", Ref: 1})
		done <- err
	}()

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if _, err := mgr.WaitApproval(waitCtx); err != nil {
		t.Fatalf("WaitApproval: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled approval returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled approval did not return")
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.rejectedID != "apr_1" {
		t.Fatalf("cancelled approval was not rejected: %q", backend.rejectedID)
	}
}

func TestSnapshotForwardsInteractiveOnly(t *testing.T) {
	backend := &fakeBackend{id: "s7"}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)

	snap, err := mgr.SnapshotWithOptions(context.Background(), sessionID, nabdbrowse.SnapshotOptions{InteractiveOnly: true})
	if err != nil {
		t.Fatalf("SnapshotWithOptions: %v", err)
	}
	backend.mu.Lock()
	got := backend.lastSnapshotOpts
	backend.mu.Unlock()
	if !got.InteractiveOnly {
		t.Fatalf("interactive_only was not forwarded to the browser: %+v", got)
	}
	if snap.FilteredCount != 1 {
		t.Fatalf("filtered_count = %d, want 1", snap.FilteredCount)
	}
	if len(snap.Nodes) != 1 {
		t.Fatalf("interactive_only returned %d nodes, want 1", len(snap.Nodes))
	}
	// The filtered snapshot stays cached, so refs still bind to it.
	h, err := mgr.lookup(sessionID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if _, err := mgr.requireSnapshot(h, snap.SnapshotID); err != nil {
		t.Fatalf("filtered snapshot was not cached for ref binding: %v", err)
	}
}

func TestExtractForwardsMarkdownFormat(t *testing.T) {
	backend := &fakeBackend{id: "s8"}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)

	res, err := mgr.ExtractWithOptions(context.Background(), sessionID, nabdbrowse.ExtractOptions{Format: nabdbrowse.ExtractFormatMarkdown})
	if err != nil {
		t.Fatalf("ExtractWithOptions: %v", err)
	}
	backend.mu.Lock()
	got := backend.lastExtractOpts
	backend.mu.Unlock()
	if got.Format != nabdbrowse.ExtractFormatMarkdown {
		t.Fatalf("format was not forwarded to the browser: %q", got.Format)
	}
	if res.Format != "markdown" || res.Markdown == "" {
		t.Fatalf("expected markdown output, got format=%q markdown=%q", res.Format, res.Markdown)
	}

	// The default stays plain text.
	res, err = mgr.Extract(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.Format != "text" {
		t.Fatalf("default extract format = %q, want text", res.Format)
	}
}

func TestExtractRejectsUnsupportedFormat(t *testing.T) {
	backend := &fakeBackend{id: "s9"}
	mgr := newFakeManager(t, backend)
	defer mgr.Close()
	sessionID := startFakeSession(t, mgr)

	for _, format := range []string{"html", "markdownx", "application/json"} {
		_, err := mgr.ExtractWithOptions(context.Background(), sessionID, nabdbrowse.ExtractOptions{Format: nabdbrowse.ExtractFormat(format)})
		if err == nil || !strings.Contains(err.Error(), "unsupported extract format") {
			t.Fatalf("format %q returned %v, want an explicit rejection", format, err)
		}
	}
	backend.mu.Lock()
	calls := backend.extractCalls
	backend.mu.Unlock()
	if calls != 0 {
		t.Fatalf("invalid formats reached the browser %d times", calls)
	}
}

func TestEmbeddedSkillMarkdownMatchesRepoFile(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", ".agents", "skills", "nabd-browse", "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	if got := []byte(nabdbrowse.SkillMarkdown()); !bytes.Equal(got, want) {
		t.Fatalf(".agents/skills/nabd-browse/SKILL.md is not byte-identical to nabdbrowse.SkillMarkdown() (file %d bytes, library %d bytes)", len(want), len(got))
	}
}

func TestF002StartRequestProfilePolicy(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	var capturedOpts []nabdbrowse.Options
	mgr, err := NewManager(Config{
		Workspace: ws,
		Opener: func(_ context.Context, opts nabdbrowse.Options) (Backend, Approver, error) {
			capturedOpts = append(capturedOpts, opts)
			b := &fakeBackend{id: fmt.Sprintf("s%d", len(capturedOpts))}
			return b, &fakeControl{backend: b}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	badReqs := []struct {
		name string
		req  StartRequest
	}{
		{"outside_abs_path", StartRequest{Profile: "persistent", UserDataDir: outside}},
		{"traversal_dotdot", StartRequest{Profile: "persistent", UserDataDir: "../outside"}},
		{"nested_traversal", StartRequest{Profile: "persistent", UserDataDir: "ok/../../outside"}},
		{"reserved_git", StartRequest{Profile: "persistent", UserDataDir: ".git/hooks"}},
		{"reserved_nabd", StartRequest{Profile: "persistent", UserDataDir: ".nabd/x"}},
		{"persistent_missing_dir", StartRequest{Profile: "persistent", UserDataDir: ""}},
		{"ephemeral_with_dir", StartRequest{Profile: "ephemeral", UserDataDir: "prof1"}},
		{"trailing_dot", StartRequest{Profile: "persistent", UserDataDir: "prof."}},
	}
	for _, tc := range badReqs {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if _, err := mgr.Start(context.Background(), tc.req); err == nil {
				t.Fatalf("expected Start(%+v) to reject invalid user_data_dir", tc.req)
			}
		})
	}

	// Symlink escape along .nabd/browse-profiles must be rejected.
	if err := os.MkdirAll(filepath.Join(ws, ".nabd"), 0o700); err != nil {
		t.Fatal(err)
	}
	profilesDir := filepath.Join(ws, ".nabd", "browse-profiles")
	if err := os.Symlink(outside, profilesDir); err == nil {
		if _, err := mgr.Start(context.Background(), StartRequest{Profile: "persistent", UserDataDir: "sym-escape"}); err == nil {
			t.Fatal("expected symlinked browse-profiles directory to be rejected")
		}
		_ = os.Remove(profilesDir)
	}

	// Valid relative persistent profile succeeds and is confined under .nabd/browse-profiles/.
	info, err := mgr.Start(context.Background(), StartRequest{
		Mode:        "interactive-approval",
		Profile:     "persistent",
		UserDataDir: "shop-session",
	})
	if err != nil {
		t.Fatalf("valid persistent profile failed: %v", err)
	}
	if info.SessionID == "" {
		t.Fatal("expected non-empty session_id")
	}
	wantDir := filepath.Join(ws, ".nabd", "browse-profiles", "shop-session")
	if len(capturedOpts) != 1 || capturedOpts[0].UserDataDir != wantDir {
		t.Fatalf("captured UserDataDir = %+v, want %q", capturedOpts, wantDir)
	}
	if _, err := os.Stat(wantDir); err != nil {
		t.Fatalf("expected confined profile directory %q to exist: %v", wantDir, err)
	}
}

func TestF005ScreenshotStorageBoundsAndSafety(t *testing.T) {
	t.Run("max_single_screenshot_size", func(t *testing.T) {
		ws := t.TempDir()
		fb := &fakeBackend{id: "sess_max", pngBytes: bytes.Repeat([]byte("A"), 256)}
		mgr, err := NewManager(Config{
			Workspace: ws,
			Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
				return fb, &fakeControl{backend: fb}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()
		mgr.shotMaxBytes = 128

		info, err := mgr.Start(context.Background(), StartRequest{})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if _, err := mgr.Screenshot(context.Background(), info.SessionID, "too big"); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("expected max screenshot size rejection, got err=%v", err)
		}
		if _, statErr := os.Stat(filepath.Join(ws, ".nabd", shotDirName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected no screenshot dir created on oversized capture, statErr=%v", statErr)
		}
	})

	t.Run("max_count_and_total_quota_cleanup", func(t *testing.T) {
		ws := t.TempDir()
		clock := time.Unix(1_700_000_000, 0)
		var clockMu sync.Mutex
		fb1 := &fakeBackend{id: "sess_one", pngBytes: bytes.Repeat([]byte("1"), 100)}
		fb2 := &fakeBackend{id: "sess_two", pngBytes: bytes.Repeat([]byte("2"), 100)}
		backends := map[string]*fakeBackend{"1": fb1, "2": fb2}
		nextIdx := 0

		mgr, err := NewManager(Config{
			Workspace: ws,
			Now: func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				clock = clock.Add(time.Second)
				return clock
			},
			Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
				nextIdx++
				fb := backends[fmt.Sprintf("%d", nextIdx)]
				return fb, &fakeControl{backend: fb}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()
		mgr.shotMaxBytes = 512
		mgr.shotMaxPerSess = 2
		mgr.shotMaxCount = 3
		mgr.shotMaxTotal = 250 // fits at most two 100-byte screenshots

		s1, err := mgr.Start(context.Background(), StartRequest{})
		if err != nil {
			t.Fatalf("Start s1: %v", err)
		}
		s2, err := mgr.Start(context.Background(), StartRequest{})
		if err != nil {
			t.Fatalf("Start s2: %v", err)
		}

		// Take 3 captures in s1 -> per-session cap (2) and total byte quota (250) retain at most 2.
		for i := 0; i < 3; i++ {
			if _, err := mgr.Screenshot(context.Background(), s1.SessionID, "s1"); err != nil {
				t.Fatalf("s1 screenshot %d: %v", i, err)
			}
		}
		// Take 2 captures in s2 -> total byte quota (250) evicts s1 captures.
		var latest string
		for i := 0; i < 2; i++ {
			shot, err := mgr.Screenshot(context.Background(), s2.SessionID, "s2")
			if err != nil {
				t.Fatalf("s2 screenshot %d: %v", i, err)
			}
			latest = filepath.Base(shot.Path)
		}

		entries, err := os.ReadDir(filepath.Join(ws, ".nabd", shotDirName))
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 2 {
			t.Fatalf("retained count = %d, want 2 (250B quota / 100B shots)", len(entries))
		}
		var totalBytes int64
		var foundLatest bool
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				t.Fatal(err)
			}
			totalBytes += info.Size()
			if e.Name() == latest {
				foundLatest = true
			}
		}
		if totalBytes > 250 {
			t.Fatalf("total screenshot bytes = %d, exceeds quota 250", totalBytes)
		}
		if !foundLatest {
			t.Fatalf("latest screenshot %q missing after eviction", latest)
		}
	})

	t.Run("concurrent_captures_bounded", func(t *testing.T) {
		ws := t.TempDir()
		fb := &fakeBackend{id: "sess_conc", pngBytes: bytes.Repeat([]byte("C"), 64)}
		mgr, err := NewManager(Config{
			Workspace: ws,
			Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
				return fb, &fakeControl{backend: fb}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()
		mgr.shotMaxPerSess = 4
		mgr.shotMaxCount = 4
		mgr.shotMaxTotal = 1024

		s, err := mgr.Start(context.Background(), StartRequest{})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := mgr.Screenshot(context.Background(), s.SessionID, "concurrent")
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent Screenshot failed: %v", err)
			}
		}
		entries, err := os.ReadDir(filepath.Join(ws, ".nabd", shotDirName))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 4 {
			t.Fatalf("retained count after concurrent captures = %d, want 4", len(entries))
		}
	})

	t.Run("invalid_and_traversal_shot_dir_rejected", func(t *testing.T) {
		ws := t.TempDir()
		badDirs := []string{
			"../outside",
			"sub/../../escape",
			".git/shots",
			filepath.Join(ws, ".git", "shots"),
			"shots\x00bad",
			string([]byte{0xff, 0xfe}),
		}
		for _, bad := range badDirs {
			fb := &fakeBackend{id: "sess_bad"}
			mgr, err := NewManager(Config{
				Workspace: ws,
				ShotDir:   bad,
				Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
					return fb, &fakeControl{backend: fb}, nil
				},
			})
			if err != nil {
				continue
			}
			s, err := mgr.Start(context.Background(), StartRequest{})
			if err == nil {
				if _, sErr := mgr.Screenshot(context.Background(), s.SessionID, "bad dir"); sErr == nil {
					_ = mgr.Close()
					t.Fatalf("ShotDir %q unexpectedly allowed", bad)
				}
			}
			_ = mgr.Close()
		}
	})

	t.Run("partial_write_temp_file_cleaned", func(t *testing.T) {
		ws := t.TempDir()
		fb := &fakeBackend{id: "sess_fail", pngBytes: []byte("PNGDATA")}
		mgr, err := NewManager(Config{
			Workspace: ws,
			Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
				return fb, &fakeControl{backend: fb}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()
		mgr.writeShotHook = func(root *os.Root, tmpName string, data []byte) error {
			f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, _ = f.Write(data[:3])
			_ = f.Close()
			return errors.New("simulated partial write failure")
		}

		s, err := mgr.Start(context.Background(), StartRequest{})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if _, err := mgr.Screenshot(context.Background(), s.SessionID, "partial"); err == nil {
			t.Fatal("expected partial write failure")
		}
		entries, err := os.ReadDir(filepath.Join(ws, ".nabd", shotDirName))
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected leftover temp files to be cleaned up, found %d entries", len(entries))
		}
	})

	t.Run("symlink_attempts_rejected", func(t *testing.T) {
		ws := t.TempDir()
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, ".nabd"), 0o700); err != nil {
			t.Fatal(err)
		}
		shotsPath := filepath.Join(ws, ".nabd", shotDirName)
		if err := os.Symlink(outside, shotsPath); err != nil {
			t.Skipf("symlink creation unsupported: %v", err)
		}

		fb := &fakeBackend{id: "sess_sym"}
		mgr, err := NewManager(Config{
			Workspace: ws,
			Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
				return fb, &fakeControl{backend: fb}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()
		s, err := mgr.Start(context.Background(), StartRequest{})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if _, err := mgr.Screenshot(context.Background(), s.SessionID, "symlink dir"); err == nil {
			t.Fatal("expected symlinked screenshot directory to be rejected")
		}
		_ = os.Remove(shotsPath)
		if err := os.MkdirAll(shotsPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "secret.png"), filepath.Join(shotsPath, "evil.png")); err == nil {
			if _, err := mgr.Screenshot(context.Background(), s.SessionID, "symlink file"); err == nil {
				t.Fatal("expected symlink inside screenshot directory to be rejected")
			}
		}
	})

	t.Run("quota_exhaustion_and_disk_full_cleanup", func(t *testing.T) {
		ws := t.TempDir()
		shotsPath := filepath.Join(ws, ".nabd", shotDirName)
		if err := os.MkdirAll(shotsPath, 0o700); err != nil {
			t.Fatal(err)
		}
		// Non-PNG regular file occupies quota without being evictable as a screenshot.
		if err := os.WriteFile(filepath.Join(shotsPath, "blocker.dat"), bytes.Repeat([]byte("X"), 120), 0o600); err != nil {
			t.Fatal(err)
		}
		fb := &fakeBackend{id: "sess_disk", pngBytes: bytes.Repeat([]byte("P"), 40)}
		mgr, err := NewManager(Config{
			Workspace: ws,
			Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
				return fb, &fakeControl{backend: fb}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()
		mgr.shotMaxTotal = 140 // 120 blocker + 40 new > 140

		s, err := mgr.Start(context.Background(), StartRequest{})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if _, err := mgr.Screenshot(context.Background(), s.SessionID, "over quota"); err == nil || !strings.Contains(err.Error(), "storage quota") {
			t.Fatalf("expected storage quota exhausted error, got %v", err)
		}
		if err := os.Remove(filepath.Join(shotsPath, "blocker.dat")); err != nil {
			t.Fatal(err)
		}
		// Simulate disk-full during write after passing quota checks; temp file must be removed.
		mgr.writeShotHook = func(root *os.Root, tmpName string, _ []byte) error {
			f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_ = f.Close()
			return errors.New("ENOSPC: no space left on device")
		}
		if _, err := mgr.Screenshot(context.Background(), s.SessionID, "enospc"); err == nil || !strings.Contains(err.Error(), "ENOSPC") {
			t.Fatalf("expected simulated ENOSPC failure, got %v", err)
		}
		leftovers, err := os.ReadDir(shotsPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(leftovers) != 0 {
			t.Fatalf("expected zero leftover files after ENOSPC cleanup, got %d", len(leftovers))
		}
	})
}

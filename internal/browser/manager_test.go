package browser

import (
	"context"
	"errors"
	"fmt"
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

func (f *fakeBackend) Snapshot(context.Context) (*nabdbrowse.Snapshot, error) {
	return &nabdbrowse.Snapshot{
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
	}, nil
}

func (f *fakeBackend) Extract(context.Context) (*nabdbrowse.ExtractResult, error) {
	return &nabdbrowse.ExtractResult{URL: "https://example.test/", Title: "Example", UntrustedData: true,
		Items: []nabdbrowse.ExtractItem{{Ref: 1, Role: "heading", Name: "Welcome"}}}, nil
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
	return &nabdbrowse.ScreenshotResult{PNG: []byte("\x89PNG\r\n\x1a\nfake"), MimeType: "image/png", UntrustedData: true}, nil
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

package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	nabdbrowse "github.com/amiraq1/nabd-browse"
	"github.com/amiraq1/nabd/internal/browser"
)

var browseToolNames = []string{
	"browser_start",
	"browser_close",
	"browser_goto",
	"browser_snapshot",
	"browser_extract",
	"browser_click",
	"browser_fill",
	"browser_fill_form",
	"browser_select",
	"browser_press",
	"browser_scroll",
	"browser_screenshot",
}

func newBrowseRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	dir := t.TempDir()
	reg, err := NewRegistry(dir)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	if err := reg.EnableBrowse(browser.Config{Workspace: dir}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}
	return reg, dir
}

// paramNames collects every JSON-schema property name reachable from a schema.
func paramNames(schema any, out map[string]bool) {
	switch node := schema.(type) {
	case map[string]any:
		for key, value := range node {
			if key == "properties" {
				if props, ok := value.(map[string]any); ok {
					for name, sub := range props {
						out[name] = true
						paramNames(sub, out)
					}
				}
				continue
			}
			paramNames(value, out)
		}
	case []any:
		for _, item := range node {
			paramNames(item, out)
		}
	}
}

func TestBrowseRegistryExposesOnlyApprovedTools(t *testing.T) {
	reg, _ := newBrowseRegistry(t)

	for _, name := range browseToolNames {
		if !reg.Has(name) {
			t.Fatalf("browsing tool %q is not registered", name)
		}
	}

	forbiddenTools := []string{
		"approve", "reject", "resolve_unknown", "eval", "expand",
		"browser_approve", "browser_reject", "browser_resolve_unknown",
		"browser_eval", "browser_expand",
	}
	for _, name := range forbiddenTools {
		if reg.Has(name) {
			t.Fatalf("forbidden self-approval tool %q is registered", name)
		}
	}

	forbiddenParams := []string{"approved", "confirm", "force", "override", "approval_granted"}
	seen := map[string]bool{}
	for _, def := range reg.OpenAITools() {
		fn, ok := def["function"].(map[string]any)
		if !ok {
			t.Fatalf("malformed tool definition: %#v", def)
		}
		name, _ := fn["name"].(string)
		if !strings.HasPrefix(name, "browser_") {
			continue
		}
		params := map[string]bool{}
		paramNames(fn["parameters"], params)
		for param := range params {
			seen[param] = true
			for _, bad := range forbiddenParams {
				if strings.EqualFold(param, bad) {
					t.Fatalf("tool %q exposes forbidden parameter %q", name, param)
				}
			}
		}
	}
	// Guard the test itself: the walk must actually see the real parameters.
	for _, want := range []string{"session_id", "snapshot_id", "ref", "secret_ref", "approval_id"} {
		if !seen[want] {
			t.Fatalf("parameter walk missed %q; schema traversal is broken", want)
		}
	}
}

func TestMutatingBrowserToolsStayHostGated(t *testing.T) {
	reg, _ := newBrowseRegistry(t)

	mutating := []string{
		"browser_goto", "browser_click", "browser_fill", "browser_fill_form",
		"browser_select", "browser_press", "browser_scroll",
	}
	for _, name := range mutating {
		if !reg.IsHostGated(name) {
			t.Fatalf("%q must obtain its approval through the host gate", name)
		}
		if reg.RequiresApproval(name) {
			t.Fatalf("%q must not be pre-approved before execution", name)
		}
		if !reg.RequiresManualApproval(name) {
			t.Fatalf("%q must never be auto-approved", name)
		}
		if reg.IsReadOnly(name) {
			t.Fatalf("%q must not be classified read-only", name)
		}
		// The registry must refuse a host-gated tool on the unapproved path.
		out := reg.Run(context.Background(), name, json.RawMessage(`{"session_id":"s","snapshot_id":"snap_1","ref":1}`))
		if !strings.Contains(out, "RunHostGated") {
			t.Fatalf("%q was allowed to run without its host gate: %s", name, out)
		}
	}

	for _, name := range []string{"browser_snapshot", "browser_extract", "browser_close", "browser_screenshot"} {
		if !reg.IsReadOnly(name) {
			t.Fatalf("read tool %q must not require registry approval", name)
		}
	}
}

// stubBackend embeds the interface so only the methods the host path touches
// need implementations; it never starts a browser.
type stubBackend struct {
	browser.Backend
	closed bool
}

func (b *stubBackend) ID() string            { return "stub_session" }
func (b *stubBackend) TargetID() string      { return "stub_target" }
func (b *stubBackend) Mode() nabdbrowse.Mode { return nabdbrowse.ModeInteractiveApproval }
func (b *stubBackend) Generation() uint64    { return 1 }
func (b *stubBackend) Close() error          { b.closed = true; return nil }

type stubApprover struct{ browser.Approver }

func (stubApprover) Approve(string) error { return nil }
func (stubApprover) Reject(string) error  { return nil }

func TestRegistryCloseClosesBrowserSessions(t *testing.T) {
	dir := t.TempDir()
	reg, err := NewRegistry(dir, func(string, string) bool { return true })
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	backend := &stubBackend{}
	if err := reg.EnableBrowse(browser.Config{
		Workspace: dir,
		Opener: func(context.Context, nabdbrowse.Options) (browser.Backend, browser.Approver, error) {
			return backend, stubApprover{}, nil
		},
	}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}

	out := reg.Run(context.Background(), "browser_start", json.RawMessage(`{}`))
	if !strings.Contains(out, "stub_session") {
		t.Fatalf("browser_start failed: %s", out)
	}
	if backend.closed {
		t.Fatal("session closed before registry shutdown")
	}
	if err := reg.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !backend.closed {
		t.Fatal("registry shutdown did not close the browser session")
	}
}

func TestEnableBrowseTwiceIsRefused(t *testing.T) {
	reg, dir := newBrowseRegistry(t)
	if err := reg.EnableBrowse(browser.Config{Workspace: dir}); err == nil {
		t.Fatal("EnableBrowse accepted a second manager")
	}
}

func TestF002BrowserStartManualApprovalAndBinding(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	reg, err := NewRegistry(dir)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	defer reg.Close()

	backend := &stubBackend{}
	var openedOpts []nabdbrowse.Options
	if err := reg.EnableBrowse(browser.Config{
		Workspace: dir,
		Opener: func(_ context.Context, opts nabdbrowse.Options) (browser.Backend, browser.Approver, error) {
			openedOpts = append(openedOpts, opts)
			return backend, stubApprover{}, nil
		},
	}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}

	// 1. browser_start must require manual human approval (never auto-approved).
	if !reg.RequiresApproval("browser_start") {
		t.Fatal("browser_start must require approval")
	}
	if !reg.RequiresManualApproval("browser_start") {
		t.Fatal("browser_start must require manual human approval")
	}
	if reg.IsReadOnly("browser_start") {
		t.Fatal("browser_start must not be marked read-only")
	}

	validArgs := json.RawMessage(`{"mode":"interactive-approval","profile":"persistent","user_data_dir":"work-prof"}`)
	if _, err := reg.ApproveAuto("browser_start", validArgs, "all"); err == nil {
		t.Fatal("ApproveAuto(browser_start, all) unexpectedly succeeded")
	}

	// 2. Denied operations must be recorded cleanly in .nabd/audit.log.
	if err := reg.RecordDenied("browser_start", validArgs); err != nil {
		t.Fatalf("RecordDenied(browser_start): %v", err)
	}
	auditBytes, err := os.ReadFile(filepath.Join(dir, ".nabd", "audit.log"))
	if err != nil {
		t.Fatalf("read audit.log: %v", err)
	}
	if !strings.Contains(string(auditBytes), `"tool":"browser_start"`) || !strings.Contains(string(auditBytes), `"event":"denied"`) {
		t.Fatalf("expected denied browser_start event in audit.log, got:\n%s", string(auditBytes))
	}

	// 3. Unauthorized or outside user_data_dir paths are rejected before approval.
	outsideArgs, _ := json.Marshal(map[string]any{
		"mode": "interactive-approval", "profile": "persistent", "user_data_dir": outside,
	})
	if _, err := reg.Approve("browser_start", outsideArgs); err == nil {
		t.Fatal("expected Approve to reject outside absolute user_data_dir")
	}

	// 4. Approved arguments cannot be altered before execution.
	ap, err := reg.Approve("browser_start", validArgs)
	if err != nil {
		t.Fatalf("Approve(validArgs): %v", err)
	}
	tamperedArgs := json.RawMessage(`{"mode":"custom","profile":"persistent","user_data_dir":"work-prof"}`)
	if res := reg.RunApproved(context.Background(), "browser_start", tamperedArgs, ap); !strings.Contains(res, "approval token is invalid or expired") {
		t.Fatalf("expected tampered RunApproved to fail, got: %s", res)
	}

	// 5. Valid manually-approved browser_start succeeds with confined profile directory.
	ap2, err := reg.Approve("browser_start", validArgs)
	if err != nil {
		t.Fatalf("Approve(validArgs) retry: %v", err)
	}
	res := reg.RunApproved(context.Background(), "browser_start", validArgs, ap2)
	if !strings.Contains(res, "stub_session") {
		t.Fatalf("expected valid approved browser_start to succeed, got: %s", res)
	}
	wantDir := filepath.Join(dir, ".nabd", "browse-profiles", "work-prof")
	if len(openedOpts) != 1 || openedOpts[0].UserDataDir != wantDir {
		t.Fatalf("opened UserDataDir = %+v, want %q", openedOpts, wantDir)
	}
}

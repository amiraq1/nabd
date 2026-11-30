package tools

import (
	"context"
	"encoding/json"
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

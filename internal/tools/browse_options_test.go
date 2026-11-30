package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	nabdbrowse "github.com/amiraq1/nabd-browse"
	"github.com/amiraq1/nabd/internal/browser"
)

// optionsBackend records the options the tools forward to the library. The
// embedded interface covers the action methods these tests never call.
type optionsBackend struct {
	browser.Backend
	id string

	mu           sync.Mutex
	snapshotOpts nabdbrowse.SnapshotOptions
	extractOpts  nabdbrowse.ExtractOptions
	extractCalls int
}

func (b *optionsBackend) ID() string            { return b.id }
func (b *optionsBackend) TargetID() string      { return "target_" + b.id }
func (b *optionsBackend) Mode() nabdbrowse.Mode { return nabdbrowse.ModeInteractiveApproval }
func (b *optionsBackend) Generation() uint64    { return 1 }
func (b *optionsBackend) Close() error          { return nil }

func (b *optionsBackend) Snapshot(ctx context.Context) (*nabdbrowse.Snapshot, error) {
	return b.SnapshotWithOptions(ctx, nabdbrowse.SnapshotOptions{})
}

func (b *optionsBackend) SnapshotWithOptions(_ context.Context, opts nabdbrowse.SnapshotOptions) (*nabdbrowse.Snapshot, error) {
	b.mu.Lock()
	b.snapshotOpts = opts
	b.mu.Unlock()
	snap := &nabdbrowse.Snapshot{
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
			{Ref: 2, Role: "heading", Name: "Welcome"},
		},
	}
	if opts.InteractiveOnly {
		snap.FilteredCount = 1
		snap.Nodes = snap.Nodes[:1]
	}
	return snap, nil
}

func (b *optionsBackend) Extract(ctx context.Context) (*nabdbrowse.ExtractResult, error) {
	return b.ExtractWithOptions(ctx, nabdbrowse.ExtractOptions{Format: nabdbrowse.ExtractFormatText})
}

func (b *optionsBackend) ExtractWithOptions(_ context.Context, opts nabdbrowse.ExtractOptions) (*nabdbrowse.ExtractResult, error) {
	b.mu.Lock()
	b.extractOpts = opts
	b.extractCalls++
	b.mu.Unlock()
	res := &nabdbrowse.ExtractResult{
		URL:           "https://example.test/",
		Title:         "Example",
		UntrustedData: true,
		Format:        string(opts.Format),
		Items:         []nabdbrowse.ExtractItem{{Ref: 1, Role: "heading", Name: "Welcome"}},
	}
	if opts.Format == nabdbrowse.ExtractFormatMarkdown {
		res.Markdown = "# Welcome"
	}
	return res, nil
}

func newOptionsRegistry(t *testing.T, backend *optionsBackend) *Registry {
	t.Helper()
	dir := t.TempDir()
	reg, err := NewRegistry(dir, func(string, string) bool { return true })
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	if err := reg.EnableBrowse(browser.Config{
		Workspace: dir,
		Opener: func(context.Context, nabdbrowse.Options) (browser.Backend, browser.Approver, error) {
			return backend, stubApprover{}, nil
		},
	}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}
	return reg
}

func startOptionsSession(t *testing.T, reg *Registry, backend *optionsBackend) {
	t.Helper()
	out := reg.Run(context.Background(), "browser_start", json.RawMessage(`{}`))
	if !strings.Contains(out, backend.id) {
		t.Fatalf("browser_start failed: %s", out)
	}
}

func TestBrowseToolsExposeOptionParameters(t *testing.T) {
	reg, _ := newBrowseRegistry(t)
	params := map[string]bool{}
	for _, def := range reg.OpenAITools() {
		fn, ok := def["function"].(map[string]any)
		if !ok {
			t.Fatalf("malformed tool definition: %#v", def)
		}
		if name, _ := fn["name"].(string); name != "browser_snapshot" && name != "browser_extract" {
			continue
		}
		paramNames(fn["parameters"], params)
	}
	for _, want := range []string{"interactive_only", "format"} {
		if !params[want] {
			t.Fatalf("browser tools do not expose %q", want)
		}
	}
}

func TestBrowserSnapshotForwardsInteractiveOnly(t *testing.T) {
	backend := &optionsBackend{id: "opt_snap"}
	reg := newOptionsRegistry(t, backend)
	startOptionsSession(t, reg, backend)

	out := reg.Run(context.Background(), "browser_snapshot", json.RawMessage(`{"session_id":"opt_snap","interactive_only":true}`))
	if strings.HasPrefix(out, "Error:") {
		t.Fatalf("browser_snapshot failed: %s", out)
	}
	backend.mu.Lock()
	got := backend.snapshotOpts
	backend.mu.Unlock()
	if !got.InteractiveOnly {
		t.Fatalf("interactive_only was not forwarded to the library: %+v", got)
	}
	if !strings.Contains(out, `"filtered_count":1`) {
		t.Fatalf("filtered_count is missing from the tool result: %s", out)
	}
}

func TestBrowserExtractForwardsMarkdownFormat(t *testing.T) {
	backend := &optionsBackend{id: "opt_md"}
	reg := newOptionsRegistry(t, backend)
	startOptionsSession(t, reg, backend)

	out := reg.Run(context.Background(), "browser_extract", json.RawMessage(`{"session_id":"opt_md","format":"markdown"}`))
	if strings.HasPrefix(out, "Error:") {
		t.Fatalf("browser_extract failed: %s", out)
	}
	backend.mu.Lock()
	got := backend.extractOpts
	backend.mu.Unlock()
	if got.Format != nabdbrowse.ExtractFormatMarkdown {
		t.Fatalf("format was not forwarded to the library: %q", got.Format)
	}
	if !strings.Contains(out, `"format":"markdown"`) || !strings.Contains(out, `"markdown":"# Welcome"`) {
		t.Fatalf("markdown output is missing from the tool result: %s", out)
	}
}

func TestBrowserExtractRejectsUnsupportedFormat(t *testing.T) {
	backend := &optionsBackend{id: "opt_bad"}
	reg := newOptionsRegistry(t, backend)
	startOptionsSession(t, reg, backend)

	out := reg.Run(context.Background(), "browser_extract", json.RawMessage(`{"session_id":"opt_bad","format":"html"}`))
	if !strings.Contains(out, "unsupported extract format") {
		t.Fatalf("unsupported format was not rejected explicitly: %s", out)
	}
	backend.mu.Lock()
	calls := backend.extractCalls
	backend.mu.Unlock()
	if calls != 0 {
		t.Fatalf("invalid format reached the library %d times", calls)
	}
}

func TestSkillMarkdownFileMatchesLibrary(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", ".agents", "skills", "nabd-browse", "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	if got := []byte(nabdbrowse.SkillMarkdown()); !bytes.Equal(got, want) {
		t.Fatalf(".agents/skills/nabd-browse/SKILL.md is not byte-identical to nabdbrowse.SkillMarkdown() (file %d bytes, library %d bytes)", len(want), len(got))
	}
}

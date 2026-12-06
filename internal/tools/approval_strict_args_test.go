package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/amiraq1/nabd/internal/browser"
)

// approvalToolUnderTest is one approval-bound tool together with arguments that
// are valid for it, used to probe parser strictness uniformly.
type approvalToolUnderTest struct {
	name     string
	valid    string
	dupKey   string
	extra    string
	trailing string
	setup    func(t *testing.T, dir string)
}

func approvalToolsForStrictness() []approvalToolUnderTest {
	return []approvalToolUnderTest{
		{
			name:     "create_file",
			valid:    `{"path":"new.txt","content":"hello"}`,
			dupKey:   `{"path":"new.txt","content":"FIRST","content":"SECOND"}`,
			extra:    `{"path":"new.txt","content":"hello","extra":1}`,
			trailing: `{"path":"new.txt","content":"hello"}{"x":1}`,
		},
		{
			name:     "edit_file",
			valid:    `{"path":"a.txt","old_text":"alpha","new_text":"beta"}`,
			dupKey:   `{"path":"a.txt","old_text":"alpha","old_text":"beta","new_text":"gamma"}`,
			extra:    `{"path":"a.txt","old_text":"alpha","new_text":"beta","extra":1}`,
			trailing: `{"path":"a.txt","old_text":"alpha","new_text":"beta"}{"x":1}`,
			setup: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:     "web_search",
			valid:    `{"query":"meterpreter","max_results":3}`,
			dupKey:   `{"query":"first","query":"second"}`,
			extra:    `{"query":"q","extra":1}`,
			trailing: `{"query":"q"}{"x":1}`,
		},
		{
			name:     "web_fetch",
			valid:    `{"url":"https://example.com/path"}`,
			dupKey:   `{"url":"https://example.com/a","url":"https://example.com/b"}`,
			extra:    `{"url":"https://example.com/","extra":1}`,
			trailing: `{"url":"https://example.com/"}{"x":1}`,
		},
		{
			name:     "memory_save",
			valid:    `{"kind":"note","title":"title","body":"body"}`,
			dupKey:   `{"title":"first","title":"second","body":"body"}`,
			extra:    `{"title":"title","body":"body","extra":1}`,
			trailing: `{"title":"title","body":"body"}{"x":1}`,
		},
		{
			name:     "browser_start",
			valid:    `{"mode":"read-only","profile":"ephemeral"}`,
			dupKey:   `{"mode":"read-only","mode":"custom","profile":"ephemeral"}`,
			extra:    `{"mode":"read-only","extra":1}`,
			trailing: `{"mode":"read-only"}{"x":1}`,
		},
	}
}

// newApprovalStrictnessRegistry builds a registry whose optional tool families
// (web, browser) are registered so their parsers are actually reachable.
func newApprovalStrictnessRegistry(t *testing.T, dir string) *Registry {
	t.Helper()
	t.Setenv("NABD_WEB_SEARCH", "brave")
	t.Setenv("NABD_BRAVE_API_KEY", "strict-test-key-value")
	t.Setenv("NABD_GEMINI_SEARCH", "")
	reg, err := NewRegistry(dir)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	if err := reg.EnableBrowse(browser.Config{Workspace: dir}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}
	return reg
}

// F-03: every approval-bound tool must reject duplicate JSON keys, unknown
// fields and trailing tokens identically in the preview path and in execution.
func TestApprovalParsersRejectMalformedJSONUniformly(t *testing.T) {
	for _, tc := range approvalToolsForStrictness() {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			reg := newApprovalStrictnessRegistry(t, dir)

			// The valid payload must still be accepted by the preview.
			if _, err := reg.previewForStrictness(tc.name, tc.valid); err != nil {
				t.Fatalf("valid arguments rejected: %v", err)
			}

			for _, bad := range []struct {
				label string
				raw   string
			}{
				{"duplicate_key", tc.dupKey},
				{"unknown_field", tc.extra},
				{"trailing_token", tc.trailing},
			} {
				// Preview path.
				if _, err := reg.previewForStrictness(tc.name, bad.raw); err == nil {
					t.Errorf("%s: preview accepted %s", bad.label, bad.raw)
				}
				// Approval path (token issuance).
				if _, err := reg.Approve(tc.name, json.RawMessage(bad.raw)); err == nil {
					t.Errorf("%s: approval issued a token for %s", bad.label, bad.raw)
				}
				// Execution path: Run for read-only tools, Run without approver
				// otherwise, so the parser is exercised even when a token is not.
				out := reg.Run(context.Background(), tc.name, json.RawMessage(bad.raw))
				if !strings.HasPrefix(out, "Error:") {
					t.Errorf("%s: execution accepted %s -> %q", bad.label, bad.raw, out)
				}
			}
		})
	}
}

// previewForStrictness calls the same preview entry point the TUI uses, so the
// test covers the path that renders the reviewable bytes.
func (r *Registry) previewForStrictness(name, raw string) (ApprovalPreview, error) {
	return r.PreviewApproval(name, json.RawMessage(raw))
}

// F-03: the strictly decoded bytes must be the ones acted on. A file created
// from a duplicate "content" key must never exist, because the request is
// rejected before the write.
func TestCreateFileDuplicateKeyNeverWrites(t *testing.T) {
	dir := t.TempDir()
	reg := newApprovalStrictnessRegistry(t, dir)
	raw := json.RawMessage(`{"path":"dup.txt","content":"FIRST","content":"SECOND"}`)

	if _, err := reg.PreviewApproval("create_file", raw); err == nil {
		t.Fatal("preview accepted duplicate content keys")
	}
	if _, err := reg.Approve("create_file", raw); err == nil {
		t.Fatal("approval issued a token for duplicate content keys")
	}
	if out := reg.Run(context.Background(), "create_file", raw); !strings.HasPrefix(out, "Error:") {
		t.Fatalf("execution accepted duplicate content keys: %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "dup.txt")); !os.IsNotExist(err) {
		t.Fatalf("rejected request still created the target file (err=%v)", err)
	}
}

// F-03: a rejected request must not consume the approval token or mutate the
// file. Pair a valid approval with a malformed execution payload and verify the
// tool refuses and the file is unchanged.
func TestEditFileDuplicateKeyNeverWrites(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(target, []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := newApprovalStrictnessRegistry(t, dir)

	valid := json.RawMessage(`{"path":"a.txt","old_text":"alpha","new_text":"beta"}`)
	approval, err := reg.Approve("edit_file", valid)
	if err != nil {
		t.Fatalf("approve valid args: %v", err)
	}
	dup := json.RawMessage(`{"path":"a.txt","old_text":"alpha","old_text":"beta","new_text":"gamma"}`)
	if out := reg.RunApproved(context.Background(), "edit_file", dup, approval); !strings.HasPrefix(out, "Error:") {
		t.Fatalf("execution accepted duplicate keys: %q", out)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "alpha\n" {
		t.Fatalf("file changed after a rejected request: %q %v", got, err)
	}
}

// F-03: the strict decoder applies equally through MCP's server-side handler,
// which calls Registry.Run directly.
func TestApprovalParsersRejectMalformedJSONConcurrently(t *testing.T) {
	dir := t.TempDir()
	reg := newApprovalStrictnessRegistry(t, dir)

	var wg sync.WaitGroup
	errs := make(chan string, 32)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out := reg.Run(context.Background(), "web_search", json.RawMessage(`{"query":"a","query":"b"}`))
			if !strings.HasPrefix(out, "Error:") {
				errs <- out
			}
		}()
	}
	wg.Wait()
	close(errs)
	for out := range errs {
		t.Errorf("concurrent execution accepted duplicate keys: %q", out)
	}
}

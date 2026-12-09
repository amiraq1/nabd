package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/amiraq1/nabd/internal/browser"
	"github.com/amiraq1/nabd/internal/llm"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestAuditFixes_LoadEffectiveConfigProviderIsolation(t *testing.T) {
	cfgDir := t.TempDir()
	cfgBytes := []byte(`{"provider":"openai","base_url":"https://api.openai.com/v1","model":"gpt-4.1"}`)
	if err := writeSecureFile(cfgDir, "config.json", cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSecureFile(cfgDir, "gemini_api_key", []byte("AIzaSyDummyGeminiKeyForTest12345"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("NABD_PROVIDER", "gemini")
	t.Setenv("NABD_BASE_URL", "")
	t.Setenv("NABD_MODEL", "")
	t.Setenv("NABD_API_KEY", "")
	t.Setenv("NABD_API_KEY_FILE", "")
	t.Setenv("NABD_GEMINI_API_KEY", "")
	t.Setenv("NABD_GEMINI_API_KEY_FILE", "")
	t.Setenv("NABD_TIMEOUT", "")

	cfg, _, err := LoadEffectiveConfig(cfgDir)
	if err != nil {
		t.Fatalf("LoadEffectiveConfig: %v", err)
	}
	if cfg.Provider != llm.ProviderGemini {
		t.Fatalf("Provider = %q, want %q", cfg.Provider, llm.ProviderGemini)
	}
	if cfg.BaseURL != llm.DefaultGeminiBaseURL {
		t.Fatalf("BaseURL = %q, want %q (must not leak saved openai base_url)", cfg.BaseURL, llm.DefaultGeminiBaseURL)
	}
	if cfg.Model != llm.DefaultGeminiModel {
		t.Fatalf("Model = %q, want %q (must not leak saved openai model)", cfg.Model, llm.DefaultGeminiModel)
	}
}

func TestAuditFixes_RunSetupFailsClosedOnSymlinkedConfig(t *testing.T) {
	cfgDir := t.TempDir()
	outside := t.TempDir()
	realCfg := filepath.Join(outside, "real.json")
	if err := os.WriteFile(realCfg, []byte(`{"provider":"openai"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symCfg := filepath.Join(cfgDir, "config.json")
	if err := os.Symlink(realCfg, symCfg); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	var outBuf, errBuf bytes.Buffer
	code := runSetupWithOptions(setupOptions{
		ConfigDir:    cfgDir,
		WorkspaceDir: t.TempDir(),
		Stdin:        strings.NewReader("\n"),
		Stdout:       &outBuf,
		Stderr:       &errBuf,
		IsTerminal:   func() bool { return true },
	})
	if code == 0 {
		t.Fatal("expected runSetupWithOptions to fail closed on symlinked config.json")
	}
	if !strings.Contains(errBuf.String(), "Error reading existing config") {
		t.Fatalf("unexpected stderr: %q", errBuf.String())
	}
}

func TestAuditFixes_IssueApprovalBindsWebSearchAndBrowserStartIdentity(t *testing.T) {
	reg := webSearchTestRegistry(t)
	if err := reg.EnableBrowse(browser.Config{Workspace: reg.WorkDir()}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}
	m := initialModel(reg, &mockClient{}, AutoApproveOff)

	wsArgs := `{"query":"golang security","max_results":2}`
	_, _, canonicalID, err := m.registry.CanonicalWebSearch(json.RawMessage(wsArgs))
	if err != nil {
		t.Fatalf("CanonicalWebSearch: %v", err)
	}
	tcWS := ToolCall{ID: "tc_ws", Type: "function"}
	tcWS.Function.Name = "web_search"
	tcWS.Function.Arguments = wsArgs

	m.approval = approvalPreview{IdentitySHA256: "wrong-identity"}
	if _, err := m.issueApproval(tcWS, ""); err == nil {
		t.Fatal("expected issueApproval to reject mismatched web_search identity")
	}

	m.approval = approvalPreview{IdentitySHA256: canonicalID}
	app, err := m.issueApproval(tcWS, "")
	if err != nil {
		t.Fatalf("issueApproval(web_search): %v", err)
	}
	if app.IdentitySHA256 != canonicalID {
		t.Fatalf("approval IdentitySHA256 = %q, want %q", app.IdentitySHA256, canonicalID)
	}

	bsArgs := `{"mode":"interactive-approval","profile":"ephemeral"}`
	_, _, bsID, err := m.registry.CanonicalBrowserStart(json.RawMessage(bsArgs))
	if err != nil {
		t.Fatalf("CanonicalBrowserStart: %v", err)
	}
	tcBS := ToolCall{ID: "tc_bs", Type: "function"}
	tcBS.Function.Name = "browser_start"
	tcBS.Function.Arguments = bsArgs

	m.approval = approvalPreview{IdentitySHA256: "wrong-browser-id"}
	if _, err := m.issueApproval(tcBS, ""); err == nil {
		t.Fatal("expected issueApproval to reject mismatched browser_start identity")
	}

	m.approval = approvalPreview{IdentitySHA256: bsID}
	if _, err := m.issueApproval(tcBS, ""); err != nil {
		t.Fatalf("issueApproval(browser_start): %v", err)
	}
}

func TestAuditFixes_ManualDisclosureLogsAuditEvents(t *testing.T) {
	dir := t.TempDir()
	m := newTestAgentModel(t, dir, AutoApproveOff)
	m.viewport.YPosition = 2
	m.viewport.Width = 100
	m.viewport.Height = 30

	tc := ToolCall{ID: "call_disc_1", Type: "function"}
	tc.Function.Name = "read_file"
	tc.Function.Arguments = `{"path":"README.md"}`
	m.pendingTools = []ToolCall{tc}
	m.pendingDisclosure = &Message{Role: "tool", ToolCallID: tc.ID, Content: "hello disclosure"}
	m.refreshDisclosure()
	m.viewport.GotoBottom()

	nextModel, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m2 := nextModel.(uiModel)

	m2.pendingTools = []ToolCall{tc}
	m2.pendingDisclosure = &Message{Role: "tool", ToolCallID: tc.ID, Content: "hello denied"}
	m2.refreshDisclosure()
	m2.viewport.GotoBottom()
	_, _ = m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})

	auditBytes, err := os.ReadFile(filepath.Join(dir, ".nabd", "audit.log"))
	if err != nil {
		t.Fatalf("ReadFile(audit.log): %v", err)
	}
	logText := string(auditBytes)
	if !strings.Contains(logText, `"event":"disclosure_approved"`) {
		t.Fatalf("missing disclosure_approved event in audit log:\n%s", logText)
	}
	if !strings.Contains(logText, `"event":"disclosure_denied"`) {
		t.Fatalf("missing disclosure_denied event in audit log:\n%s", logText)
	}
}

func TestAuditFixes_BiDiMixedMultiWordArabicOrder(t *testing.T) {
	clusters := shapeAndGroupSpans([]styledSpan{{text: "hello مرحبا بكم world"}})
	reordered := reorderLinePracticalBiDi(clusters, false)
	var visual strings.Builder
	for _, c := range reordered {
		visual.WriteString(c.text)
	}
	got := visual.String()
	// Shaped Arabic tokens are reversed individually and arranged RTL between them:
	// "بكم" must appear to the left of "مرحبا" in visual LTR terminal cells.
	w1 := shapeArabicText("مرحبا")
	w2 := shapeArabicText("بكم")
	r1 := []rune(w1)
	r2 := []rune(w2)
	rev := func(rs []rune) string {
		out := make([]rune, len(rs))
		for i, r := range rs {
			out[len(rs)-1-i] = r
		}
		return string(out)
	}
	vMarhaba := rev(r1)
	vBikum := rev(r2)
	idxBikum := strings.Index(got, vBikum)
	idxMarhaba := strings.Index(got, vMarhaba)
	if idxBikum < 0 || idxMarhaba < 0 || idxBikum >= idxMarhaba {
		t.Fatalf("expected RTL reading order in mixed LTR line (%q before %q), got %q", vBikum, vMarhaba, got)
	}
}

func TestAuditFixes_TruncateEndPreservesANSI(t *testing.T) {
	styled := "\x1b[33mHelloWorldHeader\x1b[0m"
	got := truncateEnd(styled, 8)
	if lipgloss.Width(got) > 8 {
		t.Fatalf("width = %d > 8 (%q)", lipgloss.Width(got), got)
	}
	if !strings.HasPrefix(got, "\x1b[33m") {
		t.Fatalf("expected leading SGR preserved, got %q", got)
	}
	if !strings.HasSuffix(got, "\x1b[0m") {
		t.Fatalf("expected clean SGR reset suffix, got %q", got)
	}
	if !strings.Contains(got, "…") {
		t.Fatalf("expected ellipsis in %q", got)
	}
}

func TestAuditFixes_WriteSecureFileReplacesExistingAtomically(t *testing.T) {
	dir := t.TempDir()
	const name = "api_key"
	target := filepath.Join(dir, name)

	if err := writeSecureFile(dir, name, []byte("sk-first-secret-key"), 0o600); err != nil {
		t.Fatalf("first writeSecureFile: %v", err)
	}
	if err := writeSecureFile(dir, name, []byte("sk-second-secret-key"), 0o600); err != nil {
		t.Fatalf("second writeSecureFile over existing file: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile after second write: %v", err)
	}
	if string(got) != "sk-second-secret-key" {
		t.Fatalf("content = %q, want %q", got, "sk-second-secret-key")
	}

	if runtime.GOOS == "windows" {
		user := os.Getenv("USERNAME")
		if user != "" {
			if out, err := exec.Command("icacls", target, "/inheritance:r", "/grant:r", user+":(R,W)").CombinedOutput(); err == nil {
				if err := writeSecureFile(dir, name, []byte("sk-third-secret-key"), 0o600); err != nil {
					t.Fatalf("writeSecureFile over owner-(R,W) DACL file failed: %v", err)
				}
				got, err := os.ReadFile(target)
				if err != nil {
					t.Fatalf("ReadFile after DACL update: %v", err)
				}
				if string(got) != "sk-third-secret-key" {
					t.Fatalf("content after DACL update = %q, want %q", got, "sk-third-secret-key")
				}
			} else {
				t.Logf("icacls skipped: %v (%s)", err, out)
			}
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("expected only %q in dir, got %v", name, entries)
	}
}

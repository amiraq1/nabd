package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	nabdbrowse "github.com/amiraq1/nabd-browse"
	"github.com/amiraq1/nabd/internal/browser"
	"github.com/amiraq1/nabd/internal/safefs"
	"github.com/mark3labs/mcp-go/mcp"
)

func TestAuditFixes_RegistryNilCloseAndSafePathAndListDirStrictJSON(t *testing.T) {
	var nilReg *Registry
	if err := nilReg.Close(); err != nil {
		t.Fatalf("(*Registry)(nil).Close() returned error: %v", err)
	}

	dir := t.TempDir()
	reg := newTestRegistryWithCleanup(t, dir)

	if runtime.GOOS == "windows" {
		for _, ads := range []string{"secret.txt:stream", ".env::$DATA", "sub\\file:Zone.Identifier"} {
			if _, err := reg.resolveSafePath(ads); err == nil {
				t.Fatalf("expected Windows ADS path %q to be rejected", ads)
			}
		}
	}

	out := reg.Run(context.Background(), "list_dir", json.RawMessage(`{"path":`))
	if !strings.Contains(strings.ToLower(out), "error") {
		t.Fatalf("expected list_dir to fail on malformed JSON, got: %s", out)
	}
}

func TestAuditFixes_NewRegistryLateFailureDoesNotLeakRetention(t *testing.T) {
	dir := t.TempDir()
	// Warm up baseline goroutines before measuring.
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	before := runtime.NumGoroutine()

	t.Setenv(MCPConfigEnv, filepath.Join(t.TempDir(), "does-not-exist-mcp.json"))
	if _, err := NewRegistry(dir, nil); err == nil {
		t.Fatal("expected NewRegistry to fail when NABD_MCP_CONFIG points to missing file")
	}
	time.Sleep(40 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before {
		t.Fatalf("goroutine count increased after failed NewRegistry: before=%d after=%d", before, after)
	}
}

func TestAuditFixes_CollectMCPTextNilGuard(t *testing.T) {
	var res *mcp.CallToolResult
	if got := collectMCPTextWithLimit(res, 1024); got != "(no text content returned)" {
		t.Fatalf("unexpected output for nil CallToolResult: %q", got)
	}
}

func TestAuditFixes_REAConfigUppercaseAndSymlinkTarget(t *testing.T) {
	binPath, binSum := fakeExecutable(t)
	guardPath, guardSum := fakeExecutable(t)
	targetDir := t.TempDir()

	t.Setenv(REAMCPBinEnv, binPath)
	t.Setenv(REAMCPSHA256Env, strings.ToUpper(binSum))
	t.Setenv(REATargetDirEnv, targetDir)
	t.Setenv(REAMCPGuardEnv, guardPath)
	t.Setenv(REAMCPGuardSHA256Env, strings.ToUpper(guardSum))

	cfg, err := LoadREAConfigFromEnv()
	if err != nil {
		t.Fatalf("LoadREAConfigFromEnv with uppercase SHA-256 failed: %v", err)
	}
	if cfg == nil || cfg.BinSHA256 != binSum || cfg.Server.GuardSHA256 != guardSum {
		t.Fatalf("expected normalized lowercase digests, got %+v", cfg)
	}

	// Interior control characters in target dir must fail closed.
	t.Setenv(REATargetDirEnv, targetDir+"\ninjected")
	if _, err := LoadREAConfigFromEnv(); err == nil {
		t.Fatal("expected newline in NABD_REA_TARGET_DIR to be rejected")
	}

	// Symlinked target dir must fail closed.
	symTarget := filepath.Join(t.TempDir(), "sym_target")
	if err := os.Symlink(targetDir, symTarget); err == nil {
		t.Setenv(REATargetDirEnv, symTarget)
		if _, err := LoadREAConfigFromEnv(); err == nil || !strings.Contains(strings.ToLower(err.Error()), "symlink") {
			t.Fatalf("expected symlinked NABD_REA_TARGET_DIR rejection, got: %v", err)
		}
	}
}

func TestAuditFixes_LoadMCPConfigUppercaseAndErrWrap(t *testing.T) {
	exe, exeSum := fakeExecutable(t)
	guard, guardSum := fakeExecutable(t)

	cfgPath := writeAllowlist(t, MCPServerConfig{
		Executable:  exe,
		SHA256:      strings.ToUpper(exeSum),
		Guard:       guard,
		GuardSHA256: strings.ToUpper(guardSum),
	})
	cfg, err := LoadMCPConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadMCPConfig uppercase digest failed: %v", err)
	}
	if srv, ok := cfg.servers["probe"]; !ok || srv.Config.SHA256 != exeSum || srv.Config.GuardSHA256 != guardSum {
		t.Fatalf("expected normalized lowercase digests, got %+v (ok=%v)", srv, ok)
	}

	// Verify wrapped safefs.ErrSymlink is preserved with errors.Is.
	symExe := filepath.Join(t.TempDir(), "sym_exe_wrap")
	if err := os.Symlink(exe, symExe); err == nil {
		symCfg := writeAllowlist(t, MCPServerConfig{
			Executable:  symExe,
			SHA256:      exeSum,
			Guard:       guard,
			GuardSHA256: guardSum,
		})
		_, err := LoadMCPConfig(symCfg)
		if !errors.Is(err, safefs.ErrSymlink) {
			t.Fatalf("expected wrapped safefs.ErrSymlink, got: %v", err)
		}
	}

	// Verify digest mismatch error has clean message without "(err=<nil>)".
	badSum := sha256.Sum256([]byte("wrong"))
	badCfg := writeAllowlist(t, MCPServerConfig{
		Executable:  exe,
		SHA256:      hex.EncodeToString(badSum[:]),
		Guard:       guard,
		GuardSHA256: guardSum,
	})
	if _, err := LoadMCPConfig(badCfg); err == nil || strings.Contains(err.Error(), "<nil>") {
		t.Fatalf("unexpected mismatch error: %v", err)
	}
}

func TestAuditFixes_BrowserScrollValidatesRefAndRequiredFields(t *testing.T) {
	dir := t.TempDir()
	reg, err := NewRegistry(dir, func(string, string) bool { return true })
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	backend := &stubBackend{}
	if err := reg.EnableBrowse(browser.Config{
		Workspace: dir,
		Opener: func(context.Context, nabdbrowse.Options) (browser.Backend, browser.Approver, error) {
			return backend, stubApprover{}, nil
		},
	}); err != nil {
		t.Fatalf("EnableBrowse: %v", err)
	}

	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"missing_session_id", `{"snapshot_id":"snap_1","direction":"down"}`, "session_id"},
		{"missing_snapshot_id", `{"session_id":"s1","direction":"down"}`, "snapshot_id"},
		{"zero_ref", `{"session_id":"s1","snapshot_id":"snap_1","direction":"down","ref":0}`, "ref"},
		{"negative_ref", `{"session_id":"s1","snapshot_id":"snap_1","direction":"down","ref":-3}`, "ref"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := reg.RunHostGated(context.Background(), "browser_scroll", json.RawMessage(tc.args))
			if !strings.Contains(strings.ToLower(out), tc.want) {
				t.Fatalf("expected error mentioning %q, got: %s", tc.want, out)
			}
		})
	}
}

func TestAuditFixes_GrepSearchTruncatesAtMaxDepth(t *testing.T) {
	dir := t.TempDir()
	cur := dir
	for i := 0; i <= maxGrepDepth+1; i++ {
		cur = filepath.Join(cur, "d")
		if err := os.MkdirAll(cur, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(cur, "deep.txt"), "NEEDLE_DEEP\n", 0o600)
	reg := newTestRegistryWithCleanup(t, dir)

	res := decodeGrep(t, runGrep(t, reg, `{"query":"NEEDLE_DEEP"}`))
	if !res.Truncated {
		t.Fatalf("expected Truncated=true when directory exceeds maxGrepDepth=%d, got %+v", maxGrepDepth, res)
	}
	if len(res.Matches) != 0 {
		t.Fatalf("expected zero matches beyond maxGrepDepth, got %+v", res.Matches)
	}
}

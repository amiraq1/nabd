package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/amiraq1/nabd/internal/sandbox"
)

// TestSandboxUnavailableKeepsRestrictedToolsDisabled proves that go_verify and
// mcp_call do not run when no isolation backend has been proven, whatever the
// reason: no opt-in, no MCP allowlist, or a platform without a backend
// (Windows, and Android/Termux where sandbox_other.go is compiled).
//
// A marker script that would be executed by an unsandboxed fallback is placed
// first on PATH, so a silent downgrade shows up as a created file.
func TestSandboxUnavailableKeepsRestrictedToolsDisabled(t *testing.T) {
	cases := []struct {
		name  string
		optIn string
	}{
		{name: "no opt-in", optIn: ""},
		{name: "opt-in without an allowlist", optIn: "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "spawned")
			binDir := t.TempDir()
			script := "#!/bin/sh\ntouch '" + marker + "'\n"
			name := "go"
			if runtime.GOOS == "windows" {
				name, script = "go.bat", "@echo off\r\ntype nul > \""+marker+"\"\r\n"
			}
			if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("NABD_EXEC_SANDBOX", tc.optIn)
			t.Setenv(MCPConfigEnv, "")

			r, err := NewRegistry(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.Close() })

			err = r.EnableExecution(context.Background())
			if err == nil {
				t.Fatal("EnableExecution succeeded without a proven sandbox")
			}
			if !errors.Is(err, sandbox.ErrUnavailable) {
				t.Fatalf("EnableExecution error = %v, want sandbox.ErrUnavailable", err)
			}

			for _, call := range []struct {
				tool string
				args string
			}{
				{"go_verify", `{"package":"./..."}`},
				{"mcp_call", `{"command":"probe","tool":"probe"}`},
			} {
				raw := json.RawMessage(call.args)
				approval, aerr := r.Approve(call.tool, raw)
				if aerr != nil {
					// Not being able to approve is also a closed gate.
					continue
				}
				out := r.RunApproved(context.Background(), call.tool, raw, approval)
				if !strings.Contains(out, "Error") {
					t.Fatalf("%s ran without a sandbox: %q", call.tool, out)
				}
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("an unsandboxed process was started")
			}
		})
	}
}

// On a platform without any backend, the explicit opt-in must still fail
// closed. This is the Windows and Android/Termux case; Linux has a backend.
func TestSandboxUnsupportedPlatformIgnoresOptIn(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("linux has a sandbox backend; covered by the TestSandbox* integration tests")
	}
	t.Setenv("NABD_EXEC_SANDBOX", "1")
	if b, err := sandbox.Enabled(context.Background(), true); err == nil || b != nil {
		t.Fatalf("sandbox.Enabled on %s = (%v, %v), want an error and no backend", runtime.GOOS, b, err)
	}
}

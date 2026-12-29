//go:build linux && !android

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRealBubblewrapMaskDestinationReplacementReproducesLeak deterministically
// replaces workspace mask components after Nabd's mask validation has finished
// and before the real Bubblewrap process mounts the masks. It characterizes
// the unresolved destination TOCTOU: bubblewrap 0.9.0 follows the replacement
// symlinks at the mask destinations, moving the mask onto publish.txt and
// publishdir while the original secret files (renamed to non-masked names)
// stay visible in /workspace.
//
// This test asserts the currently observed vulnerable behaviour so the audit
// does not claim the mask-destination race is closed. If a future bubblewrap
// or design pins mask destinations, replace the assertions with the secure
// outcome and update the report.
func TestRealBubblewrapMaskDestinationReplacementReproducesLeak(t *testing.T) {
	_ = requireBwrap(t)
	setupHelpers(t)

	src := `package main

import (
	"fmt"
	"os"
)

func main() {
	for _, p := range []string{
		"/workspace/moved-env.txt",
		"/workspace/publish.txt",
		"/workspace/moved-git/config",
		"/workspace/publishdir/file",
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			fmt.Printf("ERR %s %v\n", p, err)
			continue
		}
		fmt.Printf("READ %s %s\n", p, string(b))
	}
}
`
	probe := buildProgram(t, t.TempDir(), "maskprobe", src, "")
	ws := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(".env", "SECRET-ENV")
	mustWrite(".git/config", "SECRET-GIT")
	mustWrite("publish.txt", "PUBLISH")
	mustWrite("publishdir/file", "PUBDIR")
	wsInfo, err := os.Stat(ws)
	if err != nil {
		t.Fatal(err)
	}

	cfg := productionConfig()
	cfg.afterMaskValidation = func(workspacePath string, workspaceFD *os.File) {
		if st, err := workspaceFD.Stat(); err != nil || !os.SameFile(wsInfo, st) {
			t.Errorf("pinned workspace fd does not match workspace: %v", err)
		}
		if err := os.Rename(filepath.Join(workspacePath, ".env"), filepath.Join(workspacePath, "moved-env.txt")); err != nil {
			t.Errorf("move .env: %v", err)
			return
		}
		if err := os.Symlink("publish.txt", filepath.Join(workspacePath, ".env")); err != nil {
			t.Errorf("replace .env with symlink: %v", err)
			return
		}
		if err := os.Rename(filepath.Join(workspacePath, ".git"), filepath.Join(workspacePath, "moved-git")); err != nil {
			t.Errorf("move .git: %v", err)
			return
		}
		if err := os.Symlink("publishdir", filepath.Join(workspacePath, ".git")); err != nil {
			t.Errorf("replace .git with symlink: %v", err)
		}
	}
	b := newLinuxBackend(cfg)
	t.Cleanup(func() { _ = b.Close() })
	if !b.Available() {
		t.Fatalf("test setup: %s", b.UnavailableReason())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd, err := b.Wrap(ctx, Profile{
		WorkDir:           ws,
		WritableWorkspace: true,
		MaskedDirs:        []string{".git"},
		MaskedFiles:       []string{".env"},
		Env:               []string{"HOME=/tmp"},
		MemoryLimitBytes:  1 << 30,
		ProcessLimit:      32,
	}, probe)
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sandbox probe failed: %v\n%s", err, out)
	}
	text := string(out)
	t.Logf("real bubblewrap output after deterministic mask-component replacement:\n%s", text)
	if !strings.Contains(text, "READ /workspace/moved-env.txt SECRET-ENV") {
		t.Fatalf("expected moved .env secret to remain readable through the raced mask; output:\n%s", text)
	}
	if !strings.Contains(text, "READ /workspace/moved-git/config SECRET-GIT") {
		t.Fatalf("expected moved .git secret to remain readable through the raced mask; output:\n%s", text)
	}
	if !strings.Contains(text, "ERR /workspace/publish.txt") {
		t.Fatalf("expected bubblewrap to follow the .env symlink and mask publish.txt; output:\n%s", text)
	}
	if !strings.Contains(text, "ERR /workspace/publishdir/file") {
		t.Fatalf("expected bubblewrap to follow the .git symlink and mount tmpfs over publishdir; output:\n%s", text)
	}
}

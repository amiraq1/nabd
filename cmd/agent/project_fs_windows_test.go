//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/amiraq1/nabd/internal/safefs"
	"github.com/amiraq1/nabd/internal/safefs/safefstest"
)

// NB-FS-01 regression tests for the project command and skill readers. Each one
// verifies a directory, swaps it for a junction to a directory outside the
// workspace, and then lets the reader open its child by path.

func projectRoot(t *testing.T, ws string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestReadSkillFileRejectsSwappedSkillsDir(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	skills := filepath.Join(ws, ".agents", "skills")
	for _, p := range []string{filepath.Join(skills, "demo"), filepath.Join(outside, "demo")} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(skills, "demo", "SKILL.md"), []byte("INSIDE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "demo", "SKILL.md"), []byte("OUTSIDE-SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := projectRoot(t, ws)

	data, err := readSkillFileNoFollow(root, "demo", 1<<16)
	if err != nil || string(data) != "INSIDE\n" {
		t.Fatalf("control read = %q, %v", data, err)
	}

	swapped := safefstest.SwapOnVerify(t, skills, outside)
	data, err = readSkillFileNoFollow(root, "demo", 1<<16)
	if !swapped() {
		t.Fatal("the swap never happened; the test does not exercise the race")
	}
	if !errors.Is(err, safefs.ErrPathChanged) || len(data) != 0 {
		t.Fatalf("readSkillFileNoFollow = (%q, %v), want ErrPathChanged and no data", data, err)
	}
}

func TestScanCommandsDirRejectsSwappedCommandsDir(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	cmds := filepath.Join(ws, ".nabd", "commands")
	if err := os.MkdirAll(cmds, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmds, "inside.md"), []byte("INSIDE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "outside.md"), []byte("OUTSIDE-SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := projectRoot(t, ws)

	var seen []string
	collect := func(name string, _, _ bool, _ func(int64) ([]byte, error)) bool {
		seen = append(seen, name)
		return true
	}
	if _, err := scanCommandsDirNoFollow(context.Background(), root, 10, collect); err != nil || len(seen) != 1 || seen[0] != "inside.md" {
		t.Fatalf("control scan = %v, %v", seen, err)
	}

	seen = nil
	swapped := safefstest.SwapOnVerify(t, cmds, outside)
	_, err := scanCommandsDirNoFollow(context.Background(), root, 10, collect)
	if !swapped() {
		t.Fatal("the swap never happened; the test does not exercise the race")
	}
	if !errors.Is(err, safefs.ErrPathChanged) || len(seen) != 0 {
		t.Fatalf("scan through a swapped commands dir = (%v, %v), want ErrPathChanged and no entries", seen, err)
	}
}

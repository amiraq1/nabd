package audit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkpointEnv prepares a workspace and an external checkpoint location that
// are separate directories, as the feature requires.
func checkpointEnv(t *testing.T) (workspace, cpFile string) {
	t.Helper()
	workspace = t.TempDir()
	cpFile = filepath.Join(t.TempDir(), "audit.checkpoint")
	t.Setenv(CheckpointEnv, cpFile)
	t.Setenv(AnchorEnv, "test-anchor-secret")
	return workspace, cpFile
}

func openLog(t *testing.T, workspace string) (*Log, error) {
	t.Helper()
	root, err := os.OpenRoot(workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return Open(root)
}

func writeEvents(t *testing.T, l *Log, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := l.Write(Event{Event: "applied", Tool: "edit_file", Detail: "f.go"}); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCheckpointRejectsRestoredOlderSnapshot is the NB-AUD-01 regression test.
// An older .nabd snapshot carries a valid HMAC chain, so without an external
// anchor a fresh process accepts it and the newer events vanish unnoticed.
func TestCheckpointRejectsRestoredOlderSnapshot(t *testing.T) {
	workspace, cpFile := checkpointEnv(t)
	nabd := filepath.Join(workspace, ".nabd")

	l, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l, 3)
	backup := filepath.Join(t.TempDir(), "backup")
	copyTree(t, nabd, backup)

	writeEvents(t, l, 4) // events 4..7 exist only in the current directory

	// Attacker restores the signed snapshot taken at sequence 3.
	if err := os.RemoveAll(nabd); err != nil {
		t.Fatal(err)
	}
	copyTree(t, backup, nabd)

	// The restored directory is internally valid: it opens fine without the
	// external anchor, which is exactly the gap being closed.
	t.Setenv(CheckpointEnv, "")
	if _, err := openLog(t, workspace); err != nil {
		t.Fatalf("control: restored snapshot should be self-consistent, got %v", err)
	}

	t.Setenv(CheckpointEnv, cpFile)
	_, err = openLog(t, workspace)
	if !errors.Is(err, ErrAuditRollbackDetected) {
		t.Fatalf("restored snapshot was accepted; err = %v, want ErrAuditRollbackDetected", err)
	}
}

func TestCheckpointRejectsDeletedLog(t *testing.T) {
	workspace, _ := checkpointEnv(t)
	l, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l, 2)
	if err := os.RemoveAll(filepath.Join(workspace, ".nabd")); err != nil {
		t.Fatal(err)
	}
	if _, err := openLog(t, workspace); !errors.Is(err, ErrAuditRollbackDetected) {
		t.Fatalf("deleted log accepted; err = %v", err)
	}
}

func TestCheckpointRejectsDifferentHashAtSameSequence(t *testing.T) {
	workspace, cpFile := checkpointEnv(t)
	l, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l, 3)
	// Forge a checkpoint for another history: same sequence, different hash.
	cp, err := l.readCheckpoint(cpFile)
	if err != nil {
		t.Fatal(err)
	}
	cp.Hash = strings.Repeat("ab", 32)
	if err := l.writeCheckpointFile(cpFile, cp); err != nil {
		t.Fatal(err)
	}
	if _, err := openLog(t, workspace); !errors.Is(err, ErrAuditRollbackDetected) {
		t.Fatalf("diverging hash accepted; err = %v", err)
	}
}

func TestCheckpointAllowsNormalRestartAndGrowth(t *testing.T) {
	workspace, cpFile := checkpointEnv(t)
	l, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l, 3)
	l2, err := openLog(t, workspace)
	if err != nil {
		t.Fatalf("honest restart rejected: %v", err)
	}
	writeEvents(t, l2, 2)
	cp, err := l2.readCheckpoint(cpFile)
	if err != nil || cp.Seq != 5 {
		t.Fatalf("checkpoint = %+v, %v; want seq 5", cp, err)
	}
	if _, err := openLog(t, workspace); err != nil {
		t.Fatalf("restart after growth rejected: %v", err)
	}
}

func TestCheckpointFileIsAtomicAndLeavesNoTemps(t *testing.T) {
	workspace, cpFile := checkpointEnv(t)
	l, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l, 5)
	entries, err := os.ReadDir(filepath.Dir(cpFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(cpFile) {
		t.Fatalf("unexpected files beside the checkpoint: %v", entries)
	}
}

func TestCheckpointMustLiveOutsideNabdAndBeAbsolute(t *testing.T) {
	workspace := t.TempDir()
	for name, path := range map[string]string{
		"inside .nabd": filepath.Join(workspace, ".nabd", "cp"),
		"relative":     "cp.json",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(CheckpointEnv, path)
			if _, err := openLog(t, workspace); err == nil {
				t.Fatalf("checkpoint path %q was accepted", path)
			}
		})
	}
}

func TestCheckpointCorruptionFailsClosed(t *testing.T) {
	workspace, cpFile := checkpointEnv(t)
	l, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l, 2)
	if err := os.WriteFile(cpFile, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openLog(t, workspace); err == nil {
		t.Fatal("corrupt checkpoint was ignored")
	}
}

func TestCheckpointDisabledByDefault(t *testing.T) {
	workspace := t.TempDir()
	t.Setenv(CheckpointEnv, "")
	l, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l, 2)
}

// A checkpoint older than the local log is fine when the checkpointed event is
// still in the local history, and a rollback signal when it is not.
func TestCheckpointBehindLocalLogComparesHistory(t *testing.T) {
	workspace, cpFile := checkpointEnv(t)
	l, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l, 3)

	// Two more events are written by a process that had no checkpoint enabled.
	t.Setenv(CheckpointEnv, "")
	l2, err := openLog(t, workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeEvents(t, l2, 2)

	t.Setenv(CheckpointEnv, cpFile)
	l3, err := openLog(t, workspace)
	if err != nil {
		t.Fatalf("checkpoint at seq 3 is part of the local history, got %v", err)
	}
	cp, err := l3.readCheckpoint(cpFile)
	if err != nil || cp.Seq != 3 {
		t.Fatalf("checkpoint = %+v, %v", cp, err)
	}

	cp.Hash = strings.Repeat("cd", 32)
	if err := l3.writeCheckpointFile(cpFile, cp); err != nil {
		t.Fatal(err)
	}
	if _, err := openLog(t, workspace); !errors.Is(err, ErrAuditRollbackDetected) {
		t.Fatalf("checkpoint hash absent from local history accepted; err = %v", err)
	}
}

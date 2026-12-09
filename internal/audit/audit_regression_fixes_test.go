package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerifyAppendPointRejectsMissingTrailingNewlineSameSize(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	log, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	log.now = func() time.Time { return now }

	if err := log.Write(Event{Event: "requested", Tool: "edit_file", ArgsSHA256: "a"}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, ".nabd", "audit.log")
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("expected newline-terminated audit record, got %q", raw)
	}
	// Replace trailing newline with a space, preserving exact byte size.
	raw[len(raw)-1] = ' '
	if err := os.WriteFile(logPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	err = log.Write(Event{Event: "applied", Tool: "edit_file", ArgsSHA256: "b"})
	if err == nil {
		t.Fatal("expected Write to fail closed when trailing newline was replaced with space")
	}
}

func TestVerifyRejectsOversizedLine(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	log, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	nabdDir := filepath.Join(dir, ".nabd")
	if err := os.MkdirAll(nabdDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oversized := strings.Repeat("a", maxAuditLineBytes+128) + "\n"
	if err := os.WriteFile(filepath.Join(nabdDir, "audit.log"), []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}

	err = log.Verify()
	if err == nil || !strings.Contains(err.Error(), "exceeds 1048576-byte limit") {
		t.Fatalf("Verify error = %v, want line length rejection", err)
	}
}

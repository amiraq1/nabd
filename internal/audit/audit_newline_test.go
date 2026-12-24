package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAndVerifyRejectUnterminatedValidFinalRecord(t *testing.T) {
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
	if err := log.Write(Event{Event: "requested", Tool: "edit_file", ArgsSHA256: "a"}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, ".nabd", "audit.log")
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("expected a newline-terminated record, got %q", raw)
	}
	if err := os.WriteFile(logPath, raw[:len(raw)-1], 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(root); err == nil || !strings.Contains(err.Error(), "incomplete trailing record") {
		t.Fatalf("Open error = %v, want unterminated-record rejection", err)
	}
	if err := log.Verify(); err == nil || !strings.Contains(err.Error(), "incomplete trailing record") {
		t.Fatalf("Verify error = %v, want unterminated-record rejection", err)
	}
	if err := log.Write(Event{Event: "applied", Tool: "edit_file", ArgsSHA256: "b"}); err == nil {
		t.Fatal("Write accepted an unterminated active record")
	}
}

func TestAppendAfterRestoringAuditDelimiterPreservesChain(t *testing.T) {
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
	if err := log.Write(Event{Event: "requested", Tool: "edit_file", ArgsSHA256: "a"}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, ".nabd", "audit.log")
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("expected a newline-terminated record, got %q", raw)
	}
	if err := os.WriteFile(logPath, raw[:len(raw)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := log.Write(Event{Event: "applied", Tool: "edit_file", ArgsSHA256: "b"}); err == nil {
		t.Fatal("fast append accepted a shortened, unterminated tail")
	}
	if _, err := Open(root); err == nil {
		t.Fatal("Open accepted the unterminated tail before delimiter restoration")
	}

	if err := os.WriteFile(logPath, append(raw[:len(raw)-1], '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := log.Write(Event{Event: "applied", Tool: "edit_file", ArgsSHA256: "b"}); err != nil {
		t.Fatalf("Write after restoring the delimiter: %v", err)
	}
	if err := log.Verify(); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := reopened.Verify(); err != nil {
		t.Fatalf("reopened Verify: %v", err)
	}
	if reopened.sequence != 2 {
		t.Fatalf("reopened sequence = %d, want 2", reopened.sequence)
	}

	joined, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(joined), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d JSONL records, want 2: %q", len(lines), joined)
	}
	previous := strings.Repeat("0", 64)
	for i, line := range lines {
		var event Event
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("record %d is not independent JSON: %v", i+1, err)
		}
		if event.Sequence != uint64(i+1) || event.PrevHash != previous || event.Hash == "" {
			t.Fatalf("record %d chain fields = seq %d prev %q hash %q", i+1, event.Sequence, event.PrevHash, event.Hash)
		}
		previous = event.Hash
	}
}

func TestOpenRejectsMalformedOrTruncatedAuditTail(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "malformed complete record", raw: "{broken}\n"},
		{name: "truncated final JSON", raw: `{"event":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, ".nabd"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".nabd", "audit.log"), []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if _, err := Open(root); err == nil {
				t.Fatal("Open accepted malformed or truncated trailing JSON")
			}
		})
	}
}

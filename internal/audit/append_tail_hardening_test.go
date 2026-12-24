package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newHardeningTestLog(t *testing.T, anchor string) (*Log, *os.Root, string) {
	t.Helper()
	t.Setenv(AnchorEnv, anchor)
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
	return log, root, dir
}

func TestAppendRejectsRewrittenAnchorTail(t *testing.T) {
	for _, tc := range []struct {
		name   string
		anchor string
	}{
		{name: "unanchored", anchor: ""},
		{name: "authenticated", anchor: "append-tail-anchor-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, _, dir := newHardeningTestLog(t, tc.anchor)
			if err := log.Write(Event{Event: "requested", Tool: "edit_file", ArgsSHA256: "a"}); err != nil {
				t.Fatal(err)
			}
			logPath := filepath.Join(dir, fileName)
			raw, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) == 0 || raw[len(raw)-1] != '\n' {
				t.Fatalf("expected a newline-terminated record, got %q", raw)
			}
			if len(log.anchor.tail) != len(raw) || log.anchor.offset != int64(len(raw)) {
				t.Fatalf("unexpected anchor after first write: offset=%d tail=%d raw=%d", log.anchor.offset, len(log.anchor.tail), len(raw))
			}
			var first Event
			if err := json.Unmarshal(raw[:len(raw)-1], &first); err != nil {
				t.Fatal(err)
			}

			// Rewrite the final newline without changing the file length.
			corrupted := append([]byte(nil), raw...)
			corrupted[len(corrupted)-1] = ' '

			// Append a structurally valid record with the correct next seq and
			// prev_hash at the previous anchor offset.
			second := Event{
				Version:    eventVersion1,
				Mode:       log.mode,
				Time:       time.Now().UTC(),
				Event:      "applied",
				Tool:       "edit_file",
				ArgsSHA256: "b",
				Sequence:   2,
				PrevHash:   first.Hash,
			}
			hash, err := log.computeEventHash(second)
			if err != nil {
				t.Fatal(err)
			}
			second.Hash = hash
			secondRaw, err := json.Marshal(second)
			if err != nil {
				t.Fatal(err)
			}
			secondRaw = append(secondRaw, '\n')
			combined := append(corrupted, secondRaw...)
			if err := os.WriteFile(logPath, combined, 0o600); err != nil {
				t.Fatal(err)
			}

			err = log.Write(Event{Event: "approved", Tool: "edit_file", ArgsSHA256: "c"})
			if err == nil {
				t.Fatal("fast append accepted a rewritten anchor tail")
			}
			if !strings.Contains(err.Error(), "anchor tail mismatch") {
				t.Fatalf("Write error = %v, want anchor tail mismatch rejection", err)
			}
			after, readErr := os.ReadFile(logPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(after) != len(combined) {
				t.Fatalf("rejected Write changed the log size from %d to %d", len(combined), len(after))
			}
		})
	}
}

func TestAppendSucceedsWithUntouchedTail(t *testing.T) {
	for _, tc := range []struct {
		name   string
		anchor string
	}{
		{name: "unanchored", anchor: ""},
		{name: "authenticated", anchor: "append-tail-anchor-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, _, _ := newHardeningTestLog(t, tc.anchor)
			if err := log.Write(Event{Event: "requested", Tool: "edit_file", ArgsSHA256: "a"}); err != nil {
				t.Fatal(err)
			}
			if err := log.Write(Event{Event: "applied", Tool: "edit_file", ArgsSHA256: "b"}); err != nil {
				t.Fatalf("untouched append failed: %v", err)
			}
			if err := log.Verify(); err != nil {
				t.Fatalf("Verify: %v", err)
			}
		})
	}
}

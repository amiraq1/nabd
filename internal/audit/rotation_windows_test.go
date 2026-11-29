//go:build windows

package audit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

const (
	sealTestMaxBytes  = 2000
	sealTestBigDetail = 4000
)

func writeSealTestEvent(t *testing.T, log *Log, event, detail string) {
	t.Helper()
	if err := log.Write(Event{Event: event, Tool: "edit_file", Detail: detail}); err != nil {
		t.Fatalf("write %q: %v", detail, err)
	}
}

// TestSealHandleFlushableOnWindows covers the rotation seal on Windows: the
// verified audit.log handle must be writable, because os.File.Sync maps to
// FlushFileBuffers, which requires GENERIC_WRITE. Before the seal opener
// existed, every rotation failed with "sync ...audit.log: Access is denied".
func TestSealHandleFlushableOnWindows(t *testing.T) {
	for _, mode := range []string{modeSHA256, modeHMACSHA256} {
		t.Run(mode, func(t *testing.T) {
			if mode == modeHMACSHA256 {
				t.Setenv(AnchorEnv, "seal-flushable-anchor")
			} else {
				t.Setenv(AnchorEnv, "")
			}

			dirRoot := t.TempDir()
			root, err := os.OpenRoot(dirRoot)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()

			log, err := openWithLimits(root, sealTestMaxBytes, 5)
			if err != nil {
				t.Fatal(err)
			}
			writeSealTestEvent(t, log, "requested", "one")
			writeSealTestEvent(t, log, "applied", "two")

			// The third event crosses the threshold, so audit.log is sealed into
			// an archive before the append.
			writeSealTestEvent(t, log, "requested", strings.Repeat("z", sealTestBigDetail))

			st, err := log.readStateFile()
			if err != nil {
				t.Fatalf("readStateFile after rotation: %v", err)
			}
			if len(st.Archives) != 1 || st.Archives[0].Generation != 1 ||
				st.Archives[0].FirstSequence != 1 || st.Archives[0].LastSequence != 2 {
				t.Fatalf("unexpected archives after sealed rotation: %+v", st.Archives)
			}
			archivePath := filepath.Join(dirRoot, dir, st.Archives[0].Name)
			info, statErr := os.Stat(archivePath)
			if statErr != nil {
				t.Fatalf("archive %s missing after rotation: %v", st.Archives[0].Name, statErr)
			}
			if info.Size() != st.Archives[0].Size {
				t.Fatalf("archive size %d, want %d", info.Size(), st.Archives[0].Size)
			}

			activeEvents := readAllEvents(t, filepath.Join(dirRoot, fileName))
			if len(activeEvents) != 1 || activeEvents[0].Sequence != 3 {
				t.Fatalf("unexpected active log after rotation: %+v", activeEvents)
			}
			if err := log.Verify(); err != nil {
				t.Fatalf("Verify after sealed rotation: %v", err)
			}

			fresh, err := Open(root)
			if err != nil {
				t.Fatalf("reopen after sealed rotation: %v", err)
			}
			if err := fresh.Verify(); err != nil {
				t.Fatalf("Verify after reopen: %v", err)
			}
		})
	}
}

// TestSealFailsClosedOnReadOnlyAttribute proves the seal path fails closed when
// audit.log cannot be opened for the flush: a read-only log rejects the writable
// seal handle, no rotation intent or archive reaches disk, and the next write
// after the attribute is cleared rotates exactly once without duplicating or
// skipping a sequence number.
func TestSealFailsClosedOnReadOnlyAttribute(t *testing.T) {
	t.Setenv(AnchorEnv, "seal-readonly-anchor")

	dirRoot := t.TempDir()
	root, err := os.OpenRoot(dirRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	log, err := openWithLimits(root, sealTestMaxBytes, 5)
	if err != nil {
		t.Fatal(err)
	}
	writeSealTestEvent(t, log, "requested", "one")
	writeSealTestEvent(t, log, "applied", "two")

	logPath := filepath.Join(dirRoot, fileName)
	if err := os.Chmod(logPath, 0o400); err != nil {
		t.Fatal(err)
	}
	attrs, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(logPath))
	if err != nil {
		t.Fatal(err)
	}
	if attrs&windows.FILE_ATTRIBUTE_READONLY == 0 {
		t.Fatalf("FILE_ATTRIBUTE_READONLY not set by chmod (attrs=%#x)", attrs)
	}

	err = log.Write(Event{Event: "requested", Tool: "edit_file", Detail: strings.Repeat("z", sealTestBigDetail)})
	if err == nil {
		t.Fatal("rotation succeeded while audit.log was read-only")
	}
	if !strings.Contains(err.Error(), "for seal") {
		t.Fatalf("unexpected failure while sealing read-only log: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dirRoot, stateFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rotation state written despite failed seal: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dirRoot, dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if isArchiveBaseName(entry.Name()) || isTempStateBaseName(entry.Name()) {
			t.Fatalf("unexpected audit artifact after failed seal: %s", entry.Name())
		}
	}
	if got := len(readAllEvents(t, logPath)); got != 2 {
		t.Fatalf("active log has %d events after failed seal, want 2", got)
	}
	if err := log.Verify(); err != nil {
		t.Fatalf("Verify after failed seal: %v", err)
	}

	if err := os.Chmod(logPath, 0o600); err != nil {
		t.Fatal(err)
	}
	writeSealTestEvent(t, log, "requested", strings.Repeat("y", sealTestBigDetail))

	st, err := log.readStateFile()
	if err != nil {
		t.Fatalf("readStateFile after seal retry: %v", err)
	}
	if len(st.Archives) != 1 || st.Archives[0].FirstSequence != 1 || st.Archives[0].LastSequence != 2 {
		t.Fatalf("seal retry did not archive the original events exactly once: %+v", st.Archives)
	}
	activeEvents := readAllEvents(t, logPath)
	if len(activeEvents) != 1 || activeEvents[0].Sequence != 3 {
		t.Fatalf("unexpected active log after seal retry: %+v", activeEvents)
	}
	if err := log.Verify(); err != nil {
		t.Fatalf("Verify after seal retry: %v", err)
	}
}

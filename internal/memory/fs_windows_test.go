//go:build windows

package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amiraq1/nabd/internal/safefs"
	"github.com/amiraq1/nabd/internal/safefs/safefstest"
)

// memorySwapFixture builds ws/.nabd/memory with an entries file and an
// "outside" directory holding a different entries file, and opens the memory
// directory (which is where the swap fires: right after memory is verified).
func memorySwapFixture(t *testing.T) (h *memoryDirHandle, ws, outside string, swapped func() bool) {
	t.Helper()
	ws, outside = t.TempDir(), t.TempDir()
	memDir := filepath.Join(ws, dirParent, dirName)
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, entriesFileName), []byte("INSIDE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, entriesFileName), []byte("OUTSIDE-SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	// Control: an unswapped directory reads normally.
	ch, err := openMemoryDir(root, false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := readEntriesFile(ch, 1<<16)
	_ = ch.nabdDir.Close()
	_ = ch.memDir.Close()
	if err != nil || string(data) != "INSIDE\n" {
		t.Fatalf("control read = %q, %v", data, err)
	}

	swapped = safefstest.SwapOnVerify(t, memDir, outside)
	h, err = openMemoryDir(root, false)
	if err != nil {
		t.Fatalf("openMemoryDir: %v", err)
	}
	t.Cleanup(func() { _ = h.nabdDir.Close(); _ = h.memDir.Close() })
	if !swapped() {
		t.Fatal("the swap never happened; the test does not exercise the race")
	}
	return h, ws, outside, swapped
}

// NB-FS-01: reading entries.jsonl after the memory directory was swapped for a
// junction must fail instead of returning the outside file.
func TestReadEntriesFileRejectsSwappedMemoryDir(t *testing.T) {
	h, _, _, _ := memorySwapFixture(t)
	data, err := readEntriesFile(h, 1<<16)
	if !errors.Is(err, safefs.ErrPathChanged) || len(data) != 0 {
		t.Fatalf("readEntriesFile = (%q, %v), want ErrPathChanged and no data", data, err)
	}
}

// NB-FS-01: a write must not land in the directory the junction points to.
func TestWriteEntriesAtomicRejectsSwappedMemoryDir(t *testing.T) {
	h, _, outside, _ := memorySwapFixture(t)
	err := writeEntriesAtomic(h, []byte("PAYLOAD\n"), nil, nil, nil)
	if !errors.Is(err, safefs.ErrPathChanged) {
		t.Fatalf("writeEntriesAtomic = %v, want ErrPathChanged", err)
	}
	got, rerr := os.ReadFile(filepath.Join(outside, entriesFileName))
	if rerr != nil || string(got) != "OUTSIDE-SECRET\n" {
		t.Fatalf("outside entries file was modified: %q, %v", got, rerr)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 1 {
		t.Fatalf("a temp file was left outside the workspace: %v", entries)
	}
}

func TestAcquireMemoryLockRejectsSwappedMemoryDir(t *testing.T) {
	h, _, _, _ := memorySwapFixture(t)
	l, err := acquireMemoryLock(context.Background(), h, 200*time.Millisecond)
	if l != nil {
		_ = l.file.Close()
	}
	if !errors.Is(err, safefs.ErrPathChanged) {
		t.Fatalf("acquireMemoryLock = %v, want ErrPathChanged", err)
	}
}

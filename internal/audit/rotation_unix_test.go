//go:build unix

package audit

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRotationRejectsSymlinksAndFIFOsOnUnix(t *testing.T) {
	t.Run("symlinked_state_file_rejected", func(t *testing.T) {
		dirRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dirRoot, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dirRoot, stateFileName)); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		root, err := os.OpenRoot(dirRoot)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted symlinked audit.state.json")
		}
	})

	t.Run("symlinked_archive_rejected", func(t *testing.T) {
		t.Setenv(AnchorEnv, "unix-symlink-anchor")
		dirRoot := t.TempDir()
		root, err := os.OpenRoot(dirRoot)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()

		log, err := openWithLimits(root, 400, 5)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 6; i++ {
			if err := log.Write(Event{Event: "requested", Tool: "edit_file", Detail: fmt.Sprintf("sym-%d", i)}); err != nil {
				t.Fatal(err)
			}
		}
		st, err := log.readStateFile()
		if err != nil || len(st.Archives) == 0 {
			t.Fatalf("expected rotated archive: st=%+v err=%v", st, err)
		}
		archPath := filepath.Join(dirRoot, dir, st.Archives[0].Name)
		outside := filepath.Join(t.TempDir(), "archive.log")
		raw, err := os.ReadFile(archPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outside, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(archPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, archPath); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		if err := log.Verify(); err == nil {
			t.Fatal("Verify accepted symlinked archive")
		}
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted symlinked archive")
		}
	})

	t.Run("fifo_in_place_of_active_log_rejected_without_blocking", func(t *testing.T) {
		dirRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dirRoot, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mkfifo(filepath.Join(dirRoot, fileName), 0o600); err != nil {
			t.Skipf("mkfifo unsupported: %v", err)
		}
		root, err := os.OpenRoot(dirRoot)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted FIFO at audit.log")
		}
	})

	t.Run("fifo_in_place_of_state_rejected_without_blocking", func(t *testing.T) {
		dirRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dirRoot, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mkfifo(filepath.Join(dirRoot, stateFileName), 0o600); err != nil {
			t.Skipf("mkfifo unsupported: %v", err)
		}
		root, err := os.OpenRoot(dirRoot)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted FIFO at audit.state.json")
		}
	})
}

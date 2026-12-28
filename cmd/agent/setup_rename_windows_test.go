//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// A read-only target causes os.Rename (MoveFileEx) to fail with access denied.
// writeSecureFile must NOT strip that protection by deleting the old file: on
// failure the original file and its content must remain and temp files must go.
func TestWriteSecureFilePreservesReadOnlyTargetOnFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.json")
	const original = `{"provider":"openai","model":"original"}`
	if err := writeSecureFile(dir, "config.json", []byte(original), 0o600); err != nil {
		t.Fatalf("initial writeSecureFile: %v", err)
	}
	if err := os.Chmod(target, 0o444); err != nil {
		t.Fatalf("chmod read-only: %v", err)
	}
	defer func() { _ = os.Chmod(target, 0o600) }()

	err := writeSecureFile(dir, "config.json", []byte(`{"provider":"openai","model":"replaced"}`), 0o600)
	if err == nil {
		t.Fatal("expected writeSecureFile to fail on read-only target, got nil")
	}
	if !strings.Contains(err.Error(), "config.json") {
		t.Fatalf("error message should name target file: %v", err)
	}

	got, rerr := os.ReadFile(target)
	if rerr != nil {
		t.Fatalf("reading target after failed write: %v", rerr)
	}
	if string(got) != original {
		t.Fatalf("original target content changed on failed write: got %q, want %q", string(got), original)
	}
	info, serr := os.Stat(target)
	if serr != nil {
		t.Fatalf("stat target: %v", serr)
	}
	if info.Mode().Perm()&0o200 != 0 {
		t.Fatalf("read-only attribute was stripped from target (mode=%v)", info.Mode().Perm())
	}
	assertNoTempFilesLeft(t, dir)
}

// Holding the target open with a share mode that omits FILE_SHARE_DELETE makes
// MoveFileEx fail with a sharing violation. The old content must survive, a
// clear error must be returned, and the staged temp file must be removed.
func TestWriteSecureFilePersistentSharingLockPreservesOldFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "api_key")
	const original = "sk-original-persistent-key\n"
	if err := writeSecureFile(dir, "api_key", []byte(original), 0o600); err != nil {
		t.Fatalf("initial writeSecureFile: %v", err)
	}

	h := openWithoutDeleteShare(t, target)
	defer windows.CloseHandle(h)

	err := writeSecureFile(dir, "api_key", []byte("sk-new-should-not-replace\n"), 0o600)
	if err == nil {
		t.Fatal("expected error while target is locked against delete sharing")
	}
	if !strings.Contains(err.Error(), "api_key") {
		t.Fatalf("error message should identify target: %v", err)
	}
	got, rerr := os.ReadFile(target)
	if rerr != nil {
		t.Fatalf("reading locked target: %v", rerr)
	}
	if string(got) != original {
		t.Fatalf("locked target content changed: got %q, want %q", string(got), original)
	}
	assertNoTempFilesLeft(t, dir)
}

// A brief sharing lock that is released quickly must be absorbed by bounded
// os.Rename retries instead of failing or deleting the destination first.
func TestWriteSecureFileRetriesBriefSharingLock(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "api_key")
	if err := writeSecureFile(dir, "api_key", []byte("sk-before-brief-lock\n"), 0o600); err != nil {
		t.Fatalf("initial writeSecureFile: %v", err)
	}

	h := openWithoutDeleteShare(t, target)
	released := make(chan struct{})
	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = windows.CloseHandle(h)
		close(released)
	}()
	defer func() {
		<-released
	}()

	err := writeSecureFile(dir, "api_key", []byte("sk-after-brief-lock\n"), 0o600)
	if err != nil {
		t.Fatalf("writeSecureFile failed to ride out brief sharing lock: %v", err)
	}
	got, rerr := os.ReadFile(target)
	if rerr != nil {
		t.Fatalf("reading target after retry: %v", rerr)
	}
	if string(got) != "sk-after-brief-lock\n" {
		t.Fatalf("unexpected content after retry: %q", string(got))
	}
	assertNoTempFilesLeft(t, dir)
}

func openWithoutDeleteShare(t *testing.T, path string) windows.Handle {
	t.Helper()
	utf16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(
		utf16,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ, // deliberately no FILE_SHARE_DELETE or FILE_SHARE_WRITE
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("CreateFile blocking handle: %v", err)
	}
	return h
}

func assertNoTempFilesLeft(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("stale temp file left behind: %s", e.Name())
		}
	}
}

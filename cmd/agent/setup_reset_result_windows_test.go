//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// prepareFailingStaleTemp creates an old, canonical-name temp file and holds an
// open handle without write/delete sharing so cleanupStaleSecureTempFiles
// fails at OpenFileNoFollow and leaves the file behind.
func prepareFailingStaleTemp(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("temp-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustChtimesOld(t, path)
	utf16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(
		utf16,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ, // no FILE_SHARE_WRITE or FILE_SHARE_DELETE
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("CreateFile on stale temp: %v", err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(h) })
	return path
}

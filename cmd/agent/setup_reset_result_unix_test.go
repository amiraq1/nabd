//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// prepareFailingStaleTemp creates an old, canonical-name temp file with loose
// 0644 permissions so cleanupStaleSecureTempFiles fails its StrictPrivateMode
// OpenFileNoFollow check and leaves the file behind.
func prepareFailingStaleTemp(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("temp-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	mustChtimesOld(t, path)
	return path
}

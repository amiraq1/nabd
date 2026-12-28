//go:build !windows

package main

import (
	"os"
	"testing"
)

// restrictFileDelete removes write permission from dir so os.Remove fails with
// a real permission error. The directory mode is restored on cleanup.
func restrictFileDelete(t *testing.T, dir, _ string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission errors do not apply when running as root")
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Skipf("cannot restrict the config directory: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

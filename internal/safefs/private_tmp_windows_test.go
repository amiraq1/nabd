//go:build windows

package safefs

import (
	"os"
	"path/filepath"
)

// The default temp directory can carry inherited ACEs for other local accounts,
// which the private-file policy rejects. Point TMP/TEMP at a directory whose
// ACL is protected and limited to the current user and SYSTEM so the files
// these tests create are private.
func init() {
	root := filepath.Join(os.TempDir(), "nabd-private-tests")
	if err := os.MkdirAll(root, 0o700); err != nil {
		panic(err)
	}
	if err := HardenPrivateDir(root); err != nil {
		panic(err)
	}
	_ = os.Setenv("TMP", root)
	_ = os.Setenv("TEMP", root)
}

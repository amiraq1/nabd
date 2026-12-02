//go:build windows

package tools

import (
	"os"
	"path/filepath"

	"github.com/amiraq1/nabd/internal/safefs"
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
	if err := safefs.HardenPrivateDir(root); err != nil {
		panic(err)
	}
	_ = os.Setenv("TMP", root)
	_ = os.Setenv("TEMP", root)
}

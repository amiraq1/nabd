//go:build !unix && !windows

package main

import (
	"errors"
	"os"
)

func tryLockSecureTempFile(*os.File) (func() error, bool, error) {
	return nil, false, errors.New("cross-process temporary-file locking is unsupported on this platform")
}

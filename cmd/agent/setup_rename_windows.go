//go:build windows

package main

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

const (
	renameSecureTempMaxAttempts = 8
	renameSecureTempRetryDelay  = 50 * time.Millisecond
)

// renameSecureTempFile replaces targetPath atomically without ever deleting
// the destination first. Transient sharing, lock, or access-denied errors
// (e.g. an antivirus scan or a reader briefly holding the file without
// FILE_SHARE_DELETE) are retried a bounded number of times; if the last
// attempt fails, the error is returned and the old target is untouched.
func renameSecureTempFile(tmpPath, targetPath string) error {
	var err error
	for attempt := 0; attempt < renameSecureTempMaxAttempts; attempt++ {
		err = os.Rename(tmpPath, targetPath)
		if err == nil {
			return nil
		}
		if !isTransientRenameError(err) {
			return err
		}
		if attempt+1 < renameSecureTempMaxAttempts {
			time.Sleep(renameSecureTempRetryDelay)
		}
	}
	return err
}

func isTransientRenameError(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

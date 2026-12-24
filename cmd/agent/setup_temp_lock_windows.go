//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

func tryLockSecureTempFile(f *os.File) (func() error, bool, error) {
	var overlapped windows.Overlapped
	err := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &overlapped,
	)
	if err == windows.ERROR_LOCK_VIOLATION {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return func() error {
		var unlockOverlapped windows.Overlapped
		return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &unlockOverlapped)
	}, true, nil
}

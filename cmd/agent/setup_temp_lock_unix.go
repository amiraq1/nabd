//go:build unix

package main

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func tryLockSecureTempFile(f *os.File) (func() error, bool, error) {
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() error { return unix.Flock(int(f.Fd()), unix.LOCK_UN) }, true, nil
}

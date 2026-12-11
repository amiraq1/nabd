//go:build windows

package safefs

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// Win32 has no openat(dirfd), so callers that hold a verified directory handle
// still open its children by path. Between the directory check and the child
// open an attacker can rename the directory and put a junction in its place;
// the child open then resolves through the junction (NB-FS-01).
//
// The helpers below close that window the same way OpenFileNoFollow does: the
// child is opened, then the kernel's current path of the child handle is
// compared with the kernel's current path of the held parent handle. A child
// reached through a swapped ancestor sits under a different parent and is
// rejected with ErrPathChanged before any data is read or written.
//
// A caller that renames or deletes by path after this check still has a
// window; only an open handle is protected.

// afterDirVerifiedHook is a test seam that runs after a directory was opened
// and verified, while its handle is still held, so a test can deterministically
// swap the path before the caller opens the next component. Production leaves
// it nil.
var afterDirVerifiedHook func(verifiedPath string)

// SetAfterDirVerifiedHookForTest installs the seam and returns a restore
// function. It exists for regression tests in other packages; production code
// must not call it.
func SetAfterDirVerifiedHookForTest(fn func(verifiedPath string)) (restore func()) {
	prev := afterDirVerifiedHook
	afterDirVerifiedHook = fn
	return func() { afterDirVerifiedHook = prev }
}

// CheckChildOfWindows reports ErrPathChanged unless child is a direct entry of
// the directory that parent currently refers to.
func CheckChildOfWindows(parent, child *os.File) error {
	pp, err := finalPathOfHandle(windows.Handle(parent.Fd()))
	if err != nil {
		return fmt.Errorf("%w: resolve parent path: %v", ErrPathChanged, err)
	}
	cp, err := finalPathOfHandle(windows.Handle(child.Fd()))
	if err != nil {
		return fmt.Errorf("%w: resolve child path: %v", ErrPathChanged, err)
	}
	if !pathHasParent(cp, pp) {
		return fmt.Errorf("%w: %s is not under %s", ErrPathChanged, cp, pp)
	}
	return nil
}

// SameDirectoryWindows reports ErrPathChanged unless a and b currently resolve
// to the same path. It is used when a directory is reopened for listing.
func SameDirectoryWindows(a, b *os.File) error {
	ap, err := finalPathOfHandle(windows.Handle(a.Fd()))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPathChanged, err)
	}
	bp, err := finalPathOfHandle(windows.Handle(b.Fd()))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPathChanged, err)
	}
	if !strings.EqualFold(ap, bp) {
		return fmt.Errorf("%w: %s differs from %s", ErrPathChanged, ap, bp)
	}
	return nil
}

// VerifyChildDirWindows is VerifyDirNoReparseWindows plus the parent check.
func VerifyChildDirWindows(parent *os.File, fullPath string) (*os.File, error) {
	d, err := VerifyDirNoReparseWindows(fullPath)
	if err != nil {
		return nil, err
	}
	if err := CheckChildOfWindows(parent, d); err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

// OpenRegularChildWindows is OpenRegularNoReparseWindows plus the parent check.
func OpenRegularChildWindows(parent *os.File, fullPath string) (*os.File, os.FileInfo, error) {
	f, info, err := OpenRegularNoReparseWindows(fullPath)
	if err != nil {
		return nil, nil, err
	}
	if err := CheckChildOfWindows(parent, f); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

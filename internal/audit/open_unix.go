//go:build unix

package audit

import (
	"errors"
	"fmt"
	"os"

	"github.com/amiraq1/nabd/internal/safefs"
	"golang.org/x/sys/unix"
)

func openAuditDirReadOnly(root *os.Root) (*os.File, error) {
	return openAuditLockDir(root, false)
}

func openRegularInAuditDir(root *os.Root, baseName string) (*os.File, os.FileInfo, error) {
	d, err := openAuditLockDir(root, false)
	if err != nil {
		return nil, nil, err
	}
	defer d.Close()

	f, info, err := safefs.OpenRegularAtNoFollow(int(d.Fd()), baseName)
	if err != nil {
		if errors.Is(err, safefs.ErrSymlink) {
			return nil, nil, fmt.Errorf("audit: refusing symlinked %s: %w", baseName, err)
		}
		if errors.Is(err, safefs.ErrNotRegularFile) {
			return nil, nil, fmt.Errorf("audit: %s is not a regular file: %w", baseName, err)
		}
		return nil, nil, err
	}
	return f, info, nil
}

// openRegularForSealInAuditDir opens audit.log for the rotation seal. POSIX
// fsync succeeds on a read-only descriptor, so the verified handle is reused
// unchanged and the read-only open stays the only way to reach the file here.
func openRegularForSealInAuditDir(root *os.Root, baseName string) (*os.File, os.FileInfo, error) {
	return openRegularInAuditDir(root, baseName)
}

func openActiveLogForAppend(root *os.Root, createExcl bool) (*os.File, os.FileInfo, error) {
	d, err := openAuditLockDir(root, true)
	if err != nil {
		return nil, nil, err
	}
	defer d.Close()

	flags := unix.O_RDWR | unix.O_CREAT | unix.O_APPEND | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	if createExcl {
		flags |= unix.O_EXCL
	}
	fd, err := unix.Openat(int(d.Fd()), logBaseName, flags, 0o600)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, nil, fmt.Errorf("audit: refusing symlinked %s: %w", logBaseName, err)
		}
		return nil, nil, fmt.Errorf("audit: open log: %w", err)
	}
	f := os.NewFile(uintptr(fd), fileName)
	if f == nil {
		_ = unix.Close(fd)
		return nil, nil, fmt.Errorf("audit: invalid descriptor for %s", logBaseName)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("audit: stat log: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New("audit: log is not a regular file")
	}
	return f, info, nil
}

func openTempInAuditDir(root *os.Root, tmpBaseName string) (*os.File, error) {
	d, err := openAuditLockDir(root, true)
	if err != nil {
		return nil, err
	}
	defer d.Close()

	fd, err := unix.Openat(
		int(d.Fd()),
		tmpBaseName,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC,
		0o600,
	)
	if err != nil {
		return nil, fmt.Errorf("audit: create temp file %s: %w", tmpBaseName, err)
	}
	f := os.NewFile(uintptr(fd), dir+"/"+tmpBaseName)
	if f == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("audit: invalid descriptor for %s", tmpBaseName)
	}
	return f, nil
}

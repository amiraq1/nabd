//go:build linux

package audit

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func renameArchiveNoReplace(root *os.Root, srcBase, dstBase string) error {
	d, err := openAuditLockDir(root, false)
	if err != nil {
		return err
	}
	defer d.Close()

	err = unix.Renameat2(int(d.Fd()), srcBase, int(d.Fd()), dstBase, unix.RENAME_NOREPLACE)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.EEXIST) || errors.Is(err, os.ErrExist) {
		return fmt.Errorf("audit: archive %s already exists: %w", dstBase, os.ErrExist)
	}
	if !isUnsupportedExclusiveRename(err) {
		return fmt.Errorf("audit: rename %s to %s: %w", srcBase, dstBase, err)
	}

	if _, statErr := root.Lstat(dir + "/" + dstBase); statErr == nil {
		return fmt.Errorf("audit: archive %s already exists: %w", dstBase, os.ErrExist)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("audit: inspect archive %s: %w", dstBase, statErr)
	}
	if rErr := root.Rename(dir+"/"+srcBase, dir+"/"+dstBase); rErr != nil {
		return fmt.Errorf("audit: rename %s to %s: %w", srcBase, dstBase, rErr)
	}
	return nil
}

func isUnsupportedExclusiveRename(err error) bool {
	return errors.Is(err, unix.ENOSYS) ||
		errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.ENOTSUP) ||
		errors.Is(err, unix.EOPNOTSUPP) ||
		errors.Is(err, errors.ErrUnsupported)
}

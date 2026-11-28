//go:build !linux

package audit

import (
	"errors"
	"fmt"
	"os"
)

func renameArchiveNoReplace(root *os.Root, srcBase, dstBase string) error {
	dstRel := dir + "/" + dstBase
	if _, err := root.Lstat(dstRel); err == nil {
		return fmt.Errorf("audit: archive %s already exists: %w", dstBase, os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("audit: inspect archive %s: %w", dstBase, err)
	}
	if err := root.Rename(dir+"/"+srcBase, dstRel); err != nil {
		return fmt.Errorf("audit: rename %s to %s: %w", srcBase, dstBase, err)
	}
	return nil
}

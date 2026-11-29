//go:build !unix && !windows

package audit

import (
	"errors"
	"fmt"
	"os"
)

func openAuditDirReadOnly(root *os.Root) (*os.File, error) {
	if root == nil {
		return nil, errors.New("audit: nil root")
	}
	linfo, err := root.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() {
		return nil, errors.New("audit: .nabd is not a real directory")
	}
	return root.Open(dir)
}

func openRegularInAuditDir(root *os.Root, baseName string) (*os.File, os.FileInfo, error) {
	if root == nil {
		return nil, nil, errors.New("audit: nil root")
	}
	rel := dir + "/" + baseName
	linfo, err := root.Lstat(rel)
	if err != nil {
		return nil, nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, nil, fmt.Errorf("audit: refusing symlinked %s", baseName)
	}
	if !linfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("audit: %s is not a regular file", baseName)
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("audit: %s is not a regular file", baseName)
	}
	return f, info, nil
}

// openRegularForSealInAuditDir opens audit.log for the rotation seal. These
// platforms have no writable-handle requirement for a file sync, so the
// read-only verification handle is reused unchanged.
func openRegularForSealInAuditDir(root *os.Root, baseName string) (*os.File, os.FileInfo, error) {
	return openRegularInAuditDir(root, baseName)
}

func openActiveLogForAppend(root *os.Root, createExcl bool) (*os.File, os.FileInfo, error) {
	if root == nil {
		return nil, nil, errors.New("audit: nil root")
	}
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("audit: create directory: %w", err)
	}
	flags := os.O_RDWR | os.O_CREATE | os.O_APPEND
	if createExcl {
		flags |= os.O_EXCL
	}
	f, err := root.OpenFile(fileName, flags, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("audit: open log: %w", err)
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
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("audit: create directory: %w", err)
	}
	f, err := root.OpenFile(dir+"/"+tmpBaseName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("audit: create temp file %s: %w", tmpBaseName, err)
	}
	return f, nil
}

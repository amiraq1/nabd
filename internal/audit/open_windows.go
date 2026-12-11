//go:build windows

package audit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/amiraq1/nabd/internal/safefs"
	"golang.org/x/sys/windows"
)

func openAuditDirReadOnly(root *os.Root) (*os.File, error) {
	if root == nil {
		return nil, errors.New("audit: nil root")
	}
	dirPath := filepath.Join(root.Name(), dir)
	d, err := safefs.VerifyDirNoReparseWindows(dirPath)
	if err != nil {
		return nil, err
	}
	return d, nil
}

func openRegularInAuditDir(root *os.Root, baseName string) (*os.File, os.FileInfo, error) {
	if root == nil {
		return nil, nil, errors.New("audit: nil root")
	}
	dirPath := filepath.Join(root.Name(), dir)
	d, err := safefs.VerifyDirNoReparseWindows(dirPath)
	if err != nil {
		return nil, nil, err
	}
	// Keep the verified handle until the child is open: the child must be an
	// entry of this exact directory, not of whatever the path resolves to later.
	defer d.Close()

	f, info, err := safefs.OpenRegularChildWindows(d, filepath.Join(dirPath, baseName))
	if err != nil {
		if errors.Is(err, safefs.ErrSymlink) {
			return nil, nil, fmt.Errorf("audit: refusing reparse point %s: %w", baseName, err)
		}
		if errors.Is(err, safefs.ErrNotRegularFile) {
			return nil, nil, fmt.Errorf("audit: %s is not a regular file: %w", baseName, err)
		}
		return nil, nil, err
	}
	return f, info, nil
}

// openRegularForSealInAuditDir opens audit.log for the rotation seal. Unlike
// the read-only verification opener, this handle must carry write access:
// os.File.Sync maps to FlushFileBuffers, which fails with ERROR_ACCESS_DENIED
// on a handle opened with GENERIC_READ alone. The extra access is limited to the
// single file this rotation is about to rename into an archive, and the same
// reparse-point, directory and regular-file checks are applied to the handle.
func openRegularForSealInAuditDir(root *os.Root, baseName string) (*os.File, os.FileInfo, error) {
	if root == nil {
		return nil, nil, errors.New("audit: nil root")
	}
	dirPath := filepath.Join(root.Name(), dir)
	d, err := safefs.VerifyDirNoReparseWindows(dirPath)
	if err != nil {
		return nil, nil, err
	}
	defer d.Close()

	fullPath := filepath.Join(dirPath, baseName)
	utf16Path, err := windows.UTF16PtrFromString(fullPath)
	if err != nil {
		return nil, nil, err
	}
	h, err := windows.CreateFile(
		utf16Path,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if err == windows.ERROR_FILE_NOT_FOUND || err == windows.ERROR_PATH_NOT_FOUND {
			return nil, nil, os.ErrNotExist
		}
		return nil, nil, fmt.Errorf("audit: open %s for seal: %w", baseName, err)
	}
	f := os.NewFile(uintptr(h), fullPath)
	if f == nil {
		_ = windows.CloseHandle(h)
		return nil, nil, fmt.Errorf("audit: invalid handle for %s", baseName)
	}
	if err := safefs.CheckChildOfWindows(d, f); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	var bhfi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &bhfi); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if bhfi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = f.Close()
		return nil, nil, fmt.Errorf("audit: refusing reparse point %s", baseName)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("audit: stat %s: %w", baseName, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("audit: %s is not a regular file", baseName)
	}
	return f, info, nil
}

func openActiveLogForAppend(root *os.Root, createExcl bool) (*os.File, os.FileInfo, error) {
	if root == nil {
		return nil, nil, errors.New("audit: nil root")
	}
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("audit: create directory: %w", err)
	}
	dirPath := filepath.Join(root.Name(), dir)
	d, err := safefs.VerifyDirNoReparseWindows(dirPath)
	if err != nil {
		return nil, nil, fmt.Errorf("audit: verify directory: %w", err)
	}
	_ = d.Close()

	flags := os.O_RDWR | os.O_CREATE | os.O_APPEND
	if createExcl {
		flags |= os.O_EXCL
	}
	f, err := root.OpenFile(fileName, flags, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("audit: open log: %w", err)
	}
	var bhfi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &bhfi); err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("audit: inspect log: %w", err)
	}
	if bhfi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = f.Close()
		return nil, nil, fmt.Errorf("audit: refusing reparse point %s", logBaseName)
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
	if root == nil {
		return nil, errors.New("audit: nil root")
	}
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("audit: create directory: %w", err)
	}
	dirPath := filepath.Join(root.Name(), dir)
	d, err := safefs.VerifyDirNoReparseWindows(dirPath)
	if err != nil {
		return nil, fmt.Errorf("audit: verify directory: %w", err)
	}
	_ = d.Close()

	f, err := root.OpenFile(dir+"/"+tmpBaseName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("audit: create temp file %s: %w", tmpBaseName, err)
	}
	return f, nil
}

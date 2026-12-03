//go:build windows

package safefs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// OpenRegularNoReparseWindows opens fullPath with FILE_FLAG_OPEN_REPARSE_POINT
// and rejects reparse points and directories on the opened handle.
func OpenRegularNoReparseWindows(fullPath string) (*os.File, os.FileInfo, error) {
	utf16Path, err := windows.UTF16PtrFromString(fullPath)
	if err != nil {
		return nil, nil, err
	}
	h, err := windows.CreateFile(
		utf16Path,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, nil, mapWindowsOpenErr(err)
	}
	f := os.NewFile(uintptr(h), fullPath)
	if f == nil {
		_ = windows.CloseHandle(h)
		return nil, nil, fmt.Errorf("invalid file handle for %s", fullPath)
	}
	var bhfi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &bhfi); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if bhfi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = f.Close()
		return nil, nil, ErrSymlink
	}
	if bhfi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = f.Close()
		return nil, nil, ErrNotRegularFile
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNotRegularFile
	}
	return f, info, nil
}

// VerifyDirNoReparseWindows opens fullPath with FILE_FLAG_OPEN_REPARSE_POINT
// and verifies it is a non-reparse directory. Note Win32 lacks openat(dirfd),
// so an intermediate directory swap window remains between check and child open.
func VerifyDirNoReparseWindows(fullPath string) (*os.File, error) {
	utf16Path, err := windows.UTF16PtrFromString(fullPath)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		utf16Path,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, mapWindowsOpenErr(err)
	}
	f := os.NewFile(uintptr(h), fullPath)
	if f == nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("invalid directory handle for %s", fullPath)
	}
	var bhfi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &bhfi); err != nil {
		_ = f.Close()
		return nil, err
	}
	if bhfi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = f.Close()
		return nil, ErrSymlink
	}
	if bhfi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = f.Close()
		return nil, ErrNotDirectory
	}
	return f, nil
}

func mapWindowsOpenErr(err error) error {
	if err == windows.ERROR_FILE_NOT_FOUND || err == windows.ERROR_PATH_NOT_FOUND {
		return os.ErrNotExist
	}
	if err == windows.ERROR_ACCESS_DENIED {
		return fmt.Errorf("%w: %v", os.ErrPermission, err)
	}
	return err
}

// absolutePathCleanKept returns p as an absolute path with "." and ".."
// components preserved. filepath.Abs cannot be used because it runs Clean,
// which removes ".." together with the component in front of it and would let
// a reparse point on that component go uninspected.
func absolutePathCleanKept(p string) (string, error) {
	if filepath.IsAbs(p) {
		return p, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return wd + `\` + p, nil
}

// OpenFileNoFollow verifies each directory component along path with
// FILE_FLAG_OPEN_REPARSE_POINT and opens the regular leaf file without
// following reparse points. POSIX permission/UID bits are not enforced on
// Windows; access control depends on NTFS ACLs.
//
// Components are classified from the path as written. filepath.Abs applies
// Clean, which removes ".." textually and drops the component before it: for
// "symdir/../real/k" the "symdir" reparse point would never be inspected and
// the protection silently disappears. POSIX opens every component with
// O_NOFOLLOW and fails with ELOOP there; walking the raw components gives the
// same answer on Windows.
func OpenFileNoFollow(path string, pol OpenPolicy) (*os.File, os.FileInfo, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsAny(path, "\x00\r\n") {
		return nil, nil, fmt.Errorf("%w: %q", ErrInvalidPath, path)
	}
	abs, err := absolutePathCleanKept(path)
	if err != nil {
		return nil, nil, err
	}
	vol := filepath.VolumeName(abs)
	rest := strings.TrimPrefix(abs, vol)
	rest = strings.TrimLeft(rest, `\/`)
	if rest == "" {
		return nil, nil, fmt.Errorf("%w: %s", ErrNotRegularFile, path)
	}
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' })
	cur := vol + `\`
	last := -1
	for i, part := range parts {
		if part != "." && part != ".." {
			last = i
		}
	}
	if last < 0 {
		return nil, nil, fmt.Errorf("%w: %s", ErrNotRegularFile, path)
	}
	var heldDirs []*os.File
	defer func() {
		for _, d := range heldDirs {
			_ = d.Close()
		}
	}()
	for i, part := range parts {
		switch part {
		case ".":
			continue
		case "..":
			// The parent was already verified as a real directory and is held
			// open; resolving ".." against it stays inside the verified chain.
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		if i == last {
			cur = next
			continue
		}
		d, dErr := VerifyDirNoReparseWindows(next)
		if dErr != nil {
			return nil, nil, dErr
		}
		heldDirs = append(heldDirs, d)
		cur = next
	}
	f, info, err := OpenRegularNoReparseWindows(cur)
	if err != nil {
		return nil, nil, err
	}
	if pol.MaxBytes > 0 && info.Size() > pol.MaxBytes {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%w (size %d > %d bytes)", ErrTooLarge, info.Size(), pol.MaxBytes)
	}
	if err := checkWindowsPolicy(f, cur, pol); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// windowsSecurityHook is a test seam for deterministically exercising owner and
// DACL error paths (e.g., foreign owner SIDs) without requiring SeRestorePrivilege.
// Production leaves it nil.
var windowsSecurityHook func(h windows.Handle, needOwner, needDACL bool) (owner *windows.SID, dacl *windows.ACL, hasDACL bool, err error)

func checkWindowsPolicy(f *os.File, path string, pol OpenPolicy) error {
	needDACL := pol.StrictPrivateMode || pol.RejectGroupWrite
	if !pol.RequireOwner && !needDACL {
		return nil
	}

	h := windows.Handle(f.Fd())
	var bhfi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &bhfi); err != nil {
		return fmt.Errorf("inspect file metadata for %s: %w", path, err)
	}
	if bhfi.NumberOfLinks > 1 {
		return fmt.Errorf("%w: multiply-linked file %s (link count %d)", ErrPermission, path, bhfi.NumberOfLinks)
	}

	owner, dacl, hasDACL, err := queryWindowsFileSecurity(h, pol.RequireOwner, needDACL)
	if err != nil {
		return fmt.Errorf("query security info for %s: %w", path, err)
	}

	if pol.RequireOwner {
		if err := verifyWindowsOwner(owner, path); err != nil {
			return err
		}
	}
	if needDACL {
		if err := verifyWindowsDACL(dacl, hasDACL, path, pol); err != nil {
			return err
		}
	}
	return nil
}

func queryWindowsFileSecurity(h windows.Handle, needOwner, needDACL bool) (owner *windows.SID, dacl *windows.ACL, hasDACL bool, err error) {
	if windowsSecurityHook != nil {
		return windowsSecurityHook(h, needOwner, needDACL)
	}
	var secInfo windows.SECURITY_INFORMATION
	if needOwner {
		secInfo |= windows.OWNER_SECURITY_INFORMATION
	}
	if needDACL {
		secInfo |= windows.DACL_SECURITY_INFORMATION
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, secInfo)
	if err != nil {
		return nil, nil, false, err
	}
	if needOwner {
		owner, _, err = sd.Owner()
		if err != nil {
			return nil, nil, false, err
		}
	}
	if needDACL {
		dacl, _, err = sd.DACL()
		if err != nil {
			return nil, nil, false, err
		}
		hasDACL = dacl != nil
	}
	return owner, dacl, hasDACL, nil
}

func verifyWindowsOwner(fileOwner *windows.SID, path string) error {
	if fileOwner == nil {
		return fmt.Errorf("%w: missing owner SID on %s", ErrOwner, path)
	}
	tok, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return fmt.Errorf("%w: open process token for %s: %v", ErrOwner, path, err)
	}
	defer tok.Close()

	tu, err := tok.GetTokenUser()
	if err != nil {
		return fmt.Errorf("%w: query process user for %s: %v", ErrOwner, path, err)
	}
	if fileOwner.Equals(tu.User.Sid) {
		return nil
	}
	// When running elevated, files created by the current process default to
	// TokenOwner (typically BUILTIN\Administrators) rather than TokenUser.
	if ownerSID, err := currentTokenOwner(tok); err == nil && ownerSID != nil && fileOwner.Equals(ownerSID) {
		return nil
	}
	return fmt.Errorf("%w: %s is owned by %s rather than current user", ErrOwner, path, fileOwner.String())
}

func currentTokenOwner(tok windows.Token) (*windows.SID, error) {
	var needed uint32
	_ = windows.GetTokenInformation(tok, windows.TokenOwner, nil, 0, &needed)
	if needed == 0 {
		return nil, fmt.Errorf("empty token owner info")
	}
	buf := make([]byte, needed)
	if err := windows.GetTokenInformation(tok, windows.TokenOwner, &buf[0], needed, &needed); err != nil {
		return nil, err
	}
	type tokenOwner struct {
		Owner *windows.SID
	}
	return (*tokenOwner)(unsafe.Pointer(&buf[0])).Owner, nil
}

func verifyWindowsDACL(dacl *windows.ACL, hasDACL bool, path string, pol OpenPolicy) error {
	if !hasDACL || dacl == nil {
		return fmt.Errorf("%w: null DACL on %s grants unrestricted access", ErrPermission, path)
	}

	broadTypes := []windows.WELL_KNOWN_SID_TYPE{
		windows.WinWorldSid,
		windows.WinBuiltinUsersSid,
		windows.WinBuiltinGuestsSid,
		windows.WinAnonymousSid,
		windows.WinAuthenticatedUserSid,
	}
	broadSIDs := make([]*windows.SID, 0, len(broadTypes))
	for _, st := range broadTypes {
		sid, err := windows.CreateWellKnownSid(st)
		if err != nil {
			return err
		}
		broadSIDs = append(broadSIDs, sid)
	}

	// Check only primitive file/generic rights; composite FILE_GENERIC_READ/WRITE
	// include READ_CONTROL|SYNCHRONIZE (0x120000), which would falsely flag a
	// read-only ACE under RejectGroupWrite.
	const readMask = windows.FILE_READ_DATA | windows.GENERIC_READ | windows.GENERIC_ALL | windows.MAXIMUM_ALLOWED
	const writeMask = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES | windows.WRITE_DAC | windows.WRITE_OWNER | windows.DELETE |
		windows.GENERIC_WRITE | windows.GENERIC_ALL | windows.MAXIMUM_ALLOWED

	var checkMask uint32
	if pol.StrictPrivateMode {
		checkMask = readMask | writeMask
	} else if pol.RejectGroupWrite {
		checkMask = writeMask
	}

	const accessAllowedObjectACEType = 5 // ACCESS_ALLOWED_OBJECT_ACE_TYPE
	deniedBySID := make(map[string]uint32)
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("%w: inspect ACE on %s: %v", ErrPermission, path, err)
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		switch ace.Header.AceType {
		case accessAllowedObjectACEType:
			return fmt.Errorf("%w: unsupported object allow ACE on %s", ErrPermission, path)
		case windows.ACCESS_DENIED_ACE_TYPE:
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			deniedBySID[sid.String()] |= uint32(ace.Mask)
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			effective := uint32(ace.Mask) &^ deniedBySID[sid.String()]
			if effective&checkMask == 0 {
				continue
			}
			for _, broad := range broadSIDs {
				if sid.Equals(broad) {
					return fmt.Errorf("%w: broad principal %s has disallowed access (mask 0x%x) on %s", ErrPermission, sid.String(), effective&checkMask, path)
				}
			}
		}
	}
	return nil
}

//go:build windows

package safefs

import (
	"errors"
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
// and verifies it is a non-reparse directory. Win32 lacks openat(dirfd), so a
// caller that opens a child by path after this call still has a swap window;
// OpenFileNoFollow closes it by comparing final paths of the held handles.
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

// finalPathOfHandle returns the DOS path the kernel currently associates with h,
// without the extended-length prefix. Unlike the path used to open the handle
// it reflects renames and reparse points that were traversed.
func finalPathOfHandle(h windows.Handle) (string, error) {
	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return trimExtendedPrefix(windows.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, n+1)
	}
}

func trimExtendedPrefix(p string) string {
	switch {
	case strings.HasPrefix(p, `\\?\UNC\`):
		return `\\` + p[len(`\\?\UNC\`):]
	case strings.HasPrefix(p, `\\?\`):
		return p[len(`\\?\`):]
	}
	return p
}

// pathHasParent reports whether child is a direct entry of parent.
func pathHasParent(child, parent string) bool {
	return strings.EqualFold(filepath.Clean(filepath.Dir(child)), filepath.Clean(parent))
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
	// chain holds the final path of each held directory, aligned with cur. Every
	// newly opened handle must sit directly under the last entry, otherwise an
	// ancestor was swapped after it was verified (NB-FS-01).
	var chain []string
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
			if len(chain) > 0 {
				chain = chain[:len(chain)-1]
			}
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
		fp, fErr := finalPathOfHandle(windows.Handle(d.Fd()))
		if fErr != nil {
			return nil, nil, fmt.Errorf("%w: resolve final path of %s: %v", ErrPathChanged, next, fErr)
		}
		// The first component sits under the volume root. Its final path can
		// differ from the written prefix (subst or mapped drives), so only
		// deeper components are compared with their held parent.
		if len(chain) > 0 && !pathHasParent(fp, chain[len(chain)-1]) {
			return nil, nil, fmt.Errorf("%w: %s resolved to %s", ErrPathChanged, next, fp)
		}
		chain = append(chain, fp)
		cur = next
		if afterDirVerifiedHook != nil {
			afterDirVerifiedHook(cur)
		}
	}
	f, info, err := OpenRegularNoReparseWindows(cur)
	if err != nil {
		return nil, nil, err
	}
	if len(chain) > 0 {
		lp, lErr := finalPathOfHandle(windows.Handle(f.Fd()))
		if lErr != nil {
			_ = f.Close()
			return nil, nil, fmt.Errorf("%w: resolve final path of %s: %v", ErrPathChanged, cur, lErr)
		}
		if !pathHasParent(lp, chain[len(chain)-1]) {
			_ = f.Close()
			return nil, nil, fmt.Errorf("%w: %s resolved to %s", ErrPathChanged, cur, lp)
		}
	}
	// Windows has no POSIX mode bits, so the policy's private-file requirements
	// map to NTFS ownership, hard-link count and DACL checks on the open handle.
	if pol.RequireOwner || pol.StrictPrivateMode {
		if err := CheckPrivateHandleWindows(windows.Handle(f.Fd()), path, pol.RequireOwner); err != nil {
			_ = f.Close()
			return nil, nil, err
		}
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

// afterDirVerifiedHook is a test seam that runs right after a directory
// component was verified and is held open, so a test can deterministically
// swap the path underneath the walk. Production leaves it nil.
var afterDirVerifiedHook func(verifiedPath string)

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

// broadPrincipalSIDs returns the well-known principals that must never satisfy
// an ownership or DACL check: any local account can create a file owned by them
// or grant them access, so accepting one is equivalent to disabling the check.
func broadPrincipalSIDs() ([]*windows.SID, error) {
	types := []windows.WELL_KNOWN_SID_TYPE{
		windows.WinWorldSid,
		windows.WinBuiltinUsersSid,
		windows.WinBuiltinGuestsSid,
		windows.WinAnonymousSid,
		windows.WinAuthenticatedUserSid,
	}
	sids := make([]*windows.SID, 0, len(types))
	for _, t := range types {
		sid, err := windows.CreateWellKnownSid(t)
		if err != nil {
			return nil, err
		}
		sids = append(sids, sid)
	}
	return sids, nil
}

// administrativeOwnerSIDs returns the well-known administrative principals
// that Windows may legitimately record as the owner of an object created by a
// privileged process (an elevated runner's Administrators group, or SYSTEM).
// These are accepted only in addition to the token's own user SID, and only
// when the token actually holds them with SE_GROUP_OWNER.
func administrativeOwnerSIDs() ([]*windows.SID, error) {
	types := []windows.WELL_KNOWN_SID_TYPE{
		windows.WinBuiltinAdministratorsSid,
		windows.WinLocalSystemSid,
	}
	sids := make([]*windows.SID, 0, len(types))
	for _, t := range types {
		sid, err := windows.CreateWellKnownSid(t)
		if err != nil {
			return nil, err
		}
		sids = append(sids, sid)
	}
	return sids, nil
}

// ownerCandidate is one SID this process may legitimately stamp on a file it
// creates, together with the token field it came from (diagnostics only).
type ownerCandidate struct {
	source string
	sid    *windows.SID
}

// processOwnerCandidates returns every SID that Windows may choose as the owner
// of a file created by this process, in acceptance order, plus a printable
// description of what was considered.
//
// Windows assigns an object's owner from the creating token, but it does not
// simply use TokenUser: when the token lists a group with SE_GROUP_OWNER (the
// elevated Administrators group on a typical CI runner), that group is the
// default owner and the resulting file is owned by BUILTIN\Administrators while
// TokenUser and TokenOwner still name the interactive user. Accepting only the
// latter two therefore rejects every file the process creates while elevated.
//
// The extra candidates are constrained: a SID becomes one only when the current
// token actually holds it with SE_GROUP_OWNER, it is not deny-only, and it is an
// administrative principal (Administrators or SYSTEM). Broad principals
// (Everyone, Users, Guests, Anonymous, Authenticated Users) and arbitrary
// application groups are never accepted, because any account can create a file
// owned by them.
func processOwnerCandidates(tok windows.Token) ([]ownerCandidate, string, error) {
	var candidates []ownerCandidate
	var diag []string

	tu, err := tok.GetTokenUser()
	if err != nil {
		return nil, "", fmt.Errorf("%w: query process user: %v", ErrOwner, err)
	}
	if tu.User.Sid == nil {
		return nil, "", fmt.Errorf("%w: process token has no user SID", ErrOwner)
	}
	userSID, err := tu.User.Sid.Copy()
	if err != nil {
		return nil, "", fmt.Errorf("%w: copy process user SID: %v", ErrOwner, err)
	}
	candidates = append(candidates, ownerCandidate{source: "TokenUser", sid: userSID})
	diag = append(diag, "TokenUser="+userSID.String())

	if ownerSID, ownerErr := currentTokenOwner(tok); ownerErr != nil {
		diag = append(diag, "TokenOwner=<error: "+ownerErr.Error()+">")
	} else if ownerSID != nil {
		candidates = append(candidates, ownerCandidate{source: "TokenOwner", sid: ownerSID})
		diag = append(diag, "TokenOwner="+ownerSID.String())
	}

	ownerGroups, groupErr := ownerGroupsFromToken(tok)
	if groupErr != nil {
		// Missing group data only removes candidates; it never widens the
		// accepted set, so the check still fails closed.
		diag = append(diag, "TokenGroups=<error: "+groupErr.Error()+">")
	}
	var groupNames []string
	for _, g := range ownerGroups {
		candidates = append(candidates, ownerCandidate{source: "TokenGroups(SE_GROUP_OWNER)", sid: g})
		groupNames = append(groupNames, g.String())
	}
	diag = append(diag, "ownerGroups=["+strings.Join(groupNames, " ")+"]")

	return candidates, strings.Join(diag, " "), nil
}

// ownerGroupsFromToken returns SIDs held by tok that Windows would use as the
// default owner of a new object. Only administrative principals are considered:
// a group becomes a candidate only when the token holds it with SE_GROUP_OWNER,
// the group is not deny-only (a filtered UAC token marks Administrators
// deny-only), and the group is one of administrativeOwnerSIDs. Broad principals
// and arbitrary application groups are never accepted as owners.
func ownerGroupsFromToken(tok windows.Token) ([]*windows.SID, error) {
	groups, err := tok.GetTokenGroups()
	if err != nil {
		return nil, err
	}
	administrative, err := administrativeOwnerSIDs()
	if err != nil {
		return nil, err
	}
	var out []*windows.SID
	for _, g := range groups.AllGroups() {
		if g.Sid == nil {
			continue
		}
		if g.Attributes&windows.SE_GROUP_OWNER == 0 {
			continue
		}
		if g.Attributes&windows.SE_GROUP_USE_FOR_DENY_ONLY != 0 {
			continue
		}
		isAdministrative := false
		for _, a := range administrative {
			if g.Sid.Equals(a) {
				isAdministrative = true
				break
			}
		}
		if !isAdministrative {
			continue
		}
		copied, err := g.Sid.Copy()
		if err != nil {
			continue
		}
		out = append(out, copied)
	}
	return out, nil
}

// ownerMatchesToken reports whether fileOwner is one of the SIDs this process
// may legitimately use as an owner. It is separated from token access so the
// acceptance rules can be tested with synthetic SIDs on any Windows host,
// including unelevated ones where the Administrators group is deny-only.
func ownerMatchesToken(fileOwner *windows.SID, candidates []ownerCandidate) bool {
	if fileOwner == nil {
		return false
	}
	for _, c := range candidates {
		if c.sid != nil && fileOwner.Equals(c.sid) {
			return true
		}
	}
	return false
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

	candidates, diag, err := processOwnerCandidates(tok)
	if err != nil {
		return err
	}
	if ownerMatchesToken(fileOwner, candidates) {
		return nil
	}
	// The diagnostic names the exact SIDs that were compared, so a failure on a
	// platform whose ownership rules differ is actionable instead of opaque.
	return fmt.Errorf("%w: %s is owned by %s, which is not an owner SID of this process (%s)", ErrOwner, path, fileOwner.String(), diag)
}

func currentTokenOwner(tok windows.Token) (*windows.SID, error) {
	var needed uint32
	if err := windows.GetTokenInformation(tok, windows.TokenOwner, nil, 0, &needed); err != nil &&
		!errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return nil, err
	}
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
	owner := (*tokenOwner)(unsafe.Pointer(&buf[0])).Owner
	if owner == nil {
		return nil, fmt.Errorf("token owner info has no SID")
	}
	// The SID lives inside buf and is reached through an unsafe interior
	// pointer, which the garbage collector cannot trace. Copy it so the returned
	// SID owns its storage instead of aliasing a buffer that may be reclaimed.
	copied, err := owner.Copy()
	if err != nil {
		return nil, fmt.Errorf("copy token owner SID: %w", err)
	}
	return copied, nil
}

func verifyWindowsDACL(dacl *windows.ACL, hasDACL bool, path string, pol OpenPolicy) error {
	if !hasDACL || dacl == nil {
		return fmt.Errorf("%w: null DACL on %s grants unrestricted access", ErrPermission, path)
	}

	broadSIDs, err := broadPrincipalSIDs()
	if err != nil {
		return err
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

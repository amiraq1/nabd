//go:build windows

package safefs

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// broadReadSIDs are the well-known principals whose read access on a secret
// file means the file is not private to its owner.
var broadReadSIDs = []windows.WELL_KNOWN_SID_TYPE{
	windows.WinWorldSid,             // Everyone
	windows.WinBuiltinUsersSid,      // BUILTIN\Users
	windows.WinAnonymousSid,         // ANONYMOUS LOGON
	windows.WinAuthenticatedUserSid, // Authenticated Users
}

// aclReadMask is every access right that lets a principal read file contents.
const aclReadMask = windows.FILE_READ_DATA | windows.FILE_GENERIC_READ |
	windows.GENERIC_READ | windows.GENERIC_ALL | windows.MAXIMUM_ALLOWED

// CheckPrivateHandleWindows verifies on an already-opened handle that the file
// is private to its owner: a single hard link, owned by the current user or
// BUILTIN\Administrators (when requireOwner is set), and with no allow-ACE that
// grants read access to Everyone, Users, Anonymous or Authenticated Users.
// POSIX mode bits do not exist on Windows, so this is the equivalent of the
// 0600 + owner check performed on Unix.
func CheckPrivateHandleWindows(h windows.Handle, path string, requireOwner bool) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("query file information for %s: %w", path, err)
	}
	if info.NumberOfLinks > 1 {
		return fmt.Errorf("%w: %s has %d hard links", ErrPermission, path, info.NumberOfLinks)
	}

	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("query file ACL for %s: %w", path, err)
	}

	if requireOwner {
		if err := checkOwnerWindows(sd, path); err != nil {
			return err
		}
	}

	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrPermission, path, err)
	}
	if dacl == nil {
		return fmt.Errorf("%w: %s has a NULL DACL that allows unrestricted access", ErrPermission, path)
	}

	broad := make([]*windows.SID, 0, len(broadReadSIDs))
	for _, kind := range broadReadSIDs {
		sid, err := windows.CreateWellKnownSid(kind)
		if err != nil {
			return err
		}
		broad = append(broad, sid)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("inspect ACE for %s: %w", path, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if ace.Mask&aclReadMask == 0 {
			continue
		}
		for _, b := range broad {
			if sid.Equals(b) {
				return fmt.Errorf("%w: %s grants read access to a broad group (Everyone/Users/Anonymous/Authenticated Users)", ErrPermission, path)
			}
		}
	}
	return nil
}

func checkOwnerWindows(sd *windows.SECURITY_DESCRIPTOR, path string) error {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("%w: cannot determine owner of %s", ErrOwner, path)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("query current user: %w", err)
	}
	if owner.Equals(user.User.Sid) {
		return nil
	}
	// Files created by an elevated process are owned by the Administrators group.
	if admins, aerr := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid); aerr == nil && owner.Equals(admins) {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrOwner, path)
}

// HardenPrivateFile replaces the DACL of path with a protected (non-inherited)
// DACL granting full control only to the current user and SYSTEM, so the file
// satisfies CheckPrivateHandleWindows regardless of the parent directory ACL.
func HardenPrivateFile(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("query current user: %w", err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	entries := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.NO_INHERITANCE,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
			},
		},
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.NO_INHERITANCE,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(system),
			},
		},
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("build private ACL: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil); err != nil {
		return fmt.Errorf("restrict ACL of %s: %w", path, err)
	}
	return nil
}

//go:build windows

package safefs

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows private-file policy
//
// A file is "private" when no principal other than its owner, the current user,
// the process token's default owner, SYSTEM, BUILTIN\Administrators and
// CREATOR OWNER holds an allow ACE that grants read, write, delete, WRITE_DAC
// or WRITE_OWNER access to it. This is an allowlist of principals, not a list
// of known-bad groups, so arbitrary local users, domain groups and Interactive
// or Network logon SIDs are rejected as well.
//
// Evaluation is deliberately conservative:
//   - Deny ACEs are not used to excuse a later allow ACE. An allow ACE for a
//     foreign principal is rejected even when a deny ACE precedes it, because
//     effective access then depends on group membership of whoever opens it.
//   - INHERIT_ONLY ACEs do not apply to the object itself and are skipped.
//   - A NULL DACL, an unreadable DACL, or an ACE type whose layout is not
//     understood fails closed.
//
// What this does not prove: it inspects the file's own DACL. It does not
// evaluate rights of the parent directory (a principal who can delete children
// of the directory can replace the file) and it cannot see rights obtained
// through privileges such as SeBackupPrivilege or SeRestorePrivilege.

// riskMask lists the rights that make an ACE significant for a foreign
// principal: any access to the contents, or the ability to change the ACL or
// owner. Rights such as FILE_READ_ATTRIBUTES, READ_CONTROL and SYNCHRONIZE
// alone do not expose contents and are not flagged.
const riskMask = windows.FILE_READ_DATA | // also FILE_LIST_DIRECTORY
	windows.FILE_WRITE_DATA |
	windows.FILE_APPEND_DATA |
	windows.DELETE |
	windows.WRITE_DAC |
	windows.WRITE_OWNER |
	windows.GENERIC_READ |
	windows.GENERIC_WRITE |
	windows.GENERIC_ALL |
	windows.MAXIMUM_ALLOWED

// CheckPrivateHandleWindows verifies on an already-opened handle that the file
// is private to its owner under the policy above, has a single hard link and,
// when requireOwner is set, is owned by an expected principal. All inspection
// is performed on the handle that the caller then reads from, so the checked
// object and the used object cannot differ.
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
	principals, err := trustedPrincipals()
	if err != nil {
		return err
	}
	if requireOwner {
		if err := checkOwnerWindows(sd, path, principals.owners()); err != nil {
			return err
		}
	}
	return checkDACLWindows(sd, path, principals.dacl())
}

// ACE types not exported by x/sys/windows (winnt.h values).
const (
	aceAllowedCompound       = 0x4
	aceAllowedObject         = 0x5
	aceAllowedCallback       = 0x9
	aceAllowedCallbackObject = 0xB
)

type principalSet struct {
	user, tokenOwner, admins, system, creatorOwner *windows.SID
}

func trustedPrincipals() (principalSet, error) {
	var p principalSet
	tok := windows.GetCurrentProcessToken()
	user, err := tok.GetTokenUser()
	if err != nil {
		return p, fmt.Errorf("query current user: %w", err)
	}
	p.user = user.User.Sid
	p.tokenOwner = tokenDefaultOwner(tok)
	if p.admins, err = windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid); err != nil {
		return p, err
	}
	if p.system, err = windows.CreateWellKnownSid(windows.WinLocalSystemSid); err != nil {
		return p, err
	}
	if p.creatorOwner, err = windows.CreateWellKnownSid(windows.WinCreatorOwnerSid); err != nil {
		return p, err
	}
	return p, nil
}

// tokenDefaultOwner returns the SID that becomes the owner of objects this
// process creates. For a standard user it equals the user SID. For an elevated
// administrator Windows defaults it to BUILTIN\Administrators unless the
// "Default owner" security policy says otherwise, so it is read from the token
// instead of assumed.
func tokenDefaultOwner(tok windows.Token) *windows.SID {
	var need uint32
	_ = windows.GetTokenInformation(tok, windows.TokenOwner, nil, 0, &need)
	if need == 0 {
		return nil
	}
	buf := make([]byte, need)
	if err := windows.GetTokenInformation(tok, windows.TokenOwner, &buf[0], need, &need); err != nil {
		return nil
	}
	return *(**windows.SID)(unsafe.Pointer(&buf[0]))
}

// owners lists principals accepted as file owner.
func (p principalSet) owners() []*windows.SID {
	return nonNil(p.user, p.tokenOwner, p.admins)
}

// dacl lists principals allowed to appear in allow ACEs.
func (p principalSet) dacl() []*windows.SID {
	return nonNil(p.user, p.tokenOwner, p.admins, p.system, p.creatorOwner)
}

func nonNil(sids ...*windows.SID) []*windows.SID {
	out := sids[:0:0]
	for _, s := range sids {
		if s != nil {
			out = append(out, s)
		}
	}
	return out
}

func sidIn(sid *windows.SID, set []*windows.SID) bool {
	for _, s := range set {
		if sid.Equals(s) {
			return true
		}
	}
	return false
}

func checkOwnerWindows(sd *windows.SECURITY_DESCRIPTOR, path string, accepted []*windows.SID) error {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("%w: cannot determine owner of %s", ErrOwner, path)
	}
	if sidIn(owner, accepted) {
		return nil
	}
	return fmt.Errorf("%w: %s is owned by %s, expected the current user or BUILTIN\\Administrators", ErrOwner, path, owner.String())
}

func checkDACLWindows(sd *windows.SECURITY_DESCRIPTOR, path string, trusted []*windows.SID) error {
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrPermission, path, err)
	}
	if dacl == nil {
		return fmt.Errorf("%w: %s has a NULL DACL that allows unrestricted access", ErrPermission, path)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("%w: cannot inspect ACE %d of %s: %v", ErrPermission, i, path, err)
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE, aceAllowedCallback:
			// Both share the header, mask and SID layout.
		default:
			if ace.Header.AceType == aceAllowedCompound ||
				ace.Header.AceType == aceAllowedObject ||
				ace.Header.AceType == aceAllowedCallbackObject {
				return fmt.Errorf("%w: %s has an unsupported allow ACE type %d", ErrPermission, path, ace.Header.AceType)
			}
			continue // audit, alarm, mandatory label and other non-allow entries
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if uint32(ace.Mask)&riskMask == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sidIn(sid, trusted) {
			continue
		}
		return fmt.Errorf("%w: %s grants access (mask 0x%08x) to %s, which is not the current user, SYSTEM or Administrators",
			ErrPermission, path, uint32(ace.Mask), describeSID(sid))
	}
	return nil
}

func describeSID(sid *windows.SID) string {
	account, domain, _, err := sid.LookupAccount("")
	if err == nil && account != "" {
		if domain != "" {
			return domain + `\` + account + " (" + sid.String() + ")"
		}
		return account + " (" + sid.String() + ")"
	}
	return sid.String()
}

// HardenPrivateFile replaces the DACL of path with a protected (non-inherited)
// DACL granting full control only to the current user and SYSTEM, so the file
// satisfies CheckPrivateHandleWindows regardless of the parent directory ACL.
// Administrators are intentionally not added: they can take ownership anyway,
// and omitting them keeps the ACL minimal.
func HardenPrivateFile(path string) error {
	return restrictToUserAndSystem(path, windows.NO_INHERITANCE)
}

// HardenPrivateDir applies the same protected DACL to a directory and makes it
// inheritable, so every file created inside receives a private ACL. It exists
// for test roots: a default temp directory can carry inherited ACEs for other
// local accounts (service and sandbox users), which the private-file policy
// correctly rejects.
func HardenPrivateDir(path string) error {
	return restrictToUserAndSystem(path, windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT)
}

func restrictToUserAndSystem(path string, inheritance uint32) error {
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
			Inheritance:       inheritance,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
			},
		},
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       inheritance,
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

// PermissionHint returns remediation text for a rejected private file. It names
// the exact path, never file contents.
func PermissionHint(path string) string {
	return fmt.Sprintf(`restrict the file to your account and verify it:
  icacls "%[1]s" /inheritance:r /grant:r "%%USERNAME%%:(F)"      (PowerShell: use $env:USERNAME instead of %%USERNAME%%)
  icacls "%[1]s"
The second command must list only your account (SYSTEM and Administrators are also accepted). If the file is owned by another account run: icacls "%[1]s" /setowner "%%USERNAME%%"
If the file has several hard links, copy its contents to a new file and delete the old name.`, path)
}

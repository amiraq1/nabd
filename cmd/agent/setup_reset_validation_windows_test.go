//go:build windows

package main

import (
	"testing"

	"golang.org/x/sys/windows"
)

const fileDeleteChild = windows.ACCESS_MASK(0x00000040)

// denyRight adds a deny ACE for right to path for the current user and restores
// the original DACL on cleanup.
func denyRight(t *testing.T, path string, right windows.ACCESS_MASK) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	old, _, err := sd.DACL()
	if err != nil {
		t.Fatalf("DACL: %v", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: right,
		AccessMode:        windows.DENY_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
		},
	}}, old)
	if err != nil {
		t.Fatalf("ACLFromEntries: %v", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatalf("SetNamedSecurityInfo: %v", err)
	}
	t.Cleanup(func() {
		_ = sd
		_ = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, old, nil)
	})
}

// restrictFileDelete denies DELETE on file and FILE_DELETE_CHILD on dir for the
// current user so os.Remove fails with a real permission error.
func restrictFileDelete(t *testing.T, dir, file string) {
	t.Helper()
	denyRight(t, dir, fileDeleteChild)
	denyRight(t, file, windows.DELETE)
}

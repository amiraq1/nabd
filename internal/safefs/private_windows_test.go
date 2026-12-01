//go:build windows

package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

var privatePolicy = OpenPolicy{
	MaxBytes:          4096,
	RequireOwner:      true,
	StrictPrivateMode: true,
	RejectExecutable:  true,
}

// grantRead adds an inheritable allow-ACE for a well-known SID to the DACL of
// path, leaving the existing (inherited) entries in place.
func grantRead(t *testing.T, path string, kind windows.WELL_KNOWN_SID_TYPE, inherit uint32) {
	t.Helper()
	sid, err := windows.CreateWellKnownSid(kind)
	if err != nil {
		t.Fatalf("CreateWellKnownSid: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	old, _, err := sd.DACL()
	if err != nil {
		t.Fatalf("DACL: %v", err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       inherit,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, old)
	if err != nil {
		t.Fatalf("ACLFromEntries: %v", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatalf("SetNamedSecurityInfo: %v", err)
	}
}

func writeKey(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("sk-test-not-a-real-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPrivatePolicyAcceptsHardenedFile(t *testing.T) {
	p := writeKey(t, t.TempDir(), "key")
	if err := HardenPrivateFile(p); err != nil {
		t.Fatalf("HardenPrivateFile: %v", err)
	}
	if _, _, err := ReadFileNoFollow(p, privatePolicy); err != nil {
		t.Fatalf("hardened file rejected: %v", err)
	}
}

func TestPrivatePolicyRejectsBroadGroupRead(t *testing.T) {
	for name, kind := range map[string]windows.WELL_KNOWN_SID_TYPE{
		"Everyone":           windows.WinWorldSid,
		"Users":              windows.WinBuiltinUsersSid,
		"AuthenticatedUsers": windows.WinAuthenticatedUserSid,
	} {
		t.Run(name, func(t *testing.T) {
			p := writeKey(t, t.TempDir(), "key")
			if err := HardenPrivateFile(p); err != nil {
				t.Fatal(err)
			}
			grantRead(t, p, kind, windows.NO_INHERITANCE)
			_, _, err := ReadFileNoFollow(p, privatePolicy)
			if !errors.Is(err, ErrPermission) {
				t.Fatalf("expected ErrPermission for %s read ACE, got %v", name, err)
			}
		})
	}
}

func TestPrivatePolicyRejectsHardLink(t *testing.T) {
	dir := t.TempDir()
	p := writeKey(t, dir, "key")
	if err := HardenPrivateFile(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(p, filepath.Join(dir, "alias")); err != nil {
		t.Skipf("hard links unsupported on this volume: %v", err)
	}
	if _, _, err := ReadFileNoFollow(p, privatePolicy); !errors.Is(err, ErrPermission) {
		t.Fatalf("expected ErrPermission for a multiply-linked key file, got %v", err)
	}
}

// Workspace reads use a policy without the private flags and must keep working
// on files with ordinary inherited ACLs.
func TestNonPrivatePolicyDoesNotCheckACL(t *testing.T) {
	p := writeKey(t, t.TempDir(), "plain")
	grantRead(t, p, windows.WinWorldSid, windows.NO_INHERITANCE)
	if _, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096}); err != nil {
		t.Fatalf("non-private policy must not apply the ACL check: %v", err)
	}
}

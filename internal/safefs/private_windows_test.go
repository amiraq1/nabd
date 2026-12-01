//go:build windows

package safefs

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

var privatePolicy = OpenPolicy{
	MaxBytes:          4096,
	RequireOwner:      true,
	StrictPrivateMode: true,
	RejectExecutable:  true,
}

const foreignSID = "S-1-5-21-1111111111-2222222222-3333333333-1001"

// grantRead adds an allow-ACE for a well-known SID to the DACL of path, leaving
// the existing entries in place.
func grantRead(t *testing.T, path string, kind windows.WELL_KNOWN_SID_TYPE, inherit uint32) {
	t.Helper()
	sid, err := windows.CreateWellKnownSid(kind)
	if err != nil {
		t.Fatalf("CreateWellKnownSid: %v", err)
	}
	grantSID(t, path, sid, inherit)
}

func grantSID(t *testing.T, path string, sid *windows.SID, inherit uint32) {
	t.Helper()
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
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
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

func currentUserSID(t *testing.T) string {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return u.User.Sid.String()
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
		"Anonymous":          windows.WinAnonymousSid,
		"Interactive":        windows.WinInteractiveSid,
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
			if !strings.Contains(err.Error(), p) {
				t.Errorf("error must name the offending path: %v", err)
			}
		})
	}
}

// A principal that is none of the well-known broad groups (another local user,
// a domain group) must also be rejected: the policy is an allowlist.
func TestPrivatePolicyRejectsArbitraryForeignPrincipal(t *testing.T) {
	p := writeKey(t, t.TempDir(), "key")
	if err := HardenPrivateFile(p); err != nil {
		t.Fatal(err)
	}
	sid, err := windows.StringToSid(foreignSID)
	if err != nil {
		t.Fatal(err)
	}
	grantSID(t, p, sid, windows.NO_INHERITANCE)
	if _, _, err := ReadFileNoFollow(p, privatePolicy); !errors.Is(err, ErrPermission) {
		t.Fatalf("expected ErrPermission for a foreign SID, got %v", err)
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

// A directory junction (a reparse point that needs no privilege) in the path
// must be refused before the file is opened.
func TestPrivatePolicyRejectsReparsePointInPath(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	p := writeKey(t, real, "key")
	if err := HardenPrivateFile(p); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, real).CombinedOutput(); err != nil {
		t.Skipf("cannot create a junction: %v: %s", err, out)
	}
	_, _, err := ReadFileNoFollow(filepath.Join(link, "key"), privatePolicy)
	if !errors.Is(err, ErrSymlink) {
		t.Fatalf("expected ErrSymlink through a junction, got %v", err)
	}
}

func TestPrivatePolicyRejectsFileSymlink(t *testing.T) {
	dir := t.TempDir()
	target := writeKey(t, dir, "target")
	if err := HardenPrivateFile(target); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "linkfile")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("creating a file symlink needs privilege or Developer Mode: %v", err)
	}
	if _, _, err := ReadFileNoFollow(link, privatePolicy); !errors.Is(err, ErrSymlink) {
		t.Fatalf("expected ErrSymlink, got %v", err)
	}
}

// Owner and DACL decisions are exercised on security descriptors built from
// SDDL, which covers cases (foreign owner, NULL DACL, deny ordering,
// inherit-only entries) that cannot be created without extra privileges.
func TestDACLPolicyFromSDDL(t *testing.T) {
	me := currentUserSID(t)
	principals, err := trustedPrincipals()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		sddl   string
		accept bool
	}{
		{"user, SYSTEM, admins", "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + me + ")", true},
		{"creator owner", "D:P(A;;FA;;;CO)(A;;FA;;;" + me + ")", true},
		{"empty DACL denies everyone", "D:P", true},
		{"everyone read", "D:(A;;FR;;;WD)(A;;FA;;;" + me + ")", false},
		{"users read", "D:(A;;FR;;;BU)", false},
		{"authenticated users read", "D:(A;;FR;;;AU)", false},
		{"anonymous read", "D:(A;;FR;;;AN)", false},
		{"interactive read", "D:(A;;FR;;;IU)", false},
		{"network read", "D:(A;;FR;;;NU)", false},
		{"foreign user read", "D:(A;;FR;;;" + foreignSID + ")", false},
		{"foreign user write data", "D:(A;;0x2;;;" + foreignSID + ")", false},
		{"foreign user write DAC", "D:(A;;WD;;;" + foreignSID + ")", false},
		{"foreign user delete", "D:(A;;SD;;;" + foreignSID + ")", false},
		{"foreign generic all", "D:(A;;GA;;;" + foreignSID + ")", false},
		{"deny does not excuse a later allow", "D:(D;;FR;;;WD)(A;;FR;;;WD)", false},
		{"inherit-only entry does not apply to the file", "D:(A;IO;FR;;;WD)(A;;FA;;;" + me + ")", true},
		{"attribute-only access is not content access", "D:(A;;0x80;;;WD)(A;;FA;;;" + me + ")", true},
		{"read-control only", "D:(A;;RC;;;WD)(A;;FA;;;" + me + ")", true},
		{"NULL DACL", "D:NO_ACCESS_CONTROL", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(tc.sddl)
			if err != nil {
				t.Fatalf("SDDL %q: %v", tc.sddl, err)
			}
			err = checkDACLWindows(sd, `C:\x\key`, principals.dacl())
			if tc.accept && err != nil {
				t.Fatalf("expected accept, got %v", err)
			}
			if !tc.accept && !errors.Is(err, ErrPermission) {
				t.Fatalf("expected ErrPermission, got %v", err)
			}
		})
	}
}

func TestOwnerPolicyFromSDDL(t *testing.T) {
	me := currentUserSID(t)
	principals, err := trustedPrincipals()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		owner  string
		accept bool
	}{
		{"current user", me, true},
		{"administrators", "BA", true},
		{"foreign user", foreignSID, false},
		{"SYSTEM", "SY", false},
		{"everyone", "WD", false},
		{"users", "BU", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString("O:" + tc.owner + "D:P(A;;FA;;;SY)")
			if err != nil {
				t.Fatal(err)
			}
			err = checkOwnerWindows(sd, `C:\x\key`, principals.owners())
			if tc.accept && err != nil {
				t.Fatalf("expected accept, got %v", err)
			}
			if !tc.accept && !errors.Is(err, ErrOwner) {
				t.Fatalf("expected ErrOwner, got %v", err)
			}
		})
	}
}

// Files created by this process must satisfy the policy whichever token it
// runs with. The observed owner is logged so the standard-user and elevated
// results can be compared in the evidence.
func TestOwnerOfNewlyCreatedFileIsAccepted(t *testing.T) {
	p := writeKey(t, t.TempDir(), "key")
	sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	principals, err := trustedPrincipals()
	if err != nil {
		t.Fatal(err)
	}
	elevated := windows.GetCurrentProcessToken().IsElevated()
	t.Logf("elevated=%v user=%s tokenDefaultOwner=%v fileOwner=%s", elevated, currentUserSID(t), principals.tokenOwner, owner)
	if !sidIn(owner, principals.owners()) {
		t.Fatalf("a file created by this process is owned by %s, which the policy rejects", owner)
	}
}

// TestElevatedProcessCreatedFile is a privileged integration test. It runs
// only in an elevated process (run the test binary from an Administrator
// shell) and is skipped, not passed, otherwise.
func TestElevatedProcessCreatedFile(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("PRIVILEGED: requires an elevated (Administrator) process; not executed")
	}
	p := writeKey(t, t.TempDir(), "key")
	sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, _ := sd.Owner()
	t.Logf("elevated: owner of a newly created file = %s", owner)
	if err := HardenPrivateFile(p); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadFileNoFollow(p, privatePolicy); err != nil {
		t.Fatalf("a hardened file created by an elevated process was rejected: %v", err)
	}
}

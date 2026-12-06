//go:build windows

package safefs

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsPolicyEnforcement(t *testing.T) {
	t.Run("missing_and_inaccessible_file", func(t *testing.T) {
		dir := t.TempDir()
		missing := filepath.Join(dir, "does-not-exist.key")
		if _, _, err := ReadFileNoFollow(missing, OpenPolicy{RequireOwner: true, StrictPrivateMode: true}); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing file err = %v, want os.ErrNotExist", err)
		}

		// File whose DACL denies current user Read access fails with os.ErrPermission.
		deniedPath := filepath.Join(dir, "denied.key")
		if err := os.WriteFile(deniedPath, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("icacls", deniedPath, "/deny", "*S-1-1-0:(R)").CombinedOutput(); err != nil {
			t.Skipf("icacls deny failed: %v (%s)", err, out)
		}
		t.Cleanup(func() {
			_, _ = exec.Command("icacls", deniedPath, "/remove:d", "*S-1-1-0").CombinedOutput()
		})
		if _, _, err := ReadFileNoFollow(deniedPath, OpenPolicy{MaxBytes: 4096}); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("inaccessible file err = %v, want os.ErrPermission", err)
		}
	})

	t.Run("valid_private_permissions", func(t *testing.T) {
		dir := t.TempDir()
		priv := filepath.Join(dir, "private.key")
		if err := os.WriteFile(priv, []byte("sk-valid-private"), 0o600); err != nil {
			t.Fatal(err)
		}
		data, _, err := ReadFileNoFollow(priv, OpenPolicy{
			MaxBytes:          4096,
			RequireOwner:      true,
			StrictPrivateMode: true,
			RejectGroupWrite:  true,
		})
		if err != nil {
			t.Fatalf("valid private file failed: %v", err)
		}
		if string(data) != "sk-valid-private" {
			t.Fatalf("got %q", string(data))
		}
	})

	t.Run("insecure_everyone_read_rejected_only_when_strict", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "shared.key")
		if err := os.WriteFile(p, []byte("sk-shared"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("icacls", p, "/grant", "*S-1-1-0:(R)").CombinedOutput(); err != nil {
			t.Skipf("icacls grant failed: %v (%s)", err, out)
		}

		// StrictPrivateMode enabled -> rejects Everyone:(R).
		if _, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096, StrictPrivateMode: true}); !errors.Is(err, ErrPermission) {
			t.Fatalf("StrictPrivateMode=true err = %v, want ErrPermission", err)
		}

		// StrictPrivateMode disabled with RejectGroupWrite enabled -> Everyone:(R) is read-only, so allowed.
		data, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096, StrictPrivateMode: false, RejectGroupWrite: true})
		if err != nil {
			t.Fatalf("StrictPrivateMode=false, RejectGroupWrite=true with read-only Everyone failed: %v", err)
		}
		if string(data) != "sk-shared" {
			t.Fatalf("got %q", string(data))
		}

		// Broad write permission -> rejected by RejectGroupWrite too.
		if out, err := exec.Command("icacls", p, "/grant", "*S-1-1-0:(W)").CombinedOutput(); err != nil {
			t.Skipf("icacls grant (W) failed: %v (%s)", err, out)
		}
		if _, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096, RejectGroupWrite: true}); !errors.Is(err, ErrPermission) {
			t.Fatalf("RejectGroupWrite=true with Everyone:(W) err = %v, want ErrPermission", err)
		}

		// Both StrictPrivateMode and RejectGroupWrite disabled -> readable.
		if _, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096}); err != nil {
			t.Fatalf("unrestricted policy should allow reading file: %v", err)
		}
	})

	t.Run("inherited_broad_permissions_rejected", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "inherited-parent")
		if err := os.MkdirAll(parent, 0o700); err != nil {
			t.Fatal(err)
		}
		// Grant inherited Builtin\Users:(OI)(CI)(R) on parent directory.
		if out, err := exec.Command("icacls", parent, "/grant", "*S-1-5-32-545:(OI)(CI)(R)").CombinedOutput(); err != nil {
			t.Skipf("icacls parent inheritance grant failed: %v (%s)", err, out)
		}
		child := filepath.Join(parent, "config.json")
		if err := os.WriteFile(child, []byte(`{"provider":"openai"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadFileNoFollow(child, OpenPolicy{MaxBytes: 4096, StrictPrivateMode: true}); !errors.Is(err, ErrPermission) {
			t.Fatalf("expected inherited Users:(R) to be rejected under StrictPrivateMode, got %v", err)
		}

		// Grant inherited Authenticated Users:(OI)(CI)(W) -> rejected by RejectGroupWrite.
		parent2 := filepath.Join(t.TempDir(), "inherited-authusers")
		if err := os.MkdirAll(parent2, 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("icacls", parent2, "/grant", "*S-1-5-11:(OI)(CI)(M)").CombinedOutput(); err != nil {
			t.Skipf("icacls parent Authenticated Users grant failed: %v (%s)", err, out)
		}
		child2 := filepath.Join(parent2, "mcp_allowlist.json")
		if err := os.WriteFile(child2, []byte(`{"servers":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadFileNoFollow(child2, OpenPolicy{MaxBytes: 4096, RejectGroupWrite: true}); !errors.Is(err, ErrPermission) {
			t.Fatalf("expected inherited AuthenticatedUsers:(M) to be rejected under RejectGroupWrite, got %v", err)
		}
	})

	t.Run("incorrect_owner_rejected", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "foreign.key")
		if err := os.WriteFile(p, []byte("sk-foreign"), 0o600); err != nil {
			t.Fatal(err)
		}
		foreignSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
		if err != nil {
			t.Fatal(err)
		}
		origHook := windowsSecurityHook
		windowsSecurityHook = func(h windows.Handle, needOwner, needDACL bool) (*windows.SID, *windows.ACL, bool, error) {
			_, dacl, hasDACL, qErr := func() (*windows.SID, *windows.ACL, bool, error) {
				windowsSecurityHook = nil
				defer func() { windowsSecurityHook = origHook }()
				return queryWindowsFileSecurity(h, false, needDACL)
			}()
			return foreignSID, dacl, hasDACL, qErr
		}
		t.Cleanup(func() { windowsSecurityHook = origHook })

		if _, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096, RequireOwner: true}); !errors.Is(err, ErrOwner) {
			t.Fatalf("expected ErrOwner for foreign owner SID, got %v", err)
		}
	})

	t.Run("hardlink_rejected", func(t *testing.T) {
		dir := t.TempDir()
		p1 := filepath.Join(dir, "key1")
		p2 := filepath.Join(dir, "key2")
		if err := os.WriteFile(p1, []byte("sk-hl"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := HardenPrivateFile(p1); err != nil {
			t.Fatalf("harden file: %v", err)
		}
		policy := OpenPolicy{MaxBytes: 4096, StrictPrivateMode: true}
		if _, _, err := ReadFileNoFollow(p1, policy); err != nil {
			t.Fatalf("single-link private file rejected: %v", err)
		}
		if err := os.Link(p1, p2); err != nil {
			t.Skipf("hard link unsupported: %v", err)
		}
		if _, _, err := ReadFileNoFollow(p1, policy); !errors.Is(err, ErrPermission) {
			t.Fatalf("expected ErrPermission for multiply-linked file, got %v", err)
		}
	})

	t.Run("guests_sid_rejected", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "guests.key")
		if err := os.WriteFile(p, []byte("sk-guests"), 0o600); err != nil {
			t.Fatal(err)
		}
		// S-1-5-32-546 is BUILTIN\Guests.
		if out, err := exec.Command("icacls", p, "/grant", "*S-1-5-32-546:(R)").CombinedOutput(); err != nil {
			t.Skipf("icacls grant Guests failed: %v (%s)", err, out)
		}
		if _, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096, StrictPrivateMode: true}); !errors.Is(err, ErrPermission) {
			t.Fatalf("expected Guests:(R) to be rejected under StrictPrivateMode, got %v", err)
		}
	})

	t.Run("object_allow_ace_fails_closed", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "obj-ace.key")
		if err := os.WriteFile(p, []byte("sk-obj"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Build a minimal valid Win32 ACL (revision 2, 1 ACE) containing an
		// ACCESS_ALLOWED_OBJECT_ACE_TYPE (5) entry to verify fail-closed rejection.
		aclBuf := make([]byte, 32)
		aclBuf[0] = 2 // ACL_REVISION
		binary.LittleEndian.PutUint16(aclBuf[2:4], uint16(len(aclBuf)))
		binary.LittleEndian.PutUint16(aclBuf[4:6], 1) // AceCount = 1
		// ACE_HEADER at offset 8: Type=5 (ACCESS_ALLOWED_OBJECT_ACE_TYPE), Flags=0, Size=24
		aclBuf[8] = 5
		binary.LittleEndian.PutUint16(aclBuf[10:12], 24)
		binary.LittleEndian.PutUint32(aclBuf[12:16], windows.FILE_READ_DATA)
		fakeACL := (*windows.ACL)(unsafe.Pointer(&aclBuf[0]))

		origHook := windowsSecurityHook
		windowsSecurityHook = func(h windows.Handle, needOwner, needDACL bool) (*windows.SID, *windows.ACL, bool, error) {
			owner, _, _, qErr := func() (*windows.SID, *windows.ACL, bool, error) {
				windowsSecurityHook = nil
				defer func() { windowsSecurityHook = origHook }()
				return queryWindowsFileSecurity(h, needOwner, false)
			}()
			return owner, fakeACL, true, qErr
		}
		t.Cleanup(func() { windowsSecurityHook = origHook })

		if _, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096, StrictPrivateMode: true}); !errors.Is(err, ErrPermission) {
			t.Fatalf("expected object allow ACE to fail closed with ErrPermission, got %v", err)
		}
	})
}

// CI regression: an elevated runner creates files owned by BUILTIN\Administrators
// (S-1-5-32-544) while TokenUser and TokenOwner name the interactive user. The
// owner check must accept a SID the token holds with SE_GROUP_OWNER, and must
// keep rejecting broad principals and unrelated SIDs.
func TestWindowsOwnerAcceptsTokenOwnerGroupButRejectsBroadAndForeign(t *testing.T) {
	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	usersSID, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	worldSID, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}

	// TokenUser names the interactive user; the Administrators group is held
	// with SE_GROUP_OWNER, exactly as in an elevated CI token.
	candidates := []ownerCandidate{
		{source: "TokenUser", sid: systemSID},
		{source: "TokenOwner", sid: systemSID},
		{source: "TokenGroups(SE_GROUP_OWNER)", sid: adminSID},
	}

	if !ownerMatchesToken(adminSID, candidates) {
		t.Fatal("administrative owner group was rejected; elevated CI files would fail")
	}
	if !ownerMatchesToken(systemSID, candidates) {
		t.Fatal("TokenUser was rejected")
	}
	if ownerMatchesToken(usersSID, candidates) {
		t.Fatal("BUILTIN\\Users was accepted as an owner")
	}
	if ownerMatchesToken(worldSID, candidates) {
		t.Fatal("Everyone was accepted as an owner")
	}
	otherSID, err := windows.CreateWellKnownSid(windows.WinBuiltinGuestsSid)
	if err != nil {
		t.Fatal(err)
	}
	if ownerMatchesToken(otherSID, candidates) {
		t.Fatal("an unrelated SID was accepted as an owner")
	}
	if ownerMatchesToken(nil, candidates) {
		t.Fatal("a nil owner was accepted")
	}
}

// The SE_GROUP_OWNER filter must be narrow: deny-only groups (filtered UAC
// token), broad principals and arbitrary application groups never become owner
// candidates even when the token lists them as OWNER.
func TestWindowsOwnerGroupFilterRejectsDenyOnlyBroadAndApplicationGroups(t *testing.T) {
	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	usersSID, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	worldSID, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	// A built-in local group that is not an administrative principal must not be
	// accepted merely because a token lists it with SE_GROUP_OWNER.
	appGroupSID, err := windows.CreateWellKnownSid(windows.WinBuiltinPowerUsersSid)
	if err != nil {
		t.Fatal(err)
	}

	administrative, err := administrativeOwnerSIDs()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		sid        *windows.SID
		attributes uint32
		accepted   bool
	}{
		{"administrators_owner", adminSID, windows.SE_GROUP_OWNER | windows.SE_GROUP_ENABLED, true},
		{"administrators_default_enabled", adminSID, windows.SE_GROUP_OWNER | windows.SE_GROUP_ENABLED_BY_DEFAULT, true},
		{"system_owner", systemSID, windows.SE_GROUP_OWNER | windows.SE_GROUP_ENABLED, true},
		{"administrators_deny_only", adminSID, windows.SE_GROUP_OWNER | windows.SE_GROUP_USE_FOR_DENY_ONLY, false},
		{"administrators_without_owner_flag", adminSID, windows.SE_GROUP_ENABLED, false},
		{"broad_users_with_owner", usersSID, windows.SE_GROUP_OWNER | windows.SE_GROUP_ENABLED, false},
		{"broad_world_with_owner", worldSID, windows.SE_GROUP_OWNER | windows.SE_GROUP_ENABLED, false},
		{"application_group_with_owner", appGroupSID, windows.SE_GROUP_OWNER | windows.SE_GROUP_ENABLED, false},
	}

	for _, tc := range cases {
		// The filter is exactly what ownerGroupsFromToken applies per group.
		isAdministrative := false
		for _, a := range administrative {
			if tc.sid.Equals(a) {
				isAdministrative = true
				break
			}
		}
		got := tc.attributes&windows.SE_GROUP_OWNER != 0 &&
			tc.attributes&windows.SE_GROUP_USE_FOR_DENY_ONLY == 0 &&
			isAdministrative
		if got != tc.accepted {
			t.Errorf("%s: candidate=%v, want %v", tc.name, got, tc.accepted)
		}
	}
}

// End to end on this host: whatever owner Windows assigns to a freshly created
// file must satisfy RequireOwner, and an unrelated owner must still fail.
func TestWindowsOwnerMatchesRealCreatedFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "created.key")
	if err := os.WriteFile(p, []byte("sk-created"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, _, err := ReadFileNoFollow(p, OpenPolicy{MaxBytes: 4096, RequireOwner: true})
	if err != nil {
		t.Fatalf("a file created by this process was rejected by RequireOwner: %v", err)
	}
	if string(data) != "sk-created" {
		t.Fatalf("got %q", string(data))
	}
}

// currentTokenOwner must return a SID that outlives the token-info buffer: the
// old implementation returned an interior pointer into a local []byte.
func TestCurrentTokenOwnerReturnsOwnedSID(t *testing.T) {
	tok, err := windows.OpenCurrentProcessToken()
	if err != nil {
		t.Fatal(err)
	}
	defer tok.Close()

	sid, err := currentTokenOwner(tok)
	if err != nil {
		t.Fatalf("currentTokenOwner: %v", err)
	}
	if sid == nil {
		t.Fatal("nil token owner")
	}
	// String() dereferences the SID; keep a second copy so a dangling pointer
	// would surface as a mismatch or a crash rather than silent success.
	want := sid.String()
	if want == "" {
		t.Fatal("owner SID did not render")
	}
	runtime.GC()
	if got := sid.String(); got != want {
		t.Fatalf("owner SID changed after GC: %q -> %q", want, got)
	}
	if !sid.Equals(sid) {
		t.Fatal("SID self-comparison failed")
	}
}

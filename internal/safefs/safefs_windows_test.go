//go:build windows

package safefs

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		if err := os.Link(p1, p2); err != nil {
			t.Skipf("hard link unsupported: %v", err)
		}
		if _, _, err := ReadFileNoFollow(p1, OpenPolicy{MaxBytes: 4096, StrictPrivateMode: true}); !errors.Is(err, ErrPermission) || !strings.Contains(err.Error(), "multiply-linked") {
			t.Fatalf("expected multiply-linked ErrPermission, got %v", err)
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

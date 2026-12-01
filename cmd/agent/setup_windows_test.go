//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// A key saved into a directory whose ACL grants Everyone read (inheritable)
// must still be private: writeSecureFile has to cut the inherited ACEs, and
// readSavedKey has to refuse a file that kept them.
func TestSavedKeyIsPrivateInBroadlyReadableDirectory(t *testing.T) {
	dir := t.TempDir()
	world, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(world),
		},
	}}, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}

	naive := filepath.Join(dir, "naive_key")
	if err := os.WriteFile(naive, []byte("sk-test-not-a-real-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSavedKey(naive); err == nil {
		t.Fatal("a key file inheriting an Everyone read ACE must be rejected")
	}

	if err := writeSecureFile(dir, "api_key", []byte("sk-test-not-a-real-key\n"), 0o600); err != nil {
		t.Fatalf("writeSecureFile: %v", err)
	}
	got, err := readSavedKey(filepath.Join(dir, "api_key"))
	if err != nil {
		t.Fatalf("key written by writeSecureFile must be private and readable: %v", err)
	}
	if got != "sk-test-not-a-real-key" {
		t.Fatalf("unexpected key content")
	}
}

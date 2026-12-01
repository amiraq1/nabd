//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

const testKeyText = "sk-test-not-a-real-key"

// broadReadableDir returns a directory whose ACL grants Everyone read through
// an inheritable entry, as a shared or misconfigured config location would.
func broadReadableDir(t *testing.T) string {
	t.Helper()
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
	return dir
}

// A key saved into a directory whose ACL grants Everyone read (inheritable)
// must still be private: writeSecureFile has to cut the inherited ACEs, and
// readSavedKey has to refuse a file that kept them.
func TestSavedKeyIsPrivateInBroadlyReadableDirectory(t *testing.T) {
	dir := broadReadableDir(t)
	naive := filepath.Join(dir, "naive_key")
	if err := os.WriteFile(naive, []byte(testKeyText+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSavedKey(naive); err == nil {
		t.Fatal("a key file inheriting an Everyone read ACE must be rejected")
	}

	if err := writeSecureFile(dir, "api_key", []byte(testKeyText+"\n"), 0o600); err != nil {
		t.Fatalf("writeSecureFile: %v", err)
	}
	got, err := readSavedKey(filepath.Join(dir, "api_key"))
	if err != nil {
		t.Fatalf("key written by writeSecureFile must be private and readable: %v", err)
	}
	if got != testKeyText {
		t.Fatalf("unexpected key content")
	}
}

// The rejection must name the file and the exact fix, and must never echo the
// secret.
func TestRejectedKeyErrorNamesPathAndRemediationWithoutSecret(t *testing.T) {
	dir := broadReadableDir(t)
	p := filepath.Join(dir, "api_key")
	if err := os.WriteFile(p, []byte(testKeyText+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := readSavedKey(p)
	if err == nil {
		t.Fatal("expected rejection")
	}
	msg := err.Error()
	for _, want := range []string{p, "icacls", "/inheritance:r", "/grant:r"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error is missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, testKeyText) {
		t.Errorf("error leaks the key: %s", msg)
	}
}

// Follows the remediation printed in the error literally and proves it works:
// the rejected hand-made file becomes acceptable and the verification command
// lists only the owner.
func TestDocumentedManualMigrationFixesRejectedKey(t *testing.T) {
	dir := broadReadableDir(t)
	p := filepath.Join(dir, "api_key")
	if err := os.WriteFile(p, []byte(testKeyText+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSavedKey(p); err == nil {
		t.Fatal("precondition: the hand-made file must be rejected first")
	}
	user := os.Getenv("USERNAME")
	if user == "" {
		t.Skip("USERNAME is not set")
	}
	if out, err := exec.Command("icacls", p, "/inheritance:r", "/grant:r", user+":(F)").CombinedOutput(); err != nil {
		t.Fatalf("documented icacls command failed: %v\n%s", err, out)
	}
	if got, err := readSavedKey(p); err != nil || got != testKeyText {
		t.Fatalf("file is still rejected after the documented fix: %v", err)
	}
	out, err := exec.Command("icacls", p).CombinedOutput()
	if err != nil {
		t.Fatalf("verification command failed: %v", err)
	}
	for _, banned := range []string{"Everyone", "BUILTIN\\Users", "Authenticated Users"} {
		if strings.Contains(string(out), banned) {
			t.Errorf("verification output still lists %s:\n%s", banned, out)
		}
	}
}

// Replacing an existing key keeps one valid, private file at all times: the
// new content appears, no temporary file is left behind, and the result still
// passes the private-file policy.
func TestWriteSecureFileReplacesExistingKeyAtomically(t *testing.T) {
	dir := t.TempDir()
	if err := writeSecureFile(dir, "api_key", []byte("sk-first-key-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSecureFile(dir, "api_key", []byte("sk-second-key-value\n"), 0o600); err != nil {
		t.Fatalf("replacing an existing key failed: %v", err)
	}
	got, err := readSavedKey(filepath.Join(dir, "api_key"))
	if err != nil || got != "sk-second-key-value" {
		t.Fatalf("replacement not visible or not private: %q %v", got, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "api_key" {
			t.Errorf("leftover file after replacement: %s", e.Name())
		}
	}
}

// If the target is held open by another reader, the replacement may fail, but
// the old key must never be lost: after the attempt exactly one valid key file
// exists, holding either the old or the new value.
func TestWriteSecureFileNeverLosesKeyWhileTargetIsOpen(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "api_key")
	if err := writeSecureFile(dir, "api_key", []byte("sk-first-key-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	werr := writeSecureFile(dir, "api_key", []byte("sk-second-key-value\n"), 0o600)
	_ = reader.Close()
	got, rerr := readSavedKey(target)
	if rerr != nil {
		t.Fatalf("key file unreadable after a replacement attempt (write error: %v): %v", werr, rerr)
	}
	if got != "sk-first-key-value" && got != "sk-second-key-value" {
		t.Fatalf("key content corrupted: %q", got)
	}
	t.Logf("replacement with an open reader: writeErr=%v finalValue=%s", werr, got)
}

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// When all primary key/config files are deleted successfully but stale temp
// cleanup fails afterwards, the error and CLI output must say precisely that
// keys were removed and stale temp files remain, and exit non-zero.
func TestResetConfigCleanupFailureAfterKeyDeletion(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("value"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stale := prepareFailingStaleTemp(t, dir, "api_key.tmp-12345")

	err := ResetConfig(dir)
	if err == nil {
		t.Fatal("expected ResetConfig to return an error when stale temp cleanup fails")
	}
	lower := strings.ToLower(err.Error())
	if !strings.Contains(lower, "removed") || !strings.Contains(lower, "remain") {
		t.Fatalf("error must state what was removed and what remains: %v", err)
	}
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		if _, serr := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(serr) {
			t.Fatalf("primary file %s must be deleted, stat err=%v", name, serr)
		}
	}
	if _, serr := os.Stat(stale); serr != nil {
		t.Fatalf("stale temp file should still exist after failed cleanup: %v", serr)
	}

	// CLI --reset path: exit code must stay non-zero and stderr must carry the
	// distinction between removed keys and remaining stale temporary files.
	dir2 := t.TempDir()
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		if err := os.WriteFile(filepath.Join(dir2, name), []byte("value"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stale2 := prepareFailingStaleTemp(t, dir2, "config.json.tmp-67890")
	var stdout, stderr bytes.Buffer
	code := runSetupWithOptions(setupOptions{
		Stdin:      strings.NewReader("y\n"),
		Stdout:     &stdout,
		Stderr:     &stderr,
		ConfigDir:  dir2,
		Args:       []string{"--reset"},
		IsTerminal: func() bool { return true },
	})
	if code == 0 {
		t.Fatalf("CLI --reset must exit non-zero on cleanup failure; stderr=%q", stderr.String())
	}
	stderrLower := strings.ToLower(stderr.String())
	if !strings.Contains(stderrLower, "removed") || !strings.Contains(stderrLower, "remain") {
		t.Fatalf("CLI stderr must state what was removed and what remains: %q", stderr.String())
	}
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		if _, serr := os.Stat(filepath.Join(dir2, name)); !os.IsNotExist(serr) {
			t.Fatalf("CLI reported removed but primary file %s still on disk (stat err=%v); stderr=%q", name, serr, stderr.String())
		}
	}
	if _, serr := os.Stat(stale2); serr != nil {
		t.Fatalf("CLI reported remaining stale temp but %s is not on disk: %v", stale2, serr)
	}
}

// When primary removal itself fails, ResetConfig must report primary files
// still on disk, preserve errors.Is(err, os.ErrPermission), and also surface
// any temp cleanup failure.
func TestResetConfigPrimaryRemovalFailureNotReportedAsDeleted(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("value"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = prepareFailingStaleTemp(t, dir, "api_key.tmp-54321")
	restrictFileDelete(t, dir, filepath.Join(dir, "config.json"))

	err := ResetConfig(dir)
	if err == nil {
		t.Fatal("expected error when primary removal fails")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("primary permission error must remain wrapped: %v", err)
	}
	lower := strings.ToLower(err.Error())
	if !strings.Contains(lower, "still on disk") && !strings.Contains(lower, "not removed") {
		t.Fatalf("error must explicitly state primary files were not removed / still on disk: %v", err)
	}
	// restrictFileDelete protects config.json on every OS (other files may also
	// fail on Unix directory chmod, or succeed on Windows). Verify from the
	// observable error text alone — without internal error types — that every
	// primary file is classified consistently with its on-disk state.
	if _, serr := os.Stat(filepath.Join(dir, "config.json")); serr != nil {
		t.Fatalf("protected config.json must still exist on disk: %v", serr)
	}
	failedPart, removedPart := splitResetReportLists(t, lower)
	failedList := parseNameList(failedPart)
	removedList := parseNameList(removedPart)
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		_, serr := os.Stat(filepath.Join(dir, name))
		onDisk := !os.IsNotExist(serr)
		inFailed := containsString(failedList, name)
		inRemoved := containsString(removedList, name)
		if onDisk != inFailed || onDisk == inRemoved || (inFailed == inRemoved) {
			t.Fatalf("report text mismatch for %s: onDisk=%v failedList=%v removedList=%v; msg=%v", name, onDisk, failedList, removedList, err)
		}
	}
}

// splitResetReportLists extracts the "not removed" list and the optional
// "removed primary files [...]" list from the reset error text.
func splitResetReportLists(t *testing.T, lowerMsg string) (failedPart, removedPart string) {
	t.Helper()
	_, afterMarker, ok := strings.Cut(lowerMsg, "not removed):")
	if !ok {
		t.Fatalf("error message lacks 'not removed)' failed-list section: %s", lowerMsg)
	}
	failedPart = afterMarker
	end := len(afterMarker)
	if i := strings.Index(afterMarker, ";"); i >= 0 && i < end {
		end = i
	}
	if i := strings.Index(afterMarker, ": "); i >= 0 && i < end {
		end = i
	}
	failedPart = afterMarker[:end]
	if start := strings.Index(lowerMsg, "removed primary files ["); start >= 0 {
		rest := lowerMsg[start+len("removed primary files ["):]
		if closeIdx := strings.Index(rest, "]"); closeIdx >= 0 {
			removedPart = rest[:closeIdx]
		}
	}
	return failedPart, removedPart
}

func parseNameList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// Symlinked configuration directories are rejected before any deletion or
// temp cleanup, and the CLI exits non-zero.
func TestResetConfigSymlinkRejectedByCLIWithoutDeletion(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "real-config")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		if err := os.WriteFile(filepath.Join(target, name), []byte("sentinel"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "link-config")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	_ = prepareFailingStaleTemp(t, target, "api_key.tmp-11111")

	var stdout, stderr bytes.Buffer
	code := runSetupWithOptions(setupOptions{
		Stdin:      strings.NewReader("y\n"),
		Stdout:     &stdout,
		Stderr:     &stderr,
		ConfigDir:  link,
		Args:       []string{"--reset"},
		IsTerminal: func() bool { return true },
	})
	if code == 0 {
		t.Fatalf("expected non-zero exit for symlinked config dir, stderr=%q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "no keys were deleted") {
		t.Fatalf("stderr must state no keys were deleted: %q", stderr.String())
	}
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		if _, serr := os.Stat(filepath.Join(target, name)); serr != nil {
			t.Fatalf("sentinel %s must be untouched: %v", name, serr)
		}
	}
}

func mustChtimesOld(t *testing.T, path string) {
	t.Helper()
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
}

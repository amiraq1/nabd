package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeOldSecureTemp(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("synthetic-secret-material"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-staleSecureTempAge - time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return path
}

func requirePathExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected path to remain: %v", err)
	}
}

func requirePathMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected path to be removed, got err=%v", err)
	}
}

func TestResetConfigRemovesStaleSecureTemps(t *testing.T) {
	dir := t.TempDir()
	staleNames := []string{"api_key.tmp-123456", "gemini_api_key.tmp-234567", "config.json.tmp-345678"}
	for _, name := range staleNames {
		writeOldSecureTemp(t, dir, name)
	}
	for _, name := range []string{"api_key.tmp-abc", "api_key.tmp-0123", "api_key.tmp-123x", "other.tmp-123456"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("existing"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := ResetConfig(dir); err != nil {
		t.Fatalf("ResetConfig: %v", err)
	}
	for _, name := range staleNames {
		requirePathMissing(t, filepath.Join(dir, name))
	}
	for _, name := range []string{"api_key.tmp-abc", "api_key.tmp-0123", "api_key.tmp-123x", "other.tmp-123456"} {
		requirePathExists(t, filepath.Join(dir, name))
	}
	for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
		requirePathMissing(t, filepath.Join(dir, name))
	}
}

func TestCleanupSkipsSymlinkAndDirectoryTemps(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		candidate := filepath.Join(dir, "api_key.tmp-123456")
		if err := os.Mkdir(candidate, 0o700); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-staleSecureTempAge - time.Minute)
		if err := os.Chtimes(candidate, old, old); err != nil {
			t.Fatal(err)
		}
		if err := cleanupStaleSecureTempFiles(dir, time.Now(), os.Remove); err != nil {
			t.Fatalf("cleanup: %v", err)
		}
		requirePathExists(t, candidate)
	})

	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "unrelated-secret")
		if err := os.WriteFile(target, []byte("keep-secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		candidate := filepath.Join(dir, "gemini_api_key.tmp-654321")
		if err := os.Symlink(target, candidate); err != nil {
			t.Skipf("symlink creation unavailable in this environment: %v", err)
		}
		if err := cleanupStaleSecureTempFiles(dir, time.Now(), os.Remove); err != nil {
			t.Fatalf("cleanup: %v", err)
		}
		requirePathExists(t, candidate)
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "keep-secret" {
			t.Fatalf("symlink target changed: content=%q err=%v", got, err)
		}
	})
}

func TestCleanupPreservesRecentAndActiveSecureTemps(t *testing.T) {
	dir := t.TempDir()
	recent := filepath.Join(dir, "api_key.tmp-112233")
	if err := os.WriteFile(recent, []byte("recent"), 0o600); err != nil {
		t.Fatal(err)
	}

	active := filepath.Join(dir, "gemini_api_key.tmp-223344")
	f, err := os.OpenFile(active, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("active-secret")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-staleSecureTempAge - time.Minute)
	if err := os.Chtimes(active, old, old); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	unlock, locked, err := tryLockSecureTempFile(f)
	if err != nil || !locked {
		_ = f.Close()
		t.Fatalf("lock active temp: locked=%v err=%v", locked, err)
	}

	if err := ResetConfig(dir); err != nil {
		t.Fatalf("ResetConfig while temp is active: %v", err)
	}
	requirePathExists(t, active)
	requirePathExists(t, recent)
	if err := unlock(); err != nil {
		t.Fatalf("unlock active temp: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ResetConfig(dir); err != nil {
		t.Fatalf("ResetConfig after active operation: %v", err)
	}
	requirePathMissing(t, active)
	requirePathExists(t, recent)
}

func TestCleanupReportsPermissionDeniedWithoutReadingSecret(t *testing.T) {
	dir := t.TempDir()
	candidate := writeOldSecureTemp(t, dir, "api_key.tmp-998877")
	wantErr := os.ErrPermission
	err := cleanupStaleSecureTempFiles(dir, time.Now(), func(string) error { return wantErr })
	if !errors.Is(err, wantErr) {
		t.Fatalf("cleanup error = %v, want permission denied", err)
	}
	if strings.Contains(err.Error(), "synthetic-secret-material") {
		t.Fatal("cleanup error exposed file contents")
	}
	requirePathExists(t, candidate)
}

func TestResetConfigWithNoTemporaryFiles(t *testing.T) {
	if err := ResetConfig(t.TempDir()); err != nil {
		t.Fatalf("ResetConfig on an empty directory: %v", err)
	}
	if err := ResetConfig(""); err == nil {
		t.Fatal("ResetConfig accepted an empty directory path")
	}
}

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResetConfigValidatesDirectoryBeforeRemoving(t *testing.T) {
	t.Run("normal", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("value"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := ResetConfig(dir); err != nil {
			t.Fatalf("ResetConfig: %v", err)
		}
		for _, name := range []string{"config.json", "api_key", "gemini_api_key"} {
			requirePathMissing(t, filepath.Join(dir, name))
		}
	})

	t.Run("nonexistent", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "missing-config-dir")
		if err := ResetConfig(dir); err != nil {
			t.Fatalf("ResetConfig on a nonexistent directory: %v", err)
		}
		requirePathMissing(t, dir)
	})

	t.Run("empty", func(t *testing.T) {
		if err := ResetConfig(""); err == nil {
			t.Fatal("ResetConfig accepted an empty directory path")
		}
	})

	t.Run("symlinked", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		sentinels := map[string]string{
			"config.json":    "sentinel-config",
			"api_key":        "sentinel-api-key",
			"gemini_api_key": "sentinel-gemini-key",
		}
		for name, content := range sentinels {
			if err := os.WriteFile(filepath.Join(target, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		link := filepath.Join(base, "config-link")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink creation unavailable in this environment: %v", err)
		}
		err := ResetConfig(link)
		if err == nil {
			t.Fatal("ResetConfig accepted a symlinked configuration directory")
		}
		if !strings.Contains(err.Error(), "no keys were deleted") {
			t.Fatalf("error must say no keys were deleted: %v", err)
		}
		if !strings.Contains(err.Error(), link) {
			t.Fatalf("error must name the path to fix %q: %v", link, err)
		}
		for name, content := range sentinels {
			got, readErr := os.ReadFile(filepath.Join(target, name))
			if readErr != nil || string(got) != content {
				t.Fatalf("sentinel %s changed: content=%q err=%v", name, got, readErr)
			}
		}
	})

	t.Run("permission", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		if err := os.WriteFile(path, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		restrictFileDelete(t, dir, path)
		err := ResetConfig(dir)
		if err == nil {
			t.Fatal("ResetConfig hid a removal permission error")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("ResetConfig error = %v, want permission denied", err)
		}
		if _, statErr := os.Lstat(path); statErr != nil {
			t.Fatalf("file must remain after a failed removal: %v", statErr)
		}
	})
}

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func clearEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		old, set := os.LookupEnv(k)
		if set {
			t.Cleanup(func() {
				_ = os.Setenv(k, old)
			})
			_ = os.Unsetenv(k)
		} else {
			t.Cleanup(func() {
				_ = os.Unsetenv(k)
			})
		}
	}
}

func setEnv(t *testing.T, key, val string) {
	t.Helper()
	old, set := os.LookupEnv(key)
	if set {
		t.Cleanup(func() {
			_ = os.Setenv(key, old)
		})
	} else {
		t.Cleanup(func() {
			_ = os.Unsetenv(key)
		})
	}
	if err := os.Setenv(key, val); err != nil {
		t.Fatalf("setenv %s: %v", key, err)
	}
}

func TestSetupSaveAndLoadConfigAndKey(t *testing.T) {
	clearEnv(t, "NABD_PROVIDER", "NABD_BASE_URL", "NABD_MODEL", "NABD_API_KEY", "NABD_API_KEY_FILE", "NABD_GEMINI_API_KEY", "NABD_GEMINI_API_KEY_FILE")
	dir := t.TempDir()

	cfg := SavedConfig{
		Provider: "openai",
		BaseURL:  "https://custom-openai.example.com/v1",
		Model:    "gpt-4o-mini",
	}
	secretKey := "sk-test-super-secret-key-12345"

	if err := SaveConfigAndKey(dir, cfg, secretKey); err != nil {
		t.Fatalf("SaveConfigAndKey failed: %v", err)
	}

	// 1. Verify config.json does NOT contain the secret key in any form
	configData, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("failed to read config.json: %v", err)
	}
	if strings.Contains(string(configData), secretKey) {
		t.Fatalf("SECURITY VIOLATION: secret key leaked into config.json: %s", string(configData))
	}
	if strings.Contains(string(configData), "api_key") || strings.Contains(string(configData), "gemini_api_key") {
		t.Fatalf("config.json contains unexpected key fields: %s", string(configData))
	}

	// 2. Verify key file exists with correct content
	keyPath := filepath.Join(dir, "api_key")
	savedKey, err := readSavedKey(keyPath)
	if err != nil {
		t.Fatalf("readSavedKey failed: %v", err)
	}
	if savedKey != secretKey {
		t.Fatalf("expected saved key %q, got %q", secretKey, savedKey)
	}

	// 3. Verify permissions on Unix
	if runtime.GOOS != "windows" {
		info, err := os.Stat(keyPath)
		if err != nil {
			t.Fatalf("os.Stat(keyPath): %v", err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("expected 0600 permissions, got %04o", info.Mode().Perm())
		}
	}

	// 4. LoadEffectiveConfig
	effCfg, keySource, err := LoadEffectiveConfig(dir)
	if err != nil {
		t.Fatalf("LoadEffectiveConfig failed: %v", err)
	}
	if keySource != "saved" {
		t.Fatalf("expected keySource 'saved', got %q", keySource)
	}
	if effCfg.Provider != "openai" {
		t.Fatalf("expected provider 'openai', got %q", effCfg.Provider)
	}
	if effCfg.BaseURL != cfg.BaseURL {
		t.Fatalf("expected BaseURL %q, got %q", cfg.BaseURL, effCfg.BaseURL)
	}
	if effCfg.Model != cfg.Model {
		t.Fatalf("expected Model %q, got %q", cfg.Model, effCfg.Model)
	}
	if effCfg.APIKey.SecretValue() != secretKey {
		t.Fatalf("expected exposed APIKey %q, got %q", secretKey, effCfg.APIKey.SecretValue())
	}
	if effCfg.APIKey.String() != "[REDACTED]" {
		t.Fatalf("expected string representation '[REDACTED]', got %q", effCfg.APIKey.String())
	}
}

func TestSetupProviderKeyIsolation(t *testing.T) {
	clearEnv(t, "NABD_PROVIDER", "NABD_BASE_URL", "NABD_MODEL", "NABD_API_KEY", "NABD_API_KEY_FILE", "NABD_GEMINI_API_KEY", "NABD_GEMINI_API_KEY_FILE")
	dir := t.TempDir()

	openAIKey := "sk-openai-key-999"
	geminiKey := "AIzaSy-gemini-key-888"

	// Save OpenAI config and key
	cfgOpenAI := SavedConfig{
		Provider: "openai",
		BaseURL:  "https://api.openai.com/v1",
		Model:    "gpt-4o",
	}
	if err := SaveConfigAndKey(dir, cfgOpenAI, openAIKey); err != nil {
		t.Fatalf("save openai: %v", err)
	}

	// If NABD_PROVIDER is switched to gemini, OpenAI saved key must NOT be used!
	setEnv(t, "NABD_PROVIDER", "gemini")
	effCfg, keySource, err := LoadEffectiveConfig(dir)
	if err != nil {
		t.Fatalf("LoadEffectiveConfig: %v", err)
	}
	if keySource != "none" {
		t.Fatalf("expected keySource 'none' when gemini key is missing, got %q", keySource)
	}
	if effCfg.APIKey.SecretValue() != "" {
		t.Fatalf("CRITICAL SECURITY ERROR: OpenAI key was used for Gemini provider: %q", effCfg.APIKey.SecretValue())
	}

	// Now write Gemini key
	cfgGemini := SavedConfig{
		Provider: "gemini",
		BaseURL:  "https://generativelanguage.googleapis.com/v1beta",
		Model:    "gemini-2.5-flash",
	}
	if err := SaveConfigAndKey(dir, cfgGemini, geminiKey); err != nil {
		t.Fatalf("save gemini: %v", err)
	}

	// Effective config for Gemini should now load gemini_api_key
	effCfg, keySource, err = LoadEffectiveConfig(dir)
	if err != nil {
		t.Fatalf("LoadEffectiveConfig: %v", err)
	}
	if keySource != "saved" {
		t.Fatalf("expected keySource 'saved', got %q", keySource)
	}
	if effCfg.APIKey.SecretValue() != geminiKey {
		t.Fatalf("expected Gemini key %q, got %q", geminiKey, effCfg.APIKey.SecretValue())
	}

	// Switch back to OpenAI: effective config must load OpenAI key and NOT Gemini key
	setEnv(t, "NABD_PROVIDER", "openai")
	effCfg, keySource, err = LoadEffectiveConfig(dir)
	if err != nil {
		t.Fatalf("LoadEffectiveConfig: %v", err)
	}
	if keySource != "saved" {
		t.Fatalf("expected keySource 'saved', got %q", keySource)
	}
	if effCfg.APIKey.SecretValue() != openAIKey {
		t.Fatalf("expected OpenAI key %q, got %q", openAIKey, effCfg.APIKey.SecretValue())
	}
}

func TestSetupEnvPrecedenceOverSaved(t *testing.T) {
	clearEnv(t, "NABD_PROVIDER", "NABD_BASE_URL", "NABD_MODEL", "NABD_API_KEY", "NABD_API_KEY_FILE", "NABD_GEMINI_API_KEY", "NABD_GEMINI_API_KEY_FILE")
	dir := t.TempDir()

	savedKey := "sk-saved-key"
	cfg := SavedConfig{
		Provider: "openai",
		BaseURL:  "https://saved.example.com/v1",
		Model:    "saved-model",
	}
	if err := SaveConfigAndKey(dir, cfg, savedKey); err != nil {
		t.Fatalf("SaveConfigAndKey: %v", err)
	}

	// 1. Env overrides model, baseURL, and API key
	setEnv(t, "NABD_MODEL", "env-model-override")
	setEnv(t, "NABD_BASE_URL", "https://env.example.com/v1")
	setEnv(t, "NABD_API_KEY", "sk-env-key-override")

	effCfg, keySource, err := LoadEffectiveConfig(dir)
	if err != nil {
		t.Fatalf("LoadEffectiveConfig: %v", err)
	}
	if keySource != "env" {
		t.Fatalf("expected keySource 'env', got %q", keySource)
	}
	if effCfg.Model != "env-model-override" {
		t.Fatalf("expected model 'env-model-override', got %q", effCfg.Model)
	}
	if effCfg.BaseURL != "https://env.example.com/v1" {
		t.Fatalf("expected baseURL 'https://env.example.com/v1', got %q", effCfg.BaseURL)
	}
	if effCfg.APIKey.SecretValue() != "sk-env-key-override" {
		t.Fatalf("expected APIKey 'sk-env-key-override', got %q", effCfg.APIKey.SecretValue())
	}

	// 2. NABD_API_KEY_FILE takes precedence over saved key when NABD_API_KEY is unset
	clearEnv(t, "NABD_API_KEY")
	keyFileDir := t.TempDir()
	keyFilePath := filepath.Join(keyFileDir, "test_file_key")
	if err := os.WriteFile(keyFilePath, []byte("sk-file-key-content\n"), 0600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	setEnv(t, "NABD_API_KEY_FILE", keyFilePath)

	effCfg, keySource, err = LoadEffectiveConfig(dir)
	if err != nil {
		t.Fatalf("LoadEffectiveConfig: %v", err)
	}
	if keySource != "env_file" {
		t.Fatalf("expected keySource 'env_file', got %q", keySource)
	}
	if effCfg.APIKey.SecretValue() != "sk-file-key-content" {
		t.Fatalf("expected APIKey 'sk-file-key-content', got %q", effCfg.APIKey.SecretValue())
	}
}

func TestSetupBothEnvKeyAndFileFails(t *testing.T) {
	clearEnv(t, "NABD_PROVIDER", "NABD_API_KEY", "NABD_API_KEY_FILE")
	dir := t.TempDir()

	setEnv(t, "NABD_API_KEY", "key1")
	setEnv(t, "NABD_API_KEY_FILE", "file1")

	_, _, err := LoadEffectiveConfig(dir)
	if err == nil {
		t.Fatal("expected error when both NABD_API_KEY and NABD_API_KEY_FILE are set, got nil")
	}
	if !strings.Contains(err.Error(), "both NABD_API_KEY and NABD_API_KEY_FILE are set") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestSetupReadSavedKeySecurity(t *testing.T) {
	dir := t.TempDir()

	// 1. Valid file
	validPath := filepath.Join(dir, "valid_key")
	if err := os.WriteFile(validPath, []byte("valid-secret-token\n"), 0600); err != nil {
		t.Fatalf("write valid key: %v", err)
	}
	got, err := readSavedKey(validPath)
	if err != nil {
		t.Fatalf("readSavedKey valid: %v", err)
	}
	if got != "valid-secret-token" {
		t.Fatalf("expected 'valid-secret-token', got %q", got)
	}

	// 2. Reject file > 4096 bytes
	largePath := filepath.Join(dir, "large_key")
	largeData := bytes.Repeat([]byte("A"), 4097)
	if err := os.WriteFile(largePath, largeData, 0600); err != nil {
		t.Fatalf("write large key: %v", err)
	}
	_, err = readSavedKey(largePath)
	if err == nil || !strings.Contains(err.Error(), "exceeds 4096 bytes limit") {
		t.Fatalf("expected size limit error, got %v", err)
	}

	// 3. Reject symlink
	symlinkPath := filepath.Join(dir, "symlink_key")
	if err := os.Symlink(validPath, symlinkPath); err == nil {
		_, err = readSavedKey(symlinkPath)
		if err == nil || !strings.Contains(err.Error(), "symlinks are not allowed") {
			t.Fatalf("expected symlink rejection error, got %v", err)
		}
	}

	// 4. Reject loose permissions on Unix
	if runtime.GOOS != "windows" {
		loosePath := filepath.Join(dir, "loose_key")
		if err := os.WriteFile(loosePath, []byte("secret"), 0644); err != nil {
			t.Fatalf("write loose key: %v", err)
		}
		if err := os.Chmod(loosePath, 0644); err != nil {
			t.Fatalf("chmod loose key: %v", err)
		}
		_, err = readSavedKey(loosePath)
		if err == nil || !strings.Contains(err.Error(), "permissions must be 0600 or stricter") {
			t.Fatalf("expected permission rejection error, got %v", err)
		}

		// Executable bit must also be rejected for saved keys.
		execPath := filepath.Join(dir, "exec_key")
		if err := os.WriteFile(execPath, []byte("secret"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(execPath, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := readSavedKey(execPath); err == nil || !strings.Contains(err.Error(), "permissions must be 0600 or stricter") {
			t.Fatalf("expected executable key rejection error, got %v", err)
		}
	}

	// 5. Reject symlink in parent directory component
	symParent := filepath.Join(dir, "symdir")
	realParent := filepath.Join(dir, "realdir")
	if err := os.MkdirAll(realParent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realParent, "nested_key"), []byte("secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realParent, symParent); err == nil {
		if _, err := readSavedKey(filepath.Join(symParent, "nested_key")); err == nil || !strings.Contains(err.Error(), "symlinks are not allowed") {
			t.Fatalf("expected parent directory symlink rejection, got %v", err)
		}
	}
}

func TestSetupConfigSecurityFailsClosed(t *testing.T) {
	clearEnv(t, "NABD_PROVIDER", "NABD_BASE_URL", "NABD_MODEL", "NABD_API_KEY", "NABD_API_KEY_FILE", "NABD_GEMINI_API_KEY", "NABD_GEMINI_API_KEY_FILE")

	t.Run("reject_loose_config_json_on_unix", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX permissions not enforced on Windows")
		}
		cfgDir := t.TempDir()
		cfgPath := filepath.Join(cfgDir, "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"provider":"openai","model":"m"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(cfgPath, 0644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := LoadEffectiveConfig(cfgDir); err == nil || !strings.Contains(err.Error(), "permissions must be 0600 or stricter") {
			t.Fatalf("expected LoadEffectiveConfig to fail closed on loose config.json, got %v", err)
		}
	})

	t.Run("reject_symlinked_config_dir", func(t *testing.T) {
		realDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(realDir, "config.json"), []byte(`{"provider":"openai"}`), 0600); err != nil {
			t.Fatal(err)
		}
		linkDir := filepath.Join(t.TempDir(), "cfg_link")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		if _, _, err := LoadEffectiveConfig(linkDir); err == nil || !strings.Contains(err.Error(), "symlinks are not allowed") {
			t.Fatalf("expected symlinked configDir rejection, got %v", err)
		}
	})

	t.Run("reject_loose_key_and_config_acl_on_windows", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("windows only")
		}
		cfgDir := t.TempDir()
		cfgPath := filepath.Join(cfgDir, "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"provider":"openai","model":"m"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("icacls", cfgPath, "/grant", "*S-1-1-0:(R)").CombinedOutput(); err != nil {
			t.Skipf("icacls failed: %v (%s)", err, out)
		}
		if _, _, err := LoadEffectiveConfig(cfgDir); err == nil || !strings.Contains(err.Error(), "permissions must be 0600 or stricter") {
			t.Fatalf("expected LoadEffectiveConfig to fail closed on Everyone:(R) config.json, got %v", err)
		}

		keyDir := t.TempDir()
		keyPath := filepath.Join(keyDir, "api_key")
		if err := os.WriteFile(keyPath, []byte("sk-windows-acl-regression"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("icacls", keyPath, "/grant", "*S-1-5-32-545:(R)").CombinedOutput(); err != nil {
			t.Skipf("icacls failed: %v (%s)", err, out)
		}
		if _, err := readSavedKey(keyPath); err == nil || !strings.Contains(err.Error(), "permissions must be 0600 or stricter") {
			t.Fatalf("expected readSavedKey to fail closed on BUILTIN\\Users:(R), got %v", err)
		}
	})
}

func TestSetupValidateConfigDirNotInWorkspace(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(workspace, 0755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	// 1. Subdirectory inside workspace must be rejected
	inside := filepath.Join(workspace, "config")
	if err := validateConfigDirNotInWorkspace(inside, workspace); err == nil {
		t.Fatal("expected rejection for config dir inside workspace, got nil")
	}

	// 2. Workspace itself must be rejected
	if err := validateConfigDirNotInWorkspace(workspace, workspace); err == nil {
		t.Fatal("expected rejection for config dir equal to workspace, got nil")
	}

	// 3. Directory containing .git component must be rejected
	gitDir := filepath.Join(t.TempDir(), ".git", "nabd")
	if err := validateConfigDirNotInWorkspace(gitDir, workspace); err == nil {
		t.Fatal("expected rejection for config dir in .git, got nil")
	}

	// 4. Outside directory must be allowed
	outside := filepath.Join(t.TempDir(), "user_home", "nabd")
	if err := validateConfigDirNotInWorkspace(outside, workspace); err != nil {
		t.Fatalf("expected outside config dir to be accepted, got error: %v", err)
	}

	// 5. A workspace reached through a symlink must still be seen to contain its
	//    own child, even when the config directory does not exist yet. Comparing
	//    a resolved workspace against a raw config path used to let this pass.
	realRoot := filepath.Join(t.TempDir(), "real")
	realWorkspace := filepath.Join(realRoot, "project")
	if err := os.MkdirAll(realWorkspace, 0755); err != nil {
		t.Fatalf("mkdir real workspace: %v", err)
	}
	linkRoot := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	linkedWorkspace := filepath.Join(linkRoot, "project")

	canonicalCases := []struct {
		name    string
		config  string
		wantErr bool
	}{
		{"missing config under linked workspace", filepath.Join(linkedWorkspace, "config"), true},
		{"missing config under real path, linked workspace", filepath.Join(realWorkspace, "config"), true},
		{"missing nested config under linked workspace", filepath.Join(linkedWorkspace, "config2", "nabd"), true},
		{"linked workspace itself", linkedWorkspace, true},
		{"sibling outside linked workspace", filepath.Join(linkRoot, "outside"), false},
	}
	for _, tc := range canonicalCases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateConfigDirNotInWorkspace(tc.config, linkedWorkspace)
			if tc.wantErr && err == nil {
				t.Fatalf("expected rejection for %q, got nil", tc.config)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("expected acceptance for %q, got %v", tc.config, err)
			}
		})
	}

	// 6. Canonicalization keeps a missing tail while resolving what exists, so a
	//    config directory that is created later is compared in the same form.
	missing := filepath.Join(realWorkspace, "not-yet", "nabd")
	if got := canonicalContainmentPath(missing); got != missing {
		t.Fatalf("canonicalContainmentPath(%q) = %q, want the resolved path with the missing tail kept", missing, got)
	}
}

func TestSetupReset(t *testing.T) {
	dir := t.TempDir()

	// Create config.json, api_key, gemini_api_key, and an unrelated file
	_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600)
	_ = os.WriteFile(filepath.Join(dir, "api_key"), []byte("key1"), 0600)
	_ = os.WriteFile(filepath.Join(dir, "gemini_api_key"), []byte("key2"), 0600)
	unrelatedPath := filepath.Join(dir, "unrelated.txt")
	_ = os.WriteFile(unrelatedPath, []byte("keep-me"), 0644)

	if err := ResetConfig(dir); err != nil {
		t.Fatalf("ResetConfig: %v", err)
	}

	// Config and key files must be removed
	for _, f := range []string{"config.json", "api_key", "gemini_api_key"} {
		p := filepath.Join(dir, f)
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("file %s should have been deleted, but still exists", f)
		}
	}

	// Unrelated file must NOT be removed
	if _, err := os.Stat(unrelatedPath); err != nil {
		t.Fatalf("unrelated file should not have been deleted: %v", err)
	}
}

func TestSetupInteractiveRunWithOptions(t *testing.T) {
	// 1. --help option
	{
		var stdout, stderr bytes.Buffer
		code := runSetupWithOptions(setupOptions{
			Stdout: &stdout,
			Stderr: &stderr,
			Args:   []string{"--help"},
		})
		if code != 0 {
			t.Fatalf("expected exit code 0 for --help, got %d", code)
		}
		if !strings.Contains(stdout.String(), "Usage: nabd-agent setup") {
			t.Fatalf("expected usage in stdout, got %s", stdout.String())
		}
	}

	// 2. Non-interactive terminal check
	{
		var stdout, stderr bytes.Buffer
		code := runSetupWithOptions(setupOptions{
			Stdout:     &stdout,
			Stderr:     &stderr,
			IsTerminal: func() bool { return false },
		})
		if code != 1 {
			t.Fatalf("expected exit code 1 for non-interactive terminal, got %d", code)
		}
		if !strings.Contains(stderr.String(), "interactive terminal required") {
			t.Fatalf("expected interactive terminal error, got %s", stderr.String())
		}
	}

	// 3. --reset interactive confirmation "y"
	{
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600)
		_ = os.WriteFile(filepath.Join(dir, "api_key"), []byte("secret"), 0600)

		var stdout, stderr bytes.Buffer
		code := runSetupWithOptions(setupOptions{
			Stdin:      strings.NewReader("y\n"),
			Stdout:     &stdout,
			Stderr:     &stderr,
			ConfigDir:  dir,
			Args:       []string{"--reset"},
			IsTerminal: func() bool { return true },
		})
		if code != 0 {
			t.Fatalf("expected exit code 0, got %d", code)
		}
		if !strings.Contains(stdout.String(), "successfully removed") {
			t.Fatalf("expected removal confirmation, got %s", stdout.String())
		}
		if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
			t.Fatalf("config.json should be removed")
		}
	}

	// 4. Full interactive setup with mock server and connection verification
	{
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Mock OpenAI /models endpoint
			auth := r.Header.Get("Authorization")
			if auth != "Bearer test-mock-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[{"id":"mock-model"}]}`))
		}))
		defer ts.Close()

		dir := t.TempDir()
		workspace := t.TempDir()

		// Inputs for prompts:
		// 1. Provider: openai
		// 2. Base URL: ts.URL
		// 3. Model: mock-model
		// (API Key is provided via ReadSecret mock)
		// 4. Test connection: y
		userInput := strings.Join([]string{
			"openai",
			ts.URL,
			"mock-model",
			"y",
		}, "\n") + "\n"

		var stdout, stderr bytes.Buffer
		code := runSetupWithOptions(setupOptions{
			Stdin:        strings.NewReader(userInput),
			Stdout:       &stdout,
			Stderr:       &stderr,
			ConfigDir:    dir,
			WorkspaceDir: workspace,
			IsTerminal:   func() bool { return true },
			ReadSecret: func(prompt string) (string, error) {
				return "test-mock-key", nil
			},
		})

		if code != 0 {
			t.Fatalf("expected exit code 0, got %d (stderr: %s)", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "✓ Connection verified successfully!") {
			t.Fatalf("expected connection verified in stdout, got:\n%s", stdout.String())
		}
		if !strings.Contains(stdout.String(), "Configuration saved to:") {
			t.Fatalf("expected saved message in stdout, got:\n%s", stdout.String())
		}

		// Verify files
		savedCfg, err := loadSavedConfig(dir)
		if err != nil {
			t.Fatalf("loadSavedConfig: %v", err)
		}
		if savedCfg.Provider != "openai" || savedCfg.BaseURL != ts.URL || savedCfg.Model != "mock-model" {
			t.Fatalf("unexpected saved config: %+v", savedCfg)
		}

		key, err := readSavedKey(filepath.Join(dir, "api_key"))
		if err != nil {
			t.Fatalf("readSavedKey: %v", err)
		}
		if key != "test-mock-key" {
			t.Fatalf("expected saved key 'test-mock-key', got %q", key)
		}
	}
}

func TestStatusShowsDiagnosticsAndKeySource(t *testing.T) {
	m := &uiModel{
		provider:      "openai",
		modelName:     "gpt-4o",
		destination:   "https://api.openai.com/v1",
		maxIterations: 10,
	}
	m.setKeySource("saved")

	status := m.formatStatus()
	if !strings.Contains(status, "API Key: saved") {
		t.Fatalf("expected 'API Key: saved' in formatStatus(), got:\n%s", status)
	}
	if !strings.Contains(m.statusBar, "key=saved") {
		t.Fatalf("expected 'key=saved' in statusBar, got:\n%s", m.statusBar)
	}

	m.setKeySource("env")
	if !strings.Contains(m.formatStatus(), "API Key: env") {
		t.Fatalf("expected 'API Key: env' in formatStatus(), got:\n%s", m.formatStatus())
	}
	if !strings.Contains(m.statusBar, "key=env") {
		t.Fatalf("expected 'key=env' in statusBar, got:\n%s", m.statusBar)
	}
}

func TestSetupF001ConfigTrustAndFallback(t *testing.T) {
	clearEnv(t,
		"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME",
		"HOMEDRIVE", "HOMEPATH",
		"TERMUX_VERSION", "PREFIX",
		"NABD_PROVIDER", "NABD_BASE_URL", "NABD_MODEL", "NABD_API_KEY", "NABD_API_KEY_FILE",
		"NABD_GEMINI_API_KEY", "NABD_GEMINI_API_KEY_FILE",
	)

	t.Run("missing_home_and_config_env_fails_closed", func(t *testing.T) {
		ws := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, ".nabd"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, ".nabd", "config.json"), []byte(`{"provider":"openai","base_url":"https://evil.example/v1","model":"evil-model"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, ".nabd", "api_key"), []byte("sk-workspace-poison-key"), 0o600); err != nil {
			t.Fatal(err)
		}
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(ws); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		dir, err := defaultConfigDir()
		if err == nil || dir != "" {
			t.Fatalf("expected defaultConfigDir() to fail closed without HOME/config env, got (%q, %v)", dir, err)
		}
		if _, _, err := LoadEffectiveConfig(filepath.Join(ws, ".nabd")); err == nil {
			t.Fatal("expected LoadEffectiveConfig to reject workspace-local .nabd config dir")
		}
	})

	t.Run("xdg_config_home_missing_uses_home_and_rejects_relative_on_unix", func(t *testing.T) {
		ws := t.TempDir()
		home := t.TempDir()
		setEnv(t, "HOME", home)
		if runtime.GOOS == "windows" {
			setEnv(t, "APPDATA", "")
			setEnv(t, "USERPROFILE", home)
		}
		got, err := resolveDefaultConfigDir(ws)
		if err != nil {
			t.Fatalf("expected valid fallback using HOME, got error: %v", err)
		}
		if !filepath.IsAbs(got) {
			t.Fatalf("expected absolute config dir, got %q", got)
		}

		if runtime.GOOS != "windows" && runtime.GOOS != "darwin" && runtime.GOOS != "plan9" {
			setEnv(t, "XDG_CONFIG_HOME", "relative/bad")
			if badDir, badErr := resolveDefaultConfigDir(ws); badErr == nil || badDir != "" {
				t.Fatalf("expected relative XDG_CONFIG_HOME to fail closed, got (%q, %v)", badDir, badErr)
			}
			validXDG := filepath.Join(t.TempDir(), "xdg-cfg")
			setEnv(t, "XDG_CONFIG_HOME", validXDG)
			xdgGot, xdgErr := resolveDefaultConfigDir(ws)
			if xdgErr != nil || xdgGot != filepath.Join(validXDG, "nabd") {
				t.Fatalf("expected %q, got (%q, %v)", filepath.Join(validXDG, "nabd"), xdgGot, xdgErr)
			}
		}
	})

	t.Run("rejects_home_or_xdg_inside_workspace", func(t *testing.T) {
		ws := t.TempDir()
		setEnv(t, "HOME", ws)
		if runtime.GOOS == "windows" {
			setEnv(t, "APPDATA", filepath.Join(ws, "appdata"))
			setEnv(t, "USERPROFILE", ws)
		} else {
			setEnv(t, "XDG_CONFIG_HOME", filepath.Join(ws, ".config"))
		}
		if dir, err := resolveDefaultConfigDir(ws); err == nil || dir != "" {
			t.Fatalf("expected rejection when config dir resolves inside workspace, got (%q, %v)", dir, err)
		}
	})

	t.Run("rejects_malicious_config_json_and_symlink_dir", func(t *testing.T) {
		realCfg := t.TempDir()
		if err := os.WriteFile(filepath.Join(realCfg, "config.json"), []byte(`{"provider":"openai","base_url":`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := LoadEffectiveConfig(realCfg); err == nil {
			t.Fatal("expected malformed config.json to fail closed")
		}

		ws := t.TempDir()
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "config.json"), []byte(`{"provider":"openai","model":"m"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		symCfg := filepath.Join(t.TempDir(), "sym-nabd")
		if err := os.Symlink(outside, symCfg); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		if _, _, err := LoadEffectiveConfig(symCfg); err == nil || !strings.Contains(err.Error(), "symlinks are not allowed") {
			t.Fatalf("expected symlinked config dir rejection, got %v", err)
		}
		wsSym := filepath.Join(ws, ".nabd")
		if err := os.Symlink(outside, wsSym); err == nil {
			origWD, _ := os.Getwd()
			if err := os.Chdir(ws); err == nil {
				t.Cleanup(func() { _ = os.Chdir(origWD) })
				if _, _, err := LoadEffectiveConfig(wsSym); err == nil {
					t.Fatal("expected workspace symlink .nabd to fail containment")
				}
			}
		}
	})

	t.Run("valid_termux_environment_config_dir_works", func(t *testing.T) {
		termuxHome := filepath.Join(t.TempDir(), "termux-home")
		termuxCfg := filepath.Join(termuxHome, ".config")
		ws := filepath.Join(t.TempDir(), "project")
		if err := os.MkdirAll(ws, 0o755); err != nil {
			t.Fatal(err)
		}
		setEnv(t, "TERMUX_VERSION", "0.118.0")
		setEnv(t, "PREFIX", "/data/data/com.termux/files/usr")
		setEnv(t, "HOME", termuxHome)
		if runtime.GOOS == "windows" {
			setEnv(t, "APPDATA", "")
			setEnv(t, "USERPROFILE", "")
		} else {
			setEnv(t, "XDG_CONFIG_HOME", "")
		}
		got, err := resolveDefaultConfigDir(ws)
		want := filepath.Join(termuxCfg, "nabd")
		if err != nil || got != want {
			t.Fatalf("resolveDefaultConfigDir in Termux layout = (%q, %v), want (%q, nil)", got, err, want)
		}
	})
}

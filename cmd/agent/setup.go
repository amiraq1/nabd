package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/amiraq1/nabd/internal/llm"
	"github.com/amiraq1/nabd/internal/safefs"
	"golang.org/x/term"
)

const maxKeyFileSize = 4096

// SavedConfig stores non-secret provider and model settings.
// API keys are strictly stored in separate, permissions-restricted files.
type SavedConfig struct {
	Provider string `json:"provider,omitempty"`
	BaseURL  string `json:"base_url,omitempty"`
	Model    string `json:"model,omitempty"`
}

// defaultConfigDir returns the standard configuration directory for NabdCoder.
// It fails closed when a trusted, non-workspace directory cannot be determined.
func defaultConfigDir() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolving working directory: %w", err)
	}
	return resolveDefaultConfigDir(cwd)
}

func resolveDefaultConfigDir(workspaceDir string) (string, error) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" && runtime.GOOS != "plan9" {
		if xdg, set := os.LookupEnv("XDG_CONFIG_HOME"); set && xdg != "" {
			if strings.TrimSpace(xdg) == "" || !filepath.IsAbs(xdg) {
				return "", fmt.Errorf("invalid XDG_CONFIG_HOME %q: must be an absolute path", xdg)
			}
		}
	}

	configDir, err := os.UserConfigDir()
	var candidate string
	if err != nil || strings.TrimSpace(configDir) == "" {
		home := os.Getenv("HOME")
		if home == "" {
			home = os.Getenv("USERPROFILE")
		}
		if strings.TrimSpace(home) == "" {
			return "", errors.New("cannot determine trusted configuration directory: HOME, USERPROFILE, and user config dir are unset")
		}
		if !filepath.IsAbs(home) {
			return "", fmt.Errorf("invalid home directory %q: must be an absolute path", home)
		}
		candidate = filepath.Join(home, ".config", "nabd")
	} else {
		if !filepath.IsAbs(configDir) {
			return "", fmt.Errorf("invalid user configuration directory %q: must be an absolute path", configDir)
		}
		candidate = filepath.Join(configDir, "nabd")
	}

	if err := validateConfigDirNotInWorkspace(candidate, workspaceDir); err != nil {
		return "", err
	}
	return candidate, nil
}

// validateConfigDirNotInWorkspace verifies that the configuration directory
// is not located inside the current project workspace or a .git repository.
func validateConfigDirNotInWorkspace(configDir string, workspaceDir string) error {
	if configDir == "" {
		return errors.New("config directory cannot be empty")
	}

	absConfig, err := filepath.Abs(filepath.Clean(configDir))
	if err != nil {
		return fmt.Errorf("resolving config directory: %w", err)
	}

	// Reject paths containing a .git component
	if hasDotGitComponent(absConfig) {
		return fmt.Errorf("insecure config location: config directory cannot reside inside a .git folder: %s", configDir)
	}

	if workspaceDir == "" {
		return nil
	}

	absWorkspace, err := filepath.Abs(filepath.Clean(workspaceDir))
	if err != nil {
		return fmt.Errorf("resolving workspace directory: %w", err)
	}

	// Put both sides in the same form before comparing. EvalSymlinks fails on a
	// config directory that does not exist yet, which is the common case (this
	// check runs before the directory is created), so the config path used to
	// stay raw while the workspace was resolved. On Windows that made a short
	// 8.3 (%TEMP% as C:\Users\RUNNER~1\...) or symlinked workspace compare
	// unequal to its own child, and the containment check silently passed.
	absConfig = canonicalContainmentPath(absConfig)
	absWorkspace = canonicalContainmentPath(absWorkspace)

	// A symlinked config path can point into a .git directory that the raw path
	// does not mention, so apply the .git rule to the canonical form too.
	if hasDotGitComponent(absConfig) {
		return fmt.Errorf("insecure config location: config directory cannot reside inside a .git folder: %s", configDir)
	}

	c1 := absConfig
	w1 := absWorkspace
	if runtime.GOOS == "windows" {
		c1 = strings.ToLower(c1)
		w1 = strings.ToLower(w1)
	}

	if c1 == w1 {
		return fmt.Errorf("insecure config location: config directory %q cannot reside inside workspace %q", configDir, workspaceDir)
	}

	rel, err := filepath.Rel(w1, c1)
	if err == nil && !strings.HasPrefix(rel, "..") && rel != "." {
		return fmt.Errorf("insecure config location: config directory %q cannot reside inside workspace %q", configDir, workspaceDir)
	}

	return nil
}

// hasDotGitComponent reports whether p has a .git path component.
func hasDotGitComponent(p string) bool {
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

// canonicalContainmentPath resolves symlinks and Windows 8.3 short-name
// components in p. Containment checks run before the config directory exists,
// so when p itself cannot be resolved the longest existing ancestor is resolved
// and the missing tail is re-appended unchanged. Both sides of a containment
// comparison therefore always come back in the same canonical form.
func canonicalContainmentPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	tail := ""
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = filepath.Join(filepath.Base(cur), tail)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(resolved, tail)
		}
	}
}

// readSavedKey reads and validates an API key file with component-wise O_NOFOLLOW,
// owner, strict 0600 (non-executable), and bounded read checks.
func readSavedKey(path string) (string, error) {
	data, _, err := safefs.ReadFileNoFollow(path, safefs.OpenPolicy{
		MaxBytes:          maxKeyFileSize,
		RequireOwner:      true,
		StrictPrivateMode: true,
		RejectExecutable:  true,
	})
	if err != nil {
		switch {
		case errors.Is(err, safefs.ErrSymlink):
			return "", fmt.Errorf("insecure key file: symlinks are not allowed: %s", path)
		case errors.Is(err, safefs.ErrNotRegularFile), errors.Is(err, safefs.ErrNotDirectory):
			return "", fmt.Errorf("insecure key file: not a regular file: %s", path)
		case errors.Is(err, safefs.ErrTooLarge):
			return "", fmt.Errorf("insecure key file: file size exceeds %d bytes limit: %s", maxKeyFileSize, path)
		case errors.Is(err, safefs.ErrPermission):
			return "", fmt.Errorf("insecure key file permissions for %s; permissions must be 0600 or stricter (%w)\nTo fix: %s", path, err, safefs.PermissionHint(path))
		case errors.Is(err, safefs.ErrOwner):
			return "", fmt.Errorf("insecure key file owner for %s: %w\nTo fix: %s", path, err, safefs.PermissionHint(path))
		default:
			return "", err
		}
	}
	return strings.TrimSpace(string(data)), nil
}

// writeSecureFile writes data to a temporary file, sets permissions, syncs to disk,
// and atomically renames it to filename in dir.
func writeSecureFile(dir, filename string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("creating directory %s: %w", dir, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0700); err != nil {
			return fmt.Errorf("securing directory %s: %w", dir, err)
		}
	}

	targetPath := filepath.Join(dir, filename)
	tmpFile, err := os.CreateTemp(dir, filename+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating temp file in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	// Hold an exclusive lock on the temp file's own handle while it exists so a
	// concurrent stale-file cleanup cannot remove an active setup operation's
	// temp file. Closing the handle (or renaming it away) releases the lock.
	_, locked, lockErr := tryLockSecureTempFile(tmpFile)
	if lockErr != nil || !locked {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		if lockErr != nil {
			return fmt.Errorf("locking temporary file for %s: %w", filename, lockErr)
		}
		return fmt.Errorf("locking temporary file for %s: file is already locked", filename)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(perm); err != nil {
		return fmt.Errorf("setting permissions on %s: %w", tmpPath, err)
	}
	// Windows ignores POSIX mode bits; restrict the NTFS ACL so the file
	// passes the same private-file check applied when it is read back.
	if err := safefs.HardenPrivateFile(tmpPath); err != nil {
		return fmt.Errorf("restricting access to %s: %w", tmpPath, err)
	}

	if _, err := tmpFile.Write(data); err != nil {
		return fmt.Errorf("writing to %s: %w", tmpPath, err)
	}

	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("syncing %s: %w", tmpPath, err)
	}

	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", tmpPath, err)
	}

	if info, err := os.Lstat(targetPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlink %s", targetPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspecting %s: %w", targetPath, err)
	}

	// os.Rename replaces an existing target atomically (MoveFileEx with
	// MOVEFILE_REPLACE_EXISTING on Windows). The target is never deleted to
	// force a replacement: on failure the old file keeps its content and the
	// deferred cleanup removes the staged temp file.
	if err := renameSecureTempFile(tmpPath, targetPath); err != nil {
		return fmt.Errorf("renaming %s to %s: %w", tmpPath, targetPath, err)
	}

	cleanup = false
	return nil
}

// keyFilenameForProvider returns the designated secret filename for a provider.
func keyFilenameForProvider(provider string) string {
	if strings.ToLower(provider) == llm.ProviderGemini {
		return "gemini_api_key"
	}
	return "api_key"
}

// SaveConfigAndKey persists the non-secret configuration and API key into configDir.
// The key file is written first with 0600 permissions; config.json is written only
// after the key is successfully persisted.
func SaveConfigAndKey(configDir string, cfg SavedConfig, apiKey string) error {
	keyFilename := keyFilenameForProvider(cfg.Provider)

	if apiKey != "" {
		if err := writeSecureFile(configDir, keyFilename, []byte(apiKey+"\n"), 0600); err != nil {
			return fmt.Errorf("saving API key: %w", err)
		}
	}

	configBytes, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling configuration: %w", err)
	}
	configBytes = append(configBytes, '\n')

	if err := writeSecureFile(configDir, "config.json", configBytes, 0600); err != nil {
		return fmt.Errorf("saving config.json: %w", err)
	}

	return nil
}

// resetConfigError distinguishes failure to remove the primary configuration
// and key files from a stale-temporary cleanup failure that happened after
// those primary files were already deleted. It preserves the underlying
// errors for errors.Is/errors.As without including file contents.
type resetConfigError struct {
	removed    []string
	failed     []string
	primaryErr error
	tempErr    error
	joined     error
}

func (e *resetConfigError) Error() string {
	var b strings.Builder
	b.WriteString("reset incomplete: ")
	if len(e.failed) == 0 {
		if len(e.removed) > 0 {
			b.WriteString("removed saved configuration and API key files [")
			b.WriteString(strings.Join(e.removed, ", "))
			b.WriteString("]")
		} else {
			b.WriteString("no saved configuration or API key files remained to remove")
		}
		if e.tempErr != nil {
			b.WriteString("; however stale temporary files remain on disk because stale temporary file cleanup failed: ")
			b.WriteString(e.tempErr.Error())
		}
		return b.String()
	}

	b.WriteString("primary configuration/key files still on disk (not removed): ")
	b.WriteString(strings.Join(e.failed, ", "))
	if len(e.removed) > 0 {
		b.WriteString("; removed primary files [")
		b.WriteString(strings.Join(e.removed, ", "))
		b.WriteString("]")
	}
	if e.primaryErr != nil {
		b.WriteString(": ")
		b.WriteString(e.primaryErr.Error())
	}
	if e.tempErr != nil {
		b.WriteString("; stale temporary files also remain because stale temporary file cleanup failed: ")
		b.WriteString(e.tempErr.Error())
	} else {
		b.WriteString("; stale temporary file cleanup completed")
	}
	return b.String()
}

func (e *resetConfigError) Unwrap() error { return e.joined }

// ResetConfig removes only the saved configuration and key files, plus stale
// Nabd temporary secret files left behind by an interrupted setup. The config
// directory is validated first: a symlinked or non-directory path is rejected
// before any file is removed. Temporary files are removed only when they match
// writeSecureFile's exact naming convention, are older than staleSecureTempAge,
// and are not locked by a live setup operation. Cleanup failures are reported
// without file contents, and the returned error states precisely which
// primary files were removed and what remains on disk.
func ResetConfig(configDir string) error {
	if strings.TrimSpace(configDir) == "" {
		return errors.New("configuration directory must not be empty")
	}
	info, err := os.Lstat(configDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect Nabd configuration directory %s: %w", configDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("refusing to reset configuration in %s: not a real directory; no keys were deleted", configDir)
	}
	files := []string{"config.json", "api_key", "gemini_api_key"}
	var removed, failed []string
	var primaryErrs []error
	for _, f := range files {
		p := filepath.Join(configDir, f)
		if err := os.Remove(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			failed = append(failed, f)
			primaryErrs = append(primaryErrs, err)
			continue
		}
		removed = append(removed, f)
	}
	primaryErr := errors.Join(primaryErrs...)
	tempErr := cleanupStaleSecureTempFiles(configDir, time.Now(), nil)
	if primaryErr == nil && tempErr == nil {
		return nil
	}
	return &resetConfigError{
		removed:    removed,
		failed:     failed,
		primaryErr: primaryErr,
		tempErr:    tempErr,
		joined:     errors.Join(primaryErr, tempErr),
	}
}

func loadSavedConfig(configDir string) (SavedConfig, error) {
	var cfg SavedConfig
	path := filepath.Join(configDir, "config.json")
	data, _, err := safefs.ReadFileNoFollow(path, safefs.OpenPolicy{
		MaxBytes:          65536,
		RequireOwner:      true,
		StrictPrivateMode: true,
	})
	if err != nil {
		switch {
		case errors.Is(err, safefs.ErrSymlink):
			return cfg, fmt.Errorf("insecure config file: symlinks are not allowed: %s", path)
		case errors.Is(err, safefs.ErrNotRegularFile), errors.Is(err, safefs.ErrNotDirectory):
			return cfg, fmt.Errorf("insecure config file: not a regular file: %s", path)
		case errors.Is(err, safefs.ErrTooLarge):
			return cfg, fmt.Errorf("config file exceeds 65536 bytes limit: %s", path)
		case errors.Is(err, safefs.ErrPermission):
			return cfg, fmt.Errorf("insecure config file permissions for %s; permissions must be 0600 or stricter (%w)\nTo fix: %s", path, err, safefs.PermissionHint(path))
		case errors.Is(err, safefs.ErrOwner):
			return cfg, fmt.Errorf("insecure config file owner for %s: %w\nTo fix: %s", path, err, safefs.PermissionHint(path))
		default:
			return cfg, err
		}
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parsing %s: %w", path, err)
	}
	return cfg, nil
}

// LoadEffectiveConfig resolves configuration from Environment > Saved Config > Defaults.
// It enforces strict provider isolation: an OpenAI key will never be sent to Gemini or vice-versa.
// Returned keySource is one of: "env", "env_file", "saved", or "none".
func LoadEffectiveConfig(configDir string) (llm.Config, string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return llm.Config{}, "", fmt.Errorf("resolving working directory: %w", err)
	}
	if err := validateConfigDirNotInWorkspace(configDir, cwd); err != nil {
		return llm.Config{}, "", err
	}
	savedCfg, err := loadSavedConfig(configDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return llm.Config{}, "", fmt.Errorf("loading saved config: %w", err)
	}

	provider := strings.ToLower(strings.TrimSpace(os.Getenv("NABD_PROVIDER")))
	if provider == "" {
		if savedCfg.Provider != "" {
			provider = strings.ToLower(strings.TrimSpace(savedCfg.Provider))
		} else {
			provider = llm.ProviderOpenAI
		}
	}

	savedProvider := strings.ToLower(strings.TrimSpace(savedCfg.Provider))
	sameSavedProvider := savedProvider == "" || savedProvider == provider

	baseURL := strings.TrimSpace(os.Getenv("NABD_BASE_URL"))
	if baseURL == "" {
		if sameSavedProvider && savedCfg.BaseURL != "" {
			baseURL = savedCfg.BaseURL
		} else {
			if provider == llm.ProviderGemini {
				baseURL = llm.DefaultGeminiBaseURL
			} else {
				baseURL = llm.DefaultBaseURL
			}
		}
	}

	model := strings.TrimSpace(os.Getenv("NABD_MODEL"))
	if model == "" {
		if sameSavedProvider && savedCfg.Model != "" {
			model = savedCfg.Model
		} else {
			if provider == llm.ProviderGemini {
				model = llm.DefaultGeminiModel
			} else {
				model = llm.DefaultModel
			}
		}
	}

	var apiKey string
	keySource := "none"

	if provider == llm.ProviderGemini {
		geminiKeyVal := strings.TrimSpace(os.Getenv("NABD_GEMINI_API_KEY"))
		geminiKeyFile := strings.TrimSpace(os.Getenv("NABD_GEMINI_API_KEY_FILE"))
		if geminiKeyVal != "" && geminiKeyFile != "" {
			return llm.Config{}, "", errors.New("both NABD_GEMINI_API_KEY and NABD_GEMINI_API_KEY_FILE are set; specify only one")
		}
		if geminiKeyVal != "" {
			apiKey = geminiKeyVal
			keySource = "env"
		} else if geminiKeyFile != "" {
			k, err := readSavedKey(geminiKeyFile)
			if err != nil {
				return llm.Config{}, "", fmt.Errorf("reading NABD_GEMINI_API_KEY_FILE: %w", err)
			}
			apiKey = k
			keySource = "env_file"
		} else {
			savedKeyPath := filepath.Join(configDir, "gemini_api_key")
			k, err := readSavedKey(savedKeyPath)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					return llm.Config{}, "", fmt.Errorf("reading saved gemini_api_key: %w", err)
				}
			} else if k != "" {
				apiKey = k
				keySource = "saved"
			}
		}
	} else {
		apiVal := strings.TrimSpace(os.Getenv("NABD_API_KEY"))
		apiFile := strings.TrimSpace(os.Getenv("NABD_API_KEY_FILE"))
		if apiVal != "" && apiFile != "" {
			return llm.Config{}, "", errors.New("both NABD_API_KEY and NABD_API_KEY_FILE are set; specify only one")
		}
		if apiVal != "" {
			apiKey = apiVal
			keySource = "env"
		} else if apiFile != "" {
			k, err := readSavedKey(apiFile)
			if err != nil {
				return llm.Config{}, "", fmt.Errorf("reading NABD_API_KEY_FILE: %w", err)
			}
			apiKey = k
			keySource = "env_file"
		} else {
			savedKeyPath := filepath.Join(configDir, "api_key")
			k, err := readSavedKey(savedKeyPath)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					return llm.Config{}, "", fmt.Errorf("reading saved api_key: %w", err)
				}
			} else if k != "" {
				apiKey = k
				keySource = "saved"
			}
		}
	}

	var errs []error
	var geminiSearch bool
	if v := strings.TrimSpace(os.Getenv("NABD_GEMINI_SEARCH")); v != "" {
		if v == "1" {
			geminiSearch = true
		} else if v == "0" {
			geminiSearch = false
		} else {
			errs = append(errs, fmt.Errorf("invalid NABD_GEMINI_SEARCH %q: must be 1, 0, or empty", v))
		}
	}

	timeout := llm.DefaultTimeout
	if v := strings.TrimSpace(os.Getenv("NABD_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 5*time.Second || d > 600*time.Second {
			errs = append(errs, fmt.Errorf("invalid NABD_TIMEOUT %q: allowed range 5s-600s", v))
		} else {
			timeout = d
		}
	}

	maxTokens := llm.DefaultMaxTokens
	if v := strings.TrimSpace(os.Getenv("NABD_MAX_TOKENS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 131072 {
			errs = append(errs, fmt.Errorf("invalid NABD_MAX_TOKENS %q: allowed range 1-131072", v))
		} else {
			maxTokens = n
		}
	}

	defaultTemp := llm.DefaultTemperature
	temp := &defaultTemp
	if v := strings.TrimSpace(os.Getenv("NABD_TEMPERATURE")); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 || f > 2 {
			errs = append(errs, fmt.Errorf("invalid NABD_TEMPERATURE %q: allowed range 0-2", v))
		} else {
			temp = &f
		}
	}

	if len(errs) > 0 {
		return llm.Config{}, "", errors.Join(errs...)
	}

	cfg := llm.Config{
		Provider:     provider,
		BaseURL:      baseURL,
		Model:        model,
		APIKey:       llm.Secret(apiKey),
		Timeout:      timeout,
		MaxTokens:    maxTokens,
		Temperature:  temp,
		GeminiSearch: geminiSearch,
	}

	return cfg, keySource, nil
}

type setupOptions struct {
	Stdin        io.Reader
	Stdout       io.Writer
	Stderr       io.Writer
	ConfigDir    string
	WorkspaceDir string
	Args         []string
	ReadSecret   func(prompt string) (string, error)
	IsTerminal   func() bool
}

func runSetupWithOptions(opts setupOptions) int {
	if len(opts.Args) > 0 {
		arg := opts.Args[0]
		switch arg {
		case "-h", "--help", "help":
			fmt.Fprintln(opts.Stdout, "Usage: nabd-agent setup [options]")
			fmt.Fprintln(opts.Stdout)
			fmt.Fprintln(opts.Stdout, "Configure LLM provider, endpoint, model, and API key securely.")
			fmt.Fprintln(opts.Stdout, "Non-secret settings are stored in config.json and API keys in")
			fmt.Fprintln(opts.Stdout, "dedicated 0600-permission files (api_key for OpenAI, gemini_api_key for Gemini).")
			fmt.Fprintln(opts.Stdout)
			fmt.Fprintln(opts.Stdout, "Options:")
			fmt.Fprintln(opts.Stdout, "  --reset    Remove saved configuration and API key files after confirmation")
			fmt.Fprintln(opts.Stdout, "  -h, --help Show this help message")
			return 0
		case "--reset":
			if opts.IsTerminal != nil && !opts.IsTerminal() {
				fmt.Fprintln(opts.Stderr, "error: interactive terminal required to reset configuration")
				return 1
			}
			fmt.Fprintf(opts.Stdout, "Are you sure you want to delete all saved NabdCoder configuration and API keys in %s? [y/N]: ", opts.ConfigDir)
			scanner := bufio.NewScanner(opts.Stdin)
			if scanner.Scan() {
				ans := strings.ToLower(strings.TrimSpace(scanner.Text()))
				if ans == "y" || ans == "yes" {
					if err := ResetConfig(opts.ConfigDir); err != nil {
						var rerr *resetConfigError
						if errors.As(err, &rerr) && len(rerr.failed) == 0 {
							fmt.Fprintf(opts.Stderr, "Reset incomplete (saved configuration and API keys removed, stale temp cleanup failed): %v\n", err)
						} else {
							fmt.Fprintf(opts.Stderr, "Error resetting configuration: %v\n", err)
						}
						return 1
					}
					fmt.Fprintln(opts.Stdout, "Saved configuration and keys successfully removed.")
					return 0
				}
			}
			fmt.Fprintln(opts.Stdout, "Reset cancelled.")
			return 0
		default:
			fmt.Fprintf(opts.Stderr, "unknown option: %s\nRun 'nabd-agent setup --help' for usage.\n", arg)
			return 1
		}
	}

	if opts.IsTerminal != nil && !opts.IsTerminal() {
		fmt.Fprintln(opts.Stderr, "error: interactive terminal required for setup")
		return 1
	}

	workspace := opts.WorkspaceDir
	if workspace == "" {
		if cwd, err := os.Getwd(); err == nil {
			workspace = cwd
		}
	}
	if err := validateConfigDirNotInWorkspace(opts.ConfigDir, workspace); err != nil {
		fmt.Fprintf(opts.Stderr, "Error: %v\n", err)
		return 1
	}

	existingCfg, err := loadSavedConfig(opts.ConfigDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(opts.Stderr, "Error reading existing config: %v\n", err)
		return 1
	}
	existingOpenAIKey, err := readSavedKey(filepath.Join(opts.ConfigDir, "api_key"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(opts.Stderr, "Error reading saved OpenAI API key: %v\n", err)
		return 1
	}
	existingGeminiKey, err := readSavedKey(filepath.Join(opts.ConfigDir, "gemini_api_key"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(opts.Stderr, "Error reading saved Gemini API key: %v\n", err)
		return 1
	}

	scanner := bufio.NewScanner(opts.Stdin)

	// 1. Provider
	defaultProvider := existingCfg.Provider
	if defaultProvider == "" {
		defaultProvider = llm.ProviderOpenAI
	}
	fmt.Fprintf(opts.Stdout, "Select provider [openai / gemini] (default: %s): ", defaultProvider)
	provider := defaultProvider
	if scanner.Scan() {
		t := strings.ToLower(strings.TrimSpace(scanner.Text()))
		if t != "" {
			provider = t
		}
	}
	if provider != llm.ProviderOpenAI && provider != llm.ProviderGemini {
		fmt.Fprintf(opts.Stderr, "error: invalid provider %q (must be 'openai' or 'gemini')\n", provider)
		return 1
	}

	// 2. Base URL
	sameExistingProvider := existingCfg.Provider == "" || strings.EqualFold(strings.TrimSpace(existingCfg.Provider), provider)
	defaultBaseURL := ""
	if sameExistingProvider {
		defaultBaseURL = existingCfg.BaseURL
	}
	if defaultBaseURL == "" {
		if provider == llm.ProviderGemini {
			defaultBaseURL = llm.DefaultGeminiBaseURL
		} else {
			defaultBaseURL = llm.DefaultBaseURL
		}
	}
	fmt.Fprintf(opts.Stdout, "Base URL (default: %s): ", defaultBaseURL)
	baseURL := defaultBaseURL
	if scanner.Scan() {
		t := strings.TrimSpace(scanner.Text())
		if t != "" {
			baseURL = t
		}
	}
	parsedURL, err := url.ParseRequestURI(baseURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		fmt.Fprintf(opts.Stderr, "error: invalid base URL %q: must be a valid http or https URL\n", baseURL)
		return 1
	}

	// 3. Model
	defaultModel := ""
	if sameExistingProvider {
		defaultModel = existingCfg.Model
	}
	if defaultModel == "" {
		if provider == llm.ProviderGemini {
			defaultModel = llm.DefaultGeminiModel
		} else {
			defaultModel = llm.DefaultModel
		}
	}
	fmt.Fprintf(opts.Stdout, "Model name (default: %s): ", defaultModel)
	model := defaultModel
	if scanner.Scan() {
		t := strings.TrimSpace(scanner.Text())
		if t != "" {
			model = t
		}
	}

	// 4. API Key
	var existingKey string
	if provider == llm.ProviderGemini {
		existingKey = existingGeminiKey
	} else {
		existingKey = existingOpenAIKey
	}

	var promptMsg string
	if existingKey != "" {
		promptMsg = "Enter API key (press Enter to keep existing saved key): "
	} else {
		promptMsg = "Enter API key (input hidden): "
	}

	var apiKey string
	if opts.ReadSecret != nil {
		secret, err := opts.ReadSecret(promptMsg)
		if err != nil {
			fmt.Fprintf(opts.Stderr, "\nSetup cancelled: %v\n", err)
			return 1
		}
		apiKey = strings.TrimSpace(secret)
	} else {
		fmt.Fprint(opts.Stdout, promptMsg)
		if scanner.Scan() {
			apiKey = strings.TrimSpace(scanner.Text())
		}
	}

	if apiKey == "" {
		if existingKey != "" {
			apiKey = existingKey
		} else {
			fmt.Fprintln(opts.Stderr, "error: API key cannot be empty")
			return 1
		}
	}

	// 5. Connection Check
	fmt.Fprintf(opts.Stdout, "Test connection to %s (%s)? [Y/n]: ", provider, model)
	doTest := true
	if scanner.Scan() {
		ans := strings.ToLower(strings.TrimSpace(scanner.Text()))
		if ans == "n" || ans == "no" {
			doTest = false
		}
	}

	if doTest {
		fmt.Fprintln(opts.Stdout, "Testing connection...")
		testCfg := llm.Config{
			Provider: provider,
			BaseURL:  baseURL,
			Model:    model,
			APIKey:   llm.Secret(apiKey),
			Timeout:  10 * time.Second,
		}
		testClient, err := llm.NewClient(testCfg)
		if err != nil {
			fmt.Fprintf(opts.Stderr, "Failed to initialize client: %v\n", err)
			fmt.Fprint(opts.Stdout, "Save configuration anyway? [y/N]: ")
			if !scanner.Scan() || !strings.EqualFold(strings.TrimSpace(scanner.Text()), "y") {
				fmt.Fprintln(opts.Stdout, "Setup aborted.")
				return 1
			}
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if checker, ok := testClient.(interface{ CheckModel(context.Context) error }); ok {
				if err := checker.CheckModel(ctx); err != nil {
					fmt.Fprintf(opts.Stderr, "Connection test failed: %v\n", err)
					fmt.Fprint(opts.Stdout, "Save configuration anyway? [y/N]: ")
					if !scanner.Scan() || !strings.EqualFold(strings.TrimSpace(scanner.Text()), "y") {
						fmt.Fprintln(opts.Stdout, "Setup aborted.")
						return 1
					}
				} else {
					fmt.Fprintln(opts.Stdout, "✓ Connection verified successfully!")
				}
			}
		}
	}

	// 6. Save Configuration & Key
	savedCfg := SavedConfig{
		Provider: provider,
		BaseURL:  baseURL,
		Model:    model,
	}

	if err := SaveConfigAndKey(opts.ConfigDir, savedCfg, apiKey); err != nil {
		fmt.Fprintf(opts.Stderr, "Error saving configuration: %v\n", err)
		return 1
	}

	keyFile := keyFilenameForProvider(provider)
	fmt.Fprintln(opts.Stdout)
	fmt.Fprintf(opts.Stdout, "Configuration saved to: %s\n", filepath.Join(opts.ConfigDir, "config.json"))
	fmt.Fprintf(opts.Stdout, "API key saved to:       %s (permissions: 0600)\n", filepath.Join(opts.ConfigDir, keyFile))
	fmt.Fprintln(opts.Stdout)
	fmt.Fprintln(opts.Stdout, "[Security Notice]")
	fmt.Fprintln(opts.Stdout, "API keys are stored in plaintext on disk with restricted file permissions.")
	fmt.Fprintln(opts.Stdout, "They are not encrypted at rest. On Windows, 0600 does not configure NTFS ACLs;")
	fmt.Fprintln(opts.Stdout, "security relies on your user profile directory ACLs.")
	fmt.Fprintln(opts.Stdout, "Explicit environment variables (e.g. NABD_API_KEY) will always take precedence.")

	return 0
}

// RunSetup executes the interactive setup command using os.Stdin/os.Stdout/os.Stderr.
func RunSetup(stdin *os.File, stdout, stderr io.Writer, configDir string, args []string) int {
	return runSetupWithOptions(setupOptions{
		Stdin:     stdin,
		Stdout:    stdout,
		Stderr:    stderr,
		ConfigDir: configDir,
		Args:      args,
		IsTerminal: func() bool {
			return term.IsTerminal(int(stdin.Fd()))
		},
		ReadSecret: func(prompt string) (string, error) {
			fmt.Fprint(stdout, prompt)
			keyBytes, err := term.ReadPassword(int(stdin.Fd()))
			fmt.Fprintln(stdout)
			if err != nil {
				return "", err
			}
			return string(keyBytes), nil
		},
	})
}

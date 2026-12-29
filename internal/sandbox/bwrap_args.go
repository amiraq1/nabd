package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// fileBind names the source of a bind. With fd > 0 the source is a descriptor
// passed to bwrap (--bind-fd/--ro-bind-fd), which bubblewrap mounts without
// re-resolving any path; otherwise it is a path that bwrap opens itself.
type fileBind struct {
	path     string
	fd       int
	writable bool
}

func (f fileBind) args(dest string) []string {
	if f.fd > 0 {
		if f.writable {
			return []string{"--bind-fd", strconv.Itoa(f.fd), dest}
		}
		return []string{"--ro-bind-fd", strconv.Itoa(f.fd), dest}
	}
	if f.writable {
		return []string{"--bind", f.path, dest}
	}
	return []string{"--ro-bind", f.path, dest}
}

func buildBwrapArgs(p Profile, limiter, absTarget string, args ...string) []string {
	return buildBwrapArgsBinds(p, fileBind{path: limiter}, fileBind{path: absTarget}, fileBind{path: p.WorkDir, writable: p.WritableWorkspace}, args...)
}

func buildBwrapArgsBinds(p Profile, limiter, target, workspace fileBind, args ...string) []string {
	// The child sees an almost empty root filesystem and a detached session:
	// no controlling terminal (--new-session), no host /etc or /home, no network
	// namespace, and sensitive workspace entries masked below.
	bwrapArgs := []string{
		"--unshare-user",
		"--unshare-pid",
		"--unshare-net",
		"--unshare-ipc",
		"--unshare-uts",
		"--new-session",
		"--die-with-parent",
		"--clearenv",
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
	}
	bwrapArgs = append(bwrapArgs, limiter.args("/nabd/limiter")...)
	bwrapArgs = append(bwrapArgs, target.args("/nabd/target")...)
	bwrapArgs = append(bwrapArgs, workspace.args("/workspace")...)
	for _, bind := range p.ExtraReadonlyBinds {
		bwrapArgs = append(bwrapArgs, "--ro-bind", bind, bind)
	}
	// Apply workspace masks after all binds so sensitive dirs and files remain
	// obscured inside /workspace regardless of extra mounts.
	for _, rel := range p.MaskedDirs {
		bwrapArgs = append(bwrapArgs, "--tmpfs", "/workspace/"+rel)
	}
	for _, rel := range p.MaskedFiles {
		bwrapArgs = append(bwrapArgs, "--ro-bind", "/dev/null", "/workspace/"+rel)
	}
	// Remount the sandbox root tmpfs read-only (non-recursive) after all binds
	// and workspace masks so intermediate parent directories (such as /usr,
	// /usr/local, and /nabd) cannot be written, while /tmp and writable
	// /workspace mounts retain their explicit permissions.
	bwrapArgs = append(bwrapArgs, "--remount-ro", "/")
	for _, entry := range p.Env {
		key, value, _ := strings.Cut(entry, "=")
		bwrapArgs = append(bwrapArgs, "--setenv", key, value)
	}
	bwrapArgs = append(bwrapArgs,
		"--chdir", "/workspace",
		"--",
		"/nabd/limiter",
		strconv.FormatInt(p.MemoryLimitBytes, 10),
		strconv.Itoa(p.ProcessLimit),
		"/nabd/target",
	)
	bwrapArgs = append(bwrapArgs, args...)
	return bwrapArgs
}

// bwrapHostPath is the fixed PATH given to the bwrap process itself. The host
// PATH is never forwarded: bwrap is executed from a verified descriptor and
// the sandboxed command is addressed by absolute path, so no lookup depends on
// an attacker-influenced PATH.
const bwrapHostPath = "/usr/bin:/bin"

// bwrapAllowedHostEnv lists the only host variables that reach bwrap, and only
// locale/time-zone settings. TMPDIR, HOME, LD_*, proxy variables, tokens and
// every NABD_* variable are dropped.
var bwrapAllowedHostEnv = []string{"LANG", "LC_ALL", "LC_CTYPE", "TZ"}

// bwrapHostEnv builds a minimal non-secret environment for the bwrap binary
// itself so host secrets (NABD_API_KEY, NABD_AUDIT_ANCHOR, ...) are never
// inherited by bubblewrap even before --clearenv executes.
func bwrapHostEnv() []string {
	return filterBwrapHostEnv(os.LookupEnv)
}

// safeLocaleValue accepts the characters that appear in real locale and zone
// names and nothing that could smuggle control characters or separators.
func safeLocaleValue(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_', r == '.', r == '-', r == '@', r == '/', r == '+', r == ':':
		default:
			return false
		}
	}
	return true
}

func filterBwrapHostEnv(lookup func(string) (string, bool)) []string {
	env := []string{"PATH=" + bwrapHostPath}
	for _, key := range bwrapAllowedHostEnv {
		if val, ok := lookup(key); ok && safeLocaleValue(val) {
			env = append(env, key+"="+val)
		}
	}
	return env
}

func validateWorkspaceMasksNoFollow(workDir string, dirs, files []string) error {
	for _, rel := range dirs {
		if err := verifyRelativeTargetNoFollow(workDir, rel, true); err != nil {
			return fmt.Errorf("masked directory %q rejected: %w", rel, err)
		}
	}
	for _, rel := range files {
		if err := verifyRelativeTargetNoFollow(workDir, rel, false); err != nil {
			return fmt.Errorf("masked file %q rejected: %w", rel, err)
		}
	}
	return nil
}

func verifyRelativeTargetNoFollow(workDir, rel string, wantDir bool) error {
	if err := validateMaskedRelPath(rel); err != nil {
		return err
	}
	cur := workDir
	info, err := os.Lstat(cur)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("workspace root must be a non-symlink directory")
	}
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlinked path component %q", rel)
		}
		isLast := i == len(parts)-1
		if !isLast {
			if !st.IsDir() {
				return fmt.Errorf("intermediate path component in %q is not a directory", rel)
			}
			continue
		}
		if wantDir {
			if !st.IsDir() {
				return fmt.Errorf("expected directory at %q", rel)
			}
		} else {
			if !st.Mode().IsRegular() {
				return fmt.Errorf("expected regular file at %q", rel)
			}
		}
	}
	return nil
}

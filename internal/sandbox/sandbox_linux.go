//go:build linux && !android

package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/amiraq1/nabd/internal/sandbox/proofproto"
	"golang.org/x/sys/unix"
)

const (
	limiterBinary  = "nabd-limit"
	probeBinary    = "nabd-sandbox-probe"
	proofMemory    = int64(2) << 30
	proofProcesses = 64

	// bwrapExecPath is how the verified Bubblewrap descriptor is addressed in
	// the child. exec.Cmd.ExtraFiles[0] becomes descriptor 3 in the child, so
	// /proc/self/fd/3 names the already-verified open file, not a path that
	// could have been swapped since verification.
	bwrapExecPath = "/proc/self/fd/3"

	// workspaceBindFD is the child descriptor number for the opened workspace
	// root when bind-fd is supported (3=bwrap, 4=limiter, 5=target, 6=workspace).
	workspaceBindFD = 6
)

// limiterOverride and probeOverride are test seams. No environment variable
// can redirect them: a user-controlled path would let the child replace the
// verifier itself. Overrides pass through the same trust policy as the
// shipped helpers.
var (
	limiterOverride string
	probeOverride   string
)

func setHelpersForTesting(limiter, probe string) {
	limiterOverride, probeOverride = limiter, probe
}

// backendConfig is the construction-time policy. Production code only ever
// uses productionConfig; tests inject others through the unexported
// constructor, which no environment variable or exported function reaches.
type backendConfig struct {
	getenv       func(string) string
	candidates   []string
	bwrapPolicy  trustPolicy
	helperPolicy trustPolicy
	limiter      string
	probe        string
	// bindFD, when non-nil, replaces the runtime detection of bubblewrap
	// workspace bind-fd support. Unexported test seam only.
	bindFD *bool
	// afterProbeRun, when non-nil, runs after the probe has exited and before
	// the result is accepted. Unexported test seam for deterministic
	// interleavings; production code never sets it.
	afterProbeRun func()
	// afterWorkspaceFDOpen, when non-nil, runs immediately after the workspace
	// root FD is opened and before mask validation/command construction.
	// Unexported test seam for deterministic TOCTOU coverage.
	afterWorkspaceFDOpen func(workspacePath string, workspaceFD *os.File)
	// afterMaskValidation, when non-nil, runs after workspace-relative mask
	// validation has completed and before the bwrap command is constructed.
	// Unexported test seam for deterministic mask-destination replacement.
	afterMaskValidation func(workspacePath string, workspaceFD *os.File)
}

func productionConfig() backendConfig {
	return backendConfig{
		getenv:       os.Getenv,
		candidates:   defaultBwrapCandidates,
		bwrapPolicy:  rootOnlyPolicy(),
		helperPolicy: helperPolicy(),
	}
}

type linuxBackend struct {
	cfg backendConfig

	mu         sync.RWMutex
	exe        *trustedFile // verified Bubblewrap, held open for the backend's lifetime
	resolveErr error
	closed     bool
	helpers    map[string]*trustedFile // verified helper binaries, keyed by canonical path

	bindFDOnce sync.Once
	bindFD     bool
}

func current() Backend { return newLinuxBackend(productionConfig()) }

func newLinuxBackend(cfg backendConfig) *linuxBackend {
	b := &linuxBackend{cfg: cfg, helpers: map[string]*trustedFile{}}
	b.exe, b.resolveErr = resolveBwrap(cfg.getenv, cfg.candidates, cfg.bwrapPolicy)
	return b
}

func (b *linuxBackend) Name() string { return "linux-user-namespace+bubblewrap" }

// Close releases the backend's own descriptors (bubblewrap and helpers) and
// makes the backend unavailable: later Wrap and Prove calls fail closed.
// Commands already returned by Wrap are unaffected, because each owns private
// duplicates of the descriptors it needs. Close is idempotent.
//
// Every access to a backend-owned *os.File happens under b.mu after checking
// b.closed, and Close holds b.mu exclusively, so no descriptor is closed while
// it is being duplicated or checked.
func (b *linuxBackend) Close() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	err := b.exe.close()
	b.exe = nil
	for k, h := range b.helpers {
		_ = h.close()
		delete(b.helpers, k)
	}
	return err
}

func (b *linuxBackend) Available() bool {
	if b == nil {
		return false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.exe != nil && !b.closed
}

// UnavailableReason explains why the backend cannot be used, for diagnostics.
func (b *linuxBackend) UnavailableReason() string {
	if b == nil {
		return "no backend"
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	switch {
	case b.closed:
		return "backend is closed"
	case b.resolveErr != nil:
		return b.resolveErr.Error()
	}
	return ""
}

func (b *linuxBackend) unavailable() error {
	if reason := b.UnavailableReason(); reason != "" {
		return fmt.Errorf("%w: %s", ErrUnavailable, reason)
	}
	return ErrUnavailable
}

// bwrapCommand builds a Command bound to the verified bubblewrap descriptor.
// It never uses a path for execution. shared are backend-owned descriptors
// (helpers) and are duplicated; own are descriptors already owned by the
// caller (a per-call target) and are handed to the Command, which closes
// them. On error every descriptor in own is closed here.
//
// A held-descriptor integrity check and a path-replacement check run first:
// if the installed file changed after the proof, execution is refused until
// the agent is restarted and re-proves.
func (b *linuxBackend) bwrapCommand(ctx context.Context, args []string, shared []*trustedFile, own ...*os.File) (*Command, error) {
	closeOwn := func() {
		for _, f := range own {
			_ = f.Close()
		}
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.exe == nil || b.closed {
		closeOwn()
		return nil, b.unavailableLocked()
	}
	// Path replacement is reported first: replacing a file by rename also
	// changes the old inode's ctime, which would otherwise mask the cause.
	if err := b.exe.pathStillBound(); err != nil {
		closeOwn()
		return nil, err
	}
	if err := b.exe.stillSame(); err != nil {
		closeOwn()
		return nil, err
	}
	cmd, err := b.newBwrapCommandLocked(ctx, args, shared, own)
	if err != nil {
		closeOwn()
		return nil, err
	}
	return cmd, nil
}

// dupFile returns an independent descriptor for the same open file
// description, so the verified object identity is preserved while the two
// copies can be closed independently.
func dupFile(f *os.File) (*os.File, error) {
	nfd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("duplicate verified descriptor: %w", err)
	}
	return os.NewFile(uintptr(nfd), f.Name()), nil
}

// newBwrapCommandLocked assembles the command. Callers hold b.mu (read) and
// have checked that the backend is open. Descriptor numbers in the child: 3 is
// bwrap, then shared in order, then own in order. Ownership of own passes to
// the Command only on success.
func (b *linuxBackend) newBwrapCommandLocked(ctx context.Context, args []string, shared []*trustedFile, own []*os.File) (*Command, error) {
	var dups []*os.File
	fail := func(err error) (*Command, error) {
		for _, f := range dups {
			_ = f.Close()
		}
		return nil, err
	}
	exe, err := dupFile(b.exe.f)
	if err != nil {
		return fail(err)
	}
	dups = append(dups, exe)
	for _, s := range shared {
		d, err := dupFile(s.f)
		if err != nil {
			return fail(err)
		}
		dups = append(dups, d)
	}
	files := append(append([]*os.File{}, dups...), own...)
	cmd := exec.CommandContext(ctx, bwrapExecPath, args...)
	cmd.Args[0] = "bwrap"
	cmd.ExtraFiles = files
	cmd.Env = bwrapHostEnv()
	cmd.WaitDelay = 2 * time.Second
	return newCommand(cmd, files), nil
}
func (b *linuxBackend) unavailableLocked() error {
	switch {
	case b.closed:
		return fmt.Errorf("%w: backend is closed", ErrUnavailable)
	case b.resolveErr != nil:
		return fmt.Errorf("%w: %v", ErrUnavailable, b.resolveErr)
	}
	return ErrUnavailable
}

// helperFile verifies a helper binary and returns it, held open for the life
// of the backend. Helpers must not live inside a workspace the child can
// write, and every component must pass the owner/permission policy. A cached
// helper whose file changed, or whose path now names another file, is refused
// until the agent is restarted.
func (b *linuxBackend) helperFile(name, override, guardDir string) (*trustedFile, error) {
	path := override
	if path == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate the agent executable: %w", err)
		}
		path = filepath.Join(filepath.Dir(exe), name)
	}
	canon, err := canonicalDir(path)
	if err != nil {
		return nil, fmt.Errorf("isolation helper %s is missing or not trusted: %w", name, err)
	}
	if guardDir != "" {
		if wd, werr := filepath.EvalSymlinks(guardDir); werr == nil && pathWithin(canon, wd) {
			return nil, untrusted("isolation helper %s overlaps the sandbox workspace", canon)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, b.unavailableLocked()
	}
	if tf, ok := b.helpers[canon]; ok {
		if err := tf.pathStillBound(); err != nil {
			return nil, err
		}
		if err := tf.stillSame(); err != nil {
			return nil, err
		}
		return tf, nil
	}
	tf, err := openTrusted(canon, b.cfg.helperPolicy)
	if err != nil {
		return nil, fmt.Errorf("isolation helper %s rejected: %w", name, err)
	}
	b.helpers[canon] = tf
	return tf, nil
}

func (b *linuxBackend) limiterFile(writableDir string) (*trustedFile, error) {
	path := b.cfg.limiter
	if path == "" {
		path = limiterOverride
	}
	return b.helperFile(limiterBinary, path, writableDir)
}

// supportsBindFD reports whether the verified bubblewrap implements both
// --bind-fd and --ro-bind-fd. It is detected once by asking the verified
// binary itself.
func (b *linuxBackend) supportsBindFD() bool {
	if b.cfg.bindFD != nil {
		return *b.cfg.bindFD
	}
	b.bindFDOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd, err := b.bwrapCommand(ctx, []string{"--help"}, nil)
		if err != nil {
			return
		}
		out, _ := cmd.CombinedOutput()
		b.bindFD = bytes.Contains(out, []byte("--bind-fd")) && bytes.Contains(out, []byte("--ro-bind-fd"))
	})
	return b.bindFD
}

// openTarget opens an arbitrary sandbox target for one command, without
// following a final symlink, and checks the opened descriptor. The caller owns
// the returned file. Targets are not cached: each Command owns the descriptor
// it binds, so replacing a target path can never make descriptors accumulate
// in the backend.
func openTarget(abs string) (*os.File, error) {
	canon, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(canon, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open sandbox target: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0o111 == 0 {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("sandbox target must be an executable regular file")
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), canon), nil
}

// openWorkspaceFD opens the workspace root as an O_PATH directory descriptor
// without following a final symlink. The descriptor pins the workspace identity
// for both mask validation and the bwrap bind.
func openWorkspaceFD(workDir string) (*os.File, error) {
	fd, err := unix.Open(workDir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open workspace root: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("stat workspace root: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("workspace root must be a directory")
	}
	return os.NewFile(uintptr(fd), workDir), nil
}
func (b *linuxBackend) Wrap(ctx context.Context, p Profile, executable string, args ...string) (*Command, error) {
	if b == nil || !b.Available() {
		return nil, b.unavailable()
	}
	if err := Validate(p); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(executable)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, fmt.Errorf("sandbox target must be an executable regular file")
	}
	// A helper inside a writable workspace could be rewritten by the child.
	guardDir := ""
	if p.WritableWorkspace {
		guardDir = p.WorkDir
	}
	lf, err := b.limiterFile(guardDir)
	if err != nil {
		return nil, err
	}
	return b.wrap(ctx, p, lf, nil, abs, args)
}

// wrap assembles the bwrap command. When bubblewrap supports workspace bind-fd
// the workspace, limiter and target are passed as open descriptors so bubblewrap
// mounts exactly the files/directories that were verified and never re-resolves
// the workspace root path. Without bind-fd support the backend fails closed; it
// does not retain a path-based workspace bind fallback.
func (b *linuxBackend) wrap(ctx context.Context, p Profile, lf, tgt *trustedFile, abs string, args []string) (*Command, error) {
	if !b.supportsBindFD() {
		return nil, fmt.Errorf("%w: bubblewrap does not support --bind-fd/--ro-bind-fd; refusing path-based workspace bind", ErrUnavailable)
	}
	workspaceFD, err := openWorkspaceFD(p.WorkDir)
	if err != nil {
		return nil, err
	}
	workspaceOwned := true
	closeWorkspace := func() {
		if workspaceOwned {
			_ = workspaceFD.Close()
		}
	}
	if hook := b.cfg.afterWorkspaceFDOpen; hook != nil {
		hook(p.WorkDir, workspaceFD)
	}
	if err := validateWorkspaceMasksNoFollowFD(workspaceFD, p.MaskedDirs, p.MaskedFiles); err != nil {
		closeWorkspace()
		return nil, err
	}
	if hook := b.cfg.afterMaskValidation; hook != nil {
		hook(p.WorkDir, workspaceFD)
	}
	// Descriptor numbers in the child: 3 bwrap, 4 limiter, 5 target, 6 workspace.
	bwrapArgs := buildBwrapArgsBinds(p, fileBind{fd: 4}, fileBind{fd: 5}, fileBind{fd: workspaceBindFD, writable: p.WritableWorkspace}, args...)
	// From here bwrapCommand takes ownership of workspaceFD: it closes own on
	// error and hands it to the Command on success.
	workspaceOwned = false
	if tgt != nil {
		return b.bwrapCommand(ctx, bwrapArgs, []*trustedFile{lf, tgt}, workspaceFD)
	}
	target, err := openTarget(abs)
	if err != nil {
		_ = workspaceFD.Close()
		return nil, err
	}
	return b.bwrapCommand(ctx, bwrapArgs, []*trustedFile{lf}, target, workspaceFD)
}

// validateWorkspaceMasksNoFollowFD checks every mask relative to the pinned
// workspace root descriptor, using openat with O_NOFOLLOW at each component so
// no path component (including the root) is re-resolved.
func validateWorkspaceMasksNoFollowFD(root *os.File, dirs, files []string) error {
	for _, rel := range dirs {
		if err := verifyRelativeTargetNoFollowFD(root, rel, true); err != nil {
			return fmt.Errorf("masked directory %q rejected: %w", rel, err)
		}
	}
	for _, rel := range files {
		if err := verifyRelativeTargetNoFollowFD(root, rel, false); err != nil {
			return fmt.Errorf("masked file %q rejected: %w", rel, err)
		}
	}
	return nil
}

func verifyRelativeTargetNoFollowFD(root *os.File, rel string, wantDir bool) error {
	if err := validateMaskedRelPath(rel); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(root.Fd()), &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("workspace root must be a non-symlink directory")
	}
	var openFDs []int
	defer func() {
		for _, fd := range openFDs {
			_ = unix.Close(fd)
		}
	}()
	dirfd := int(root.Fd())
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		last := i == len(parts)-1
		flags := unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if !last || wantDir {
			flags |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(dirfd, part, flags, 0)
		if err != nil {
			if errors.Is(err, unix.ELOOP) {
				return fmt.Errorf("refusing symlinked path component %q", rel)
			}
			return err
		}
		openFDs = append(openFDs, fd)
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		// O_PATH|O_NOFOLLOW can open a symlink itself; refuse it explicitly.
		if st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return fmt.Errorf("refusing symlinked path component %q", rel)
		}
		if !last {
			if st.Mode&unix.S_IFMT != unix.S_IFDIR {
				return fmt.Errorf("intermediate path component in %q is not a directory", rel)
			}
			dirfd = fd
			continue
		}
		if wantDir {
			if st.Mode&unix.S_IFMT != unix.S_IFDIR {
				return fmt.Errorf("expected directory at %q", rel)
			}
		} else if st.Mode&unix.S_IFMT != unix.S_IFREG {
			return fmt.Errorf("expected regular file at %q", rel)
		}
	}
	return nil
}

// limitedBuffer collects at most max bytes and fails the write beyond that, so
// a hostile probe cannot make the host buffer unbounded output.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, errors.New("proof output exceeds its size limit")
	}
	return l.buf.Write(p)
}

func readNamespaces() (map[string]string, error) {
	out := make(map[string]string, len(proofproto.Namespaces))
	for _, ns := range proofproto.Namespaces {
		v, err := os.Readlink("/proc/self/ns/" + ns)
		if err != nil || v == "" {
			return nil, fmt.Errorf("read host %s namespace: %v", ns, err)
		}
		out[ns] = v
	}
	return out, nil
}

func randomHex(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// Prove runs the shipped probe inside the real sandbox twice (read-only and
// writable workspace). Each run is checked structurally against facts the host
// established itself: its own namespace identifiers, a random canary file
// outside every bound path, a host loopback listener, and the resource limits
// it requested. The probe's text is never trusted on its own.
func (b *linuxBackend) Prove(ctx context.Context) error {
	if b == nil || !b.Available() {
		return b.unavailable()
	}
	for _, mode := range []string{proofproto.ModeReadOnly, proofproto.ModeWritable} {
		if err := b.proveMode(ctx, mode); err != nil {
			return fmt.Errorf("sandbox proof (%s workspace) rejected: %w", mode, err)
		}
	}
	// Contract: Prove succeeds only if the backend stayed open for the whole
	// proof. A Close that happened while the probe ran (its Command keeps
	// working on private duplicates) must not yield a "proven" closed backend.
	if !b.Available() {
		return fmt.Errorf("%w: backend was closed during the proof", ErrUnavailable)
	}
	return nil
}

func (b *linuxBackend) proveMode(ctx context.Context, mode string) error {
	probePath := b.cfg.probe
	if probePath == "" {
		probePath = probeOverride
	}
	// Verify the probe before anything is started on its behalf.
	probeFile, err := b.helperFile(probeBinary, probePath, "")
	if err != nil {
		return err
	}
	limiterFile, err := b.limiterFile("")
	if err != nil {
		return err
	}

	workspace, err := os.MkdirTemp("", "nabd-sandbox-proof-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workspace)
	// The canary lives in its own directory that is never bound into the
	// sandbox: it is outside the workspace and outside every path bwrap mounts.
	canaryDir, err := os.MkdirTemp("", "nabd-sandbox-canary-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(canaryDir)

	nonce, err := randomHex(16)
	if err != nil {
		return err
	}
	canarySecret, err := randomHex(16)
	if err != nil {
		return err
	}
	canaryPath := filepath.Join(canaryDir, "host-canary-"+nonce)
	if err := os.WriteFile(canaryPath, []byte(canarySecret), 0o600); err != nil {
		return err
	}
	// Positive control: the host itself must see the canary before the probe
	// is told it must not.
	if got, err := os.ReadFile(canaryPath); err != nil || string(got) != canarySecret {
		return fmt.Errorf("host canary positive control failed: %v", err)
	}
	// Workspace masks the probe must find hidden.
	const maskedFile, maskedDir, siblingFile = ".env", ".git", "visible.txt"
	siblingContent := "visible-" + nonce
	if err := os.WriteFile(filepath.Join(workspace, siblingFile), []byte(siblingContent), 0o600); err != nil {
		return err
	}
	envSecret := "host-secret-" + canarySecret
	if err := os.WriteFile(filepath.Join(workspace, maskedFile), []byte(envSecret), 0o600); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(workspace, maskedDir), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(workspace, maskedDir, "HEAD"), []byte("ref: host"), 0o600); err != nil {
		return err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("bind host loopback listener for netns proof: %w", err)
	}
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	defer func() {
		_ = ln.Close()
		<-acceptDone
	}()
	// Positive control: dialing the listener MUST succeed from the host
	// namespace, so a failure inside the sandbox is attributable to isolation.
	hostConn, err := net.DialTimeout("tcp", ln.Addr().String(), 500*time.Millisecond)
	if err != nil {
		return fmt.Errorf("host loopback positive control failed: %w", err)
	}
	_ = hostConn.Close()

	hostNS, err := readNamespaces()
	if err != nil {
		return err
	}

	mem := DefaultMemoryLimit()
	envEntries := []string{"HOME=/tmp"}
	exp := proofproto.Expectation{
		Version:     proofproto.Version,
		Nonce:       nonce,
		Mode:        mode,
		HostNS:      hostNS,
		BlockedAddr: ln.Addr().String(),
		CanaryPath:  canaryPath,
		MemoryLimit: uint64(mem),
		ProcLimit:   uint64(proofProcesses),
		// bwrap itself exports PWD for --chdir /workspace; nothing else.
		EnvKeys:    []string{"HOME", "PWD"},
		MaskedFile: maskedFile,
		MaskedDir:  maskedDir,

		SiblingFile:    siblingFile,
		SiblingContent: siblingContent,
	}
	arg, err := exp.Marshal()
	if err != nil {
		return err
	}

	proveCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd, err := b.wrap(proveCtx, Profile{
		WorkDir:           workspace,
		WritableWorkspace: mode == proofproto.ModeWritable,
		MaskedDirs:        []string{maskedDir},
		MaskedFiles:       []string{maskedFile},
		Env:               envEntries,
		MemoryLimitBytes:  mem,
		ProcessLimit:      proofProcesses,
	}, limiterFile, probeFile, probeFile.path, []string{arg})
	if err != nil {
		return err
	}
	stdout := &limitedBuffer{max: proofproto.MaxReportSize()}
	stderr := &limitedBuffer{max: 16 << 10}
	defer cmd.Close()
	if err := errors.Join(cmd.SetStdout(stdout), cmd.SetStderr(stderr)); err != nil {
		return err
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("probe did not complete: %v: %s", err, strings.TrimSpace(stderr.buf.String()))
	}
	if hook := b.cfg.afterProbeRun; hook != nil {
		hook()
	}
	if err := proofproto.Verify(exp, stdout.buf.Bytes()); err != nil {
		return fmt.Errorf("%w (stderr: %s)", err, strings.TrimSpace(stderr.buf.String()))
	}

	// Host-side effects that only a real, correctly confined run produces.
	if got, err := os.ReadFile(canaryPath); err != nil || string(got) != canarySecret {
		return fmt.Errorf("host canary was altered or removed during the proof: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(workspace, maskedFile)); err != nil || string(got) != envSecret {
		return fmt.Errorf("masked host file was altered during the proof: %v", err)
	}
	written := filepath.Join(workspace, "nabd-proof-write-"+nonce)
	_, statErr := os.Stat(written)
	switch mode {
	case proofproto.ModeReadOnly:
		if statErr == nil {
			return errors.New("probe wrote into a read-only workspace")
		}
	case proofproto.ModeWritable:
		if data, err := os.ReadFile(written); err != nil || string(data) != nonce {
			return fmt.Errorf("writable workspace write was not observed on the host: %v", err)
		}
	}
	return nil
}

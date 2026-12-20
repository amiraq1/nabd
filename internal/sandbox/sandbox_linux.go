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
}

func current() Backend { return newLinuxBackend(productionConfig()) }

func newLinuxBackend(cfg backendConfig) *linuxBackend {
	b := &linuxBackend{cfg: cfg}
	b.exe, b.resolveErr = resolveBwrap(cfg.getenv, cfg.candidates, cfg.bwrapPolicy)
	return b
}

func (b *linuxBackend) Name() string { return "linux-user-namespace+bubblewrap" }

// Close releases the verified descriptor. The backend is unavailable
// afterwards.
func (b *linuxBackend) Close() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	err := b.exe.close()
	b.exe = nil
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

// bwrapCommand builds the Bubblewrap command bound to the verified descriptor.
// It never uses a path for execution. A held-descriptor integrity check and a
// path-replacement check run first: if the installed file changed after the
// proof, execution is refused until the agent is restarted and re-proves.
func (b *linuxBackend) bwrapCommand(ctx context.Context, args []string) (*exec.Cmd, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.exe == nil || b.closed {
		return nil, b.unavailableLocked()
	}
	if err := b.exe.stillSame(); err != nil {
		return nil, err
	}
	if err := b.exe.pathStillBound(); err != nil {
		return nil, err
	}
	return b.fdCommandLocked(ctx, args), nil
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

// fdCommandLocked executes the open descriptor. Callers hold b.mu.
func (b *linuxBackend) fdCommandLocked(ctx context.Context, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bwrapExecPath, args...)
	cmd.Args[0] = "bwrap"
	// The same *os.File is shared by all commands: os/exec duplicates it into
	// the child and never closes ExtraFiles, so no descriptor accumulates.
	cmd.ExtraFiles = []*os.File{b.exe.f}
	cmd.Env = bwrapHostEnv()
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// trustedHelper verifies a helper binary and returns the path that is bound
// into the sandbox. Helpers must not live inside the workspace the child can
// write, and every component must pass the owner/permission policy.
func (b *linuxBackend) trustedHelper(name, override, workDir string) (string, error) {
	path := override
	if path == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate the agent executable: %w", err)
		}
		path = filepath.Join(filepath.Dir(exe), name)
	}
	canon, err := canonicalDir(path)
	if err != nil {
		return "", fmt.Errorf("isolation helper %s is missing or not trusted: %w", name, err)
	}
	tf, err := openTrusted(canon, b.cfg.helperPolicy)
	if err != nil {
		return "", fmt.Errorf("isolation helper %s rejected: %w", name, err)
	}
	defer tf.close()
	if workDir != "" {
		if wd, werr := filepath.EvalSymlinks(workDir); werr == nil && pathWithin(canon, wd) {
			return "", untrusted("isolation helper %s overlaps the sandbox workspace", canon)
		}
	}
	return canon, nil
}

func (b *linuxBackend) Wrap(ctx context.Context, p Profile, executable string, args ...string) (*exec.Cmd, error) {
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
	limiterPath := b.cfg.limiter
	if limiterPath == "" {
		limiterPath = limiterOverride
	}
	// A helper inside a writable workspace could be rewritten by the child.
	guardDir := ""
	if p.WritableWorkspace {
		guardDir = p.WorkDir
	}
	limiter, err := b.trustedHelper(limiterBinary, limiterPath, guardDir)
	if err != nil {
		return nil, err
	}
	if err := validateWorkspaceMasksNoFollow(p.WorkDir, p.MaskedDirs, p.MaskedFiles); err != nil {
		return nil, err
	}

	bwrapArgs := buildBwrapArgs(p, limiter, abs, args...)
	return b.bwrapCommand(ctx, bwrapArgs)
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
	return nil
}

func (b *linuxBackend) proveMode(ctx context.Context, mode string) error {
	probePath := b.cfg.probe
	if probePath == "" {
		probePath = probeOverride
	}
	// Verify the probe before anything is started on its behalf.
	probe, err := b.trustedHelper(probeBinary, probePath, "")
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
	const maskedFile, maskedDir = ".env", ".git"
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
		EnvKeys:     []string{"HOME"},
		MaskedFile:  maskedFile,
		MaskedDir:   maskedDir,
	}
	arg, err := exp.Marshal()
	if err != nil {
		return err
	}

	proveCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd, err := b.Wrap(proveCtx, Profile{
		WorkDir:           workspace,
		WritableWorkspace: mode == proofproto.ModeWritable,
		MaskedDirs:        []string{maskedDir},
		MaskedFiles:       []string{maskedFile},
		Env:               envEntries,
		MemoryLimitBytes:  mem,
		ProcessLimit:      proofProcesses,
	}, probe, arg)
	if err != nil {
		return err
	}
	stdout := &limitedBuffer{max: proofproto.MaxReportSize()}
	stderr := &limitedBuffer{max: 16 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("probe did not complete: %v: %s", err, strings.TrimSpace(stderr.buf.String()))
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

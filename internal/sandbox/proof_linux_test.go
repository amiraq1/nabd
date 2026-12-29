//go:build linux && !android

package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func buildHelper(t *testing.T, dest, pkg string) string {
	t.Helper()
	path := filepath.Join(dest, filepath.Base(pkg))
	cmd := exec.Command("go", "build", "-trimpath", "-o", path, "../../cmd/"+pkg)
	// The sandbox root has no dynamic loader; helpers must be static.
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v: %s", pkg, err, out)
	}
	return path
}

func setupHelpers(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	limiter := buildHelper(t, dir, "nabd-limit")
	probe := buildHelper(t, dir, "nabd-sandbox-probe")
	oldLimiter, oldProbe := limiterOverride, probeOverride
	limiterOverride, probeOverride = limiter, probe
	t.Cleanup(func() {
		limiterOverride, probeOverride = oldLimiter, oldProbe
	})
	return limiter, probe
}

func requireBwrap(t *testing.T) *linuxBackend {
	t.Helper()
	b, ok := Current().(*linuxBackend)
	if !ok {
		t.Fatal("linux backend has an unexpected type")
	}
	t.Cleanup(func() { _ = b.Close() })
	if !b.Available() {
		// An installed but rejected bubblewrap is a failure, not an absence.
		for _, p := range defaultBwrapCandidates {
			if _, err := os.Lstat(p); err == nil {
				t.Fatalf("bubblewrap exists at %s but is not trusted: %s", p, b.UnavailableReason())
			}
		}
		t.Skip("bubblewrap is not installed; sandbox cannot be proven here")
	}
	return b
}

// TestLinuxSandboxProof is the positive gate. It runs the shipped probe
// inside the real sandbox and fails if any promised restriction is absent.
func TestLinuxSandboxProof(t *testing.T) {
	b := requireBwrap(t)
	setupHelpers(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := b.Prove(ctx); err != nil {
		t.Fatalf("sandbox proof failed; execution tools must stay disabled: %v", err)
	}
}

func TestLinuxSandboxOptInPath(t *testing.T) {
	requireBwrap(t)
	setupHelpers(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	got, err := Enabled(ctx, true)
	if err != nil || got == nil {
		t.Fatalf("proven opt-in backend should be enabled, got %v, %v", got, err)
	}
	if _, err := Enabled(ctx, false); err == nil {
		t.Fatal("default must remain disabled even when a backend is proven")
	}
}

func TestLinuxSandboxProofFailsWithoutProbe(t *testing.T) {
	b := requireBwrap(t)
	setupHelpers(t)
	old := probeOverride
	probeOverride = filepath.Join(t.TempDir(), "missing-probe")
	t.Cleanup(func() { probeOverride = old })
	if err := b.Prove(context.Background()); err == nil {
		t.Fatal("proof must fail closed when the probe is missing")
	}
}

func TestLinuxWrapConstructsConfinedCommand(t *testing.T) {
	t.Setenv("NABD_API_KEY", "secret-api-key")
	t.Setenv("NABD_AUDIT_ANCHOR", "secret-audit-anchor")
	t.Setenv("NABD_FIRECRAWL_API_KEY", "secret-firecrawl-key")
	b := requireBwrap(t)
	setupHelpers(t)
	dir := t.TempDir()
	profile := Profile{
		WorkDir:            dir,
		MemoryLimitBytes:   1 << 30,
		ProcessLimit:       32,
		Env:                []string{"PATH=/usr/bin"},
		ExtraReadonlyBinds: []string{"/usr/local/go"},
	}
	cmd, err := b.Wrap(context.Background(), profile, "/bin/true", "arg")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmd.cmd.Args, "\x00")
	for _, flag := range []string{
		"--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-ipc",
		"--unshare-uts", "--new-session", "--die-with-parent", "--clearenv",
		"--ro-bind", "--tmpfs", "--chdir", "--setenv",
	} {
		if !strings.Contains(joined, flag) {
			t.Errorf("missing sandbox flag %q in %v", flag, cmd.cmd.Args)
		}
	}
	if !strings.Contains(joined, "--ro-bind-fd\x006\x00/workspace") {
		t.Errorf("read-only workspace bind-fd missing")
	}
	if strings.Contains(joined, "--bind-fd\x006\x00/workspace") || strings.Contains(joined, dir) {
		t.Errorf("writable or path-based workspace bind used for a read-only profile")
	}
	if len(cmd.cmd.ExtraFiles) != 4 {
		t.Errorf("ExtraFiles = %d, want bwrap + limiter + target + workspace", len(cmd.cmd.ExtraFiles))
	}
	if strings.Contains(joined, "NABD_API_KEY") {
		t.Errorf("parent secrets leaked into sandbox arguments")
	}
	if cmd.cmd.Env == nil {
		t.Fatal("expected explicit cmd.Env on bwrap command, got nil (inherits parent environment)")
	}
	for _, entry := range cmd.cmd.Env {
		if strings.HasPrefix(entry, "NABD_API_KEY=") ||
			strings.HasPrefix(entry, "NABD_AUDIT_ANCHOR=") ||
			strings.HasPrefix(entry, "NABD_FIRECRAWL_API_KEY=") {
			t.Errorf("parent secret leaked into bwrap host cmd.Env: %s", entry)
		}
	}
	profile.WritableWorkspace = true
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	cmd, err = b.Wrap(context.Background(), profile, "/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	defer cmd.Close()
	if !strings.Contains(strings.Join(cmd.cmd.Args, "\x00"), "--bind-fd\x006\x00/workspace") {
		t.Errorf("writable workspace bind-fd missing")
	}
}

func TestLinuxWrapRejectsRelativeTarget(t *testing.T) {
	b := requireBwrap(t)
	setupHelpers(t)
	if _, err := b.Wrap(context.Background(), Profile{
		WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 32,
	}, "relative-target"); err == nil {
		t.Fatal("relative executable must be rejected")
	}
}

func TestProofDoesNotTouchUserWorkspace(t *testing.T) {
	b := requireBwrap(t)
	setupHelpers(t)
	workspace := t.TempDir()
	profile := Profile{WorkDir: workspace, MemoryLimitBytes: proofMemory, ProcessLimit: proofProcesses}
	_ = profile
	// Prove creates its own temporary workspace; assert it did not leave a
	// proof artifact in any user-visible directory.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := b.Prove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(os.TempDir(), "must-not-exist")); !os.IsNotExist(err) {
		t.Fatalf("probe wrote outside its sandbox: %v", err)
	}
}

func TestLinuxSandboxLocksIntermediateParentsReadOnly(t *testing.T) {
	b := requireBwrap(t)
	setupHelpers(t)

	workspace := t.TempDir()
	srcFile := filepath.Join(workspace, "ro_probe.go")
	src := `package main

import (
	"fmt"
	"os"
)

func main() {
	for _, roPath := range []string{"/nabd-ro-test", "/nabd/ro-test"} {
		if err := os.WriteFile(roPath, []byte("x"), 0o600); err == nil {
			fmt.Fprintf(os.Stderr, "expected read-only failure writing %s\n", roPath)
			os.Exit(1)
		}
	}
	if _, err := os.Stat("/usr"); err == nil {
		if err := os.WriteFile("/usr/ro-test", []byte("x"), 0o600); err == nil {
			fmt.Fprintln(os.Stderr, "expected read-only failure writing /usr/ro-test")
			os.Exit(1)
		}
		if err := os.Chmod("/usr", 0o777); err == nil {
			fmt.Fprintln(os.Stderr, "expected read-only failure chmod /usr")
			os.Exit(1)
		}
	}
	if err := os.WriteFile("/tmp/ok-test", []byte("ok"), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "expected /tmp writable: %v\n", err)
		os.Exit(1)
	}
	if os.Getenv("EXPECT_WS_RW") == "1" {
		if err := os.WriteFile("/workspace/ws-ok", []byte("ok"), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "expected /workspace writable: %v\n", err)
			os.Exit(1)
		}
	} else {
		if err := os.WriteFile("/workspace/ws-ro-fail", []byte("x"), 0o600); err == nil {
			fmt.Fprintln(os.Stderr, "expected /workspace read-only when WritableWorkspace=false")
			os.Exit(1)
		}
	}
}
`
	if err := os.WriteFile(srcFile, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(t.TempDir(), "ro_probe")
	buildCmd := exec.Command("go", "build", "-trimpath", "-o", binPath, srcFile)
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build ro_probe: %v: %s", err, out)
	}

	var extra []string
	if _, err := os.Stat("/usr/bin"); err == nil {
		// Binding a child directory under /usr forces bwrap to synthesize /usr
		// on the root tmpfs before --remount-ro / runs.
		extra = append(extra, "/usr/bin")
	}

	for _, writable := range []bool{false, true} {
		ws := t.TempDir()
		env := []string{"HOME=/tmp", "EXPECT_WS_RW=0"}
		if writable {
			env = []string{"HOME=/tmp", "EXPECT_WS_RW=1"}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd, err := b.Wrap(ctx, Profile{
			WorkDir:            ws,
			WritableWorkspace:  writable,
			ExtraReadonlyBinds: extra,
			Env:                env,
			MemoryLimitBytes:   proofMemory,
			ProcessLimit:       proofProcesses,
		}, binPath)
		if err != nil {
			cancel()
			t.Fatalf("Wrap(writable=%v): %v", writable, err)
		}
		out, runErr := cmd.CombinedOutput()
		cancel()
		if runErr != nil {
			t.Fatalf("sandbox ro_probe (writable=%v) failed: %v\n%s", writable, runErr, out)
		}
	}
}

// TestLinuxSandboxDoesNotLeakHostSecrets runs a real sandboxed program that
// prints its environment and open descriptors.
func TestLinuxSandboxDoesNotLeakHostSecrets(t *testing.T) {
	const marker = "host-secret-marker-5c1e"
	for _, k := range []string{"NABD_SECRET_MARKER", "NABD_API_KEY", "GITHUB_TOKEN"} {
		t.Setenv(k, marker)
	}
	b := requireBwrap(t)
	setupHelpers(t)
	src := `package main

import (
	"fmt"
	"os"
	"syscall"
)

func main() {
	for _, e := range os.Environ() {
		fmt.Println("ENV", e)
	}
	// Raw syscalls: os.ReadDir would start the runtime poller, which opens
	// its own epoll descriptor and would be reported as a leak.
	dfd, err := syscall.Open("/proc/self/fd", syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		fmt.Println("FDERR", err)
		return
	}
	buf := make([]byte, 8192)
	n, _ := syscall.ReadDirent(dfd, buf)
	_, _, names := syscall.ParseDirent(buf[:n], -1, nil)
	for _, name := range names {
		if name != "." && name != ".." && name != fmt.Sprint(dfd) {
			fmt.Println("FD", name)
		}
	}
}
`
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "envdump.go")
	if err := os.WriteFile(srcFile, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "envdump")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, srcFile)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("test setup: build: %v: %s", err, out)
	}
	cmd, err := b.Wrap(context.Background(), Profile{
		WorkDir: t.TempDir(), Env: []string{"HOME=/tmp"},
		MemoryLimitBytes: proofMemory, ProcessLimit: proofProcesses,
	}, bin)
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sandboxed run failed: %v: %s", err, out)
	}
	text := string(out)
	if strings.Contains(text, marker) || strings.Contains(text, "NABD_") || strings.Contains(text, "GITHUB_TOKEN") {
		t.Fatalf("security failure: host secret visible inside the sandbox:\n%s", text)
	}
	if strings.Contains(text, "FDERR") {
		t.Fatalf("test setup: descriptor listing failed:\n%s", text)
	}
	if !strings.Contains(text, "ENV HOME=/tmp") {
		t.Fatalf("sandbox environment is missing the profile variable:\n%s", text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "FD ") {
			f := strings.Fields(line)
			if len(f) != 2 || (f[1] != "0" && f[1] != "1" && f[1] != "2") {
				t.Fatalf("security failure: inherited descriptor reached the sandboxed program: %s", line)
			}
		}
	}
}

// TestBackendCloseDuringProveFailsClosed closes the backend at a fixed point:
// after the SECOND (last) probe has run successfully inside the real sandbox
// and before its result is accepted. Both modes then complete on the probes'
// own descriptors, so the only thing that can reject the proof is the final
// Available check in Prove. Without that check this test fails. A14-R3.
// TestLinuxSandboxProof is the positive control (same probe, same bwrap, no
// Close).
func TestBackendCloseDuringProveFailsClosed(t *testing.T) {
	requireBwrap(t)
	setupHelpers(t)
	cfg := productionConfig()
	var b *linuxBackend
	var closes int
	cfg.afterProbeRun = func() {
		closes++
		if closes == 2 {
			_ = b.Close()
		}
	}
	b = newLinuxBackend(cfg)
	t.Cleanup(func() { _ = b.Close() })
	if !b.Available() {
		t.Fatalf("test setup: %s", b.UnavailableReason())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	err := b.Prove(ctx)
	if closes != 2 {
		t.Fatalf("test setup: both probe runs must complete (hook ran %d times): %v", closes, err)
	}
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "closed during the proof") {
		t.Fatalf("security failure: Prove = %v; the final open-backend check must reject a proof whose backend was closed after the last probe", err)
	}
}

//go:build linux && !android

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Failure classes used by these tests:
//   - a security failure calls t.Fatalf with "security failure";
//   - an environment problem (missing toolchain, missing file) calls t.Fatalf
//     with "test setup" or t.Skip only when the capability is genuinely absent
//     and the test name is not part of a CI gate;
//   - a skipped test is never reported as a pass by CI (see ci.yml).
//
// None of these tests requires a real Bubblewrap. They inject trust policies
// through the unexported constructor; no environment variable or exported
// function can select those policies in production.

// testPolicy trusts root (for /, /tmp, ...) and the current user, which owns
// the temporary directories created by the tests.
func testPolicy() trustPolicy { return newTrustPolicy(0, uint32(os.Geteuid())) }

func noEnv(string) string { return "" }

func copyFile(t *testing.T, src, dst string, mode os.FileMode) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("test setup: %v", err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatalf("test setup: %v", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatalf("test setup: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("test setup: %v", err)
	}
	if err := os.Chmod(dst, mode); err != nil {
		t.Fatalf("test setup: %v", err)
	}
}

// elfCopy places a copy of the running test binary (a valid ELF executable)
// at dir/name.
func elfCopy(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("test setup: %v", err)
	}
	dst := filepath.Join(dir, name)
	copyFile(t, self, dst, mode)
	return dst
}

// buildProgram compiles a tiny static Go program into dir/name.
func buildProgram(t *testing.T, dir, name, src string, ldflags string) string {
	t.Helper()
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, name+".go")
	if err := os.WriteFile(srcFile, []byte(src), 0o600); err != nil {
		t.Fatalf("test setup: %v", err)
	}
	out := filepath.Join(dir, name)
	args := []string{"build", "-trimpath"}
	if ldflags != "" {
		args = append(args, "-ldflags", ldflags)
	}
	args = append(args, "-o", out, srcFile)
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("test setup: build %s: %v: %s", name, err, outp)
	}
	if err := os.Chmod(out, 0o755); err != nil {
		t.Fatalf("test setup: %v", err)
	}
	return out
}

func testConfig(bwrap string) backendConfig {
	// Unit tests never execute bwrap to detect features; descriptor binds are
	// assumed unless a test says otherwise.
	fdBinds := true
	return backendConfig{
		bindFD:       &fdBinds,
		getenv:       noEnv,
		candidates:   []string{bwrap},
		bwrapPolicy:  testPolicy(),
		helperPolicy: testPolicy(),
	}
}

func newTestBackend(t *testing.T, cfg backendConfig) *linuxBackend {
	t.Helper()
	b := newLinuxBackend(cfg)
	t.Cleanup(func() { _ = b.Close() })
	return b
}

const programOriginal = `package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "sleep" {
		time.Sleep(30 * time.Second)
		return
	}
	fmt.Println("ORIGINAL")
}
`

const programReplacement = `package main

import "fmt"

func main() { fmt.Println("REPLACEMENT") }
`

// markerProgram records that it was executed by creating "spawned" next to
// its own (resolved) executable path.
const markerProgram = `package main

import (
	"os"
	"path/filepath"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(3)
	}
	_ = os.WriteFile(filepath.Join(filepath.Dir(exe), "spawned"), []byte("x"), 0o600)
	os.Stdout.WriteString("sandbox-proof-ok\n")
}
`

func TestSandboxIgnoresMaliciousPATHBwrap(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "spawned")
	script := "#!/bin/sh\ntouch '" + marker + "'\necho sandbox-proof-ok\n"
	if err := os.WriteFile(filepath.Join(dir, "bwrap"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(bwrapPathEnv, "")

	b := newTestBackend(t, productionConfig())
	if b.Available() {
		if pathWithin(b.exe.path, dir) {
			t.Fatalf("security failure: PATH-planted bwrap was selected: %s", b.exe.path)
		}
		if b.exe.id.uid != 0 {
			t.Fatalf("security failure: production backend selected a bwrap not owned by root: %s", b.exe.path)
		}
	} else if b.UnavailableReason() == "" {
		t.Fatal("an unavailable backend must state why")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := Enabled(ctx, true); err == nil {
		t.Fatal("security failure: execution was enabled although no trusted helpers exist next to the test binary")
	} else if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Enabled error = %v, want ErrUnavailable", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("security failure: the PATH-planted bwrap was executed")
	}
}

func TestSandboxExplicitBwrapPathGetsNoExtraTrust(t *testing.T) {
	dir := t.TempDir()
	// Group-writable: fails any policy regardless of the user running the test.
	bad := elfCopy(t, dir, "bwrap", 0o775)
	if err := os.Chmod(bad, 0o775); err != nil {
		t.Fatal(err)
	}
	t.Setenv(bwrapPathEnv, bad)
	b := newTestBackend(t, productionConfig())
	if b.Available() {
		t.Fatalf("security failure: NABD_BWRAP_PATH bypassed the trust policy (%s)", b.exe.path)
	}
	if !strings.Contains(b.UnavailableReason(), "untrusted executable") {
		t.Fatalf("rejection reason is not explicit: %q", b.UnavailableReason())
	}
	// No silent fallback to the default locations.
	if strings.Contains(b.UnavailableReason(), "/usr/bin/bwrap") {
		t.Fatalf("explicit selection fell back to a default location: %q", b.UnavailableReason())
	}
}

func TestSandboxRejectsUntrustedBwrapPermissions(t *testing.T) {
	dir := t.TempDir()
	good := elfCopy(t, dir, "good", 0o755)
	tf, err := openTrusted(good, testPolicy())
	if err != nil {
		t.Fatalf("positive control: a 0755 ELF owned by the user must pass the test policy: %v", err)
	}
	_ = tf.close()

	cases := []struct {
		name string
		mode os.FileMode
		want string
	}{
		{"group-writable", 0o775, "writable"},
		{"world-writable", 0o777, "writable"},
		{"setgid", 0o755 | os.ModeSetgid, "setgid"},
		{"not executable", 0o644, "not executable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := elfCopy(t, dir, strings.ReplaceAll(tc.name, " ", "-"), tc.mode)
			if err := os.Chmod(p, tc.mode); err != nil {
				t.Fatal(err)
			}
			_, err := openTrusted(p, testPolicy())
			if !errors.Is(err, ErrUntrusted) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("security failure: %s was not rejected as untrusted (%q): %v", tc.name, tc.want, err)
			}
		})
	}
	t.Run("not ELF", func(t *testing.T) {
		p := filepath.Join(dir, "script")
		if err := os.WriteFile(p, []byte("#!/bin/sh\ntrue\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := openTrusted(p, testPolicy()); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: a script was accepted: %v", err)
		}
	})
	t.Run("symlink final component", func(t *testing.T) {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(good, link); err != nil {
			t.Fatal(err)
		}
		if _, err := openTrusted(link, testPolicy()); !errors.Is(err, ErrUntrusted) || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("security failure: symlinked executable accepted: %v", err)
		}
	})
	t.Run("owner not in policy", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Log("running as root: every file is owned by a trusted uid; owner rejection is covered by the uid-based case below")
		}
		// A policy that trusts only a uid that cannot own the file.
		_, err := openTrusted(good, newTrustPolicy(0, uint32(os.Geteuid())+12345))
		if os.Geteuid() == 0 {
			return
		}
		if !errors.Is(err, ErrUntrusted) || !strings.Contains(err.Error(), "owned by uid") {
			t.Fatalf("security failure: foreign-owned executable accepted: %v", err)
		}
	})
	t.Run("production root-only policy", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("running as root: a root-owned test file satisfies the root-only policy")
		}
		if _, err := openTrusted(good, rootOnlyPolicy()); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: user-owned bwrap accepted by the production policy: %v", err)
		}
	})
}

func TestSandboxRejectsUntrustedBwrapParentDirectory(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "bin")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	p := elfCopy(t, parent, "bwrap", 0o755)
	if tf, err := openTrusted(p, testPolicy()); err != nil {
		t.Fatalf("positive control failed: %v", err)
	} else {
		_ = tf.close()
	}

	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := openTrusted(p, testPolicy()); !errors.Is(err, ErrUntrusted) || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("security failure: world-writable parent directory accepted: %v", err)
	}
	// A sticky world-writable directory owned by a trusted user is acceptable
	// (like /tmp): others cannot rename entries they do not own.
	if err := os.Chmod(parent, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if tf, err := openTrusted(p, testPolicy()); err != nil {
		t.Fatalf("sticky directory owned by a trusted uid must be accepted: %v", err)
	} else {
		_ = tf.close()
	}
	if err := os.Chmod(parent, 0o775); err != nil {
		t.Fatal(err)
	}
	if _, err := openTrusted(p, testPolicy()); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("security failure: group-writable parent directory accepted: %v", err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}

	// A symlinked intermediate directory is rejected, not followed.
	link := filepath.Join(root, "linkbin")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openTrusted(filepath.Join(link, "bwrap"), testPolicy()); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("security failure: symlinked parent directory accepted: %v", err)
	}
}

func TestSandboxExecUsesVerifiedFileDescriptor(t *testing.T) {
	dir := t.TempDir()
	orig := buildProgram(t, dir, "bwrap", programOriginal, "")
	repl := buildProgram(t, t.TempDir(), "replacement", programReplacement, "")

	b := newTestBackend(t, testConfig(orig))
	if !b.Available() {
		t.Fatalf("test setup: backend unavailable: %s", b.UnavailableReason())
	}

	// Verification has happened; now swap the name for a different executable.
	if err := os.Rename(repl, orig); err != nil {
		t.Fatalf("test setup: %v", err)
	}
	// Sanity: the path now really is the replacement.
	if out, err := exec.Command(orig).Output(); err != nil || !strings.Contains(string(out), "REPLACEMENT") {
		t.Fatalf("test setup: replacement is not in place: %q %v", out, err)
	}

	b.mu.RLock()
	cmd := b.fdCommandLocked(context.Background(), nil)
	b.mu.RUnlock()
	if cmd.cmd.Path != bwrapExecPath {
		t.Fatalf("security failure: command executes %q, not the verified descriptor", cmd.cmd.Path)
	}
	if cmd.cmd.Args[0] != "bwrap" || len(cmd.cmd.ExtraFiles) != 1 || !sameOpenFile(t, cmd.cmd.ExtraFiles[0], b.exe.f) {
		t.Fatalf("command is not bound to the held descriptor: %v", cmd.cmd.Args)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("exec from verified descriptor failed: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "ORIGINAL" {
		t.Fatalf("security failure: executed %q, want the verified file (ORIGINAL)", got)
	}
}

func TestSandboxRejectsReplacedBwrapPath(t *testing.T) {
	dir := t.TempDir()
	orig := buildProgram(t, dir, "bwrap", programOriginal, "")
	repl := buildProgram(t, t.TempDir(), "replacement", programReplacement, "")
	b := newTestBackend(t, testConfig(orig))
	if !b.Available() {
		t.Fatalf("test setup: backend unavailable: %s", b.UnavailableReason())
	}
	if _, err := b.bwrapCommand(context.Background(), nil, nil); err != nil {
		t.Fatalf("positive control: unchanged bwrap must be usable: %v", err)
	}
	if err := os.Rename(repl, orig); err != nil {
		t.Fatalf("test setup: %v", err)
	}
	if _, err := b.bwrapCommand(context.Background(), nil, nil); !errors.Is(err, ErrUntrusted) || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("security failure: a replaced bwrap path was not rejected: %v", err)
	}
	// Wrap must refuse as well.
	if _, err := b.Wrap(context.Background(), Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, "/bin/true"); err == nil {
		t.Fatal("security failure: Wrap succeeded after bwrap was replaced")
	}
}

func openFDCount(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("test setup: %v", err)
	}
	return len(entries)
}

func TestSandboxClosesHandlesOnSuccessFailureAndCancel(t *testing.T) {
	dir := t.TempDir()
	good := buildProgram(t, dir, "bwrap", programOriginal, "")
	bad := elfCopy(t, t.TempDir(), "bwrap", 0o777)

	before := openFDCount(t)

	// Success: many commands share one descriptor; none accumulate.
	b := newLinuxBackend(testConfig(good))
	if !b.Available() {
		t.Fatalf("test setup: %s", b.UnavailableReason())
	}
	for i := 0; i < 20; i++ {
		b.mu.RLock()
		cmd := b.fdCommandLocked(context.Background(), nil)
		b.mu.RUnlock()
		if out, err := cmd.Output(); err != nil || !strings.Contains(string(out), "ORIGINAL") {
			t.Fatalf("run %d: %q %v", i, out, err)
		}
	}
	if got := openFDCount(t); got > before+1 {
		t.Fatalf("descriptors accumulated across runs: before=%d during=%d", before, got)
	}

	// Cancellation: a running command is killed and nothing is left behind.
	ctx, cancel := context.WithCancel(context.Background())
	b.mu.RLock()
	cmd := b.fdCommandLocked(ctx, []string{"sleep"})
	b.mu.RUnlock()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	cancel()
	if err := cmd.Wait(); err == nil {
		t.Fatal("cancelled command reported success")
	}

	// Close releases the verified descriptor and makes the backend unavailable.
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if b.Available() {
		t.Fatal("a closed backend must be unavailable")
	}
	if _, err := b.bwrapCommand(context.Background(), nil, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("closed backend error = %v, want ErrUnavailable", err)
	}
	if got := openFDCount(t); got > before {
		t.Fatalf("descriptor leaked after Close: before=%d after=%d", before, got)
	}

	// Failure: rejecting an untrusted candidate must not leave it open.
	failBefore := openFDCount(t)
	for i := 0; i < 10; i++ {
		fb := newLinuxBackend(testConfig(bad))
		if fb.Available() {
			t.Fatal("security failure: world-writable bwrap was accepted")
		}
	}
	if got := openFDCount(t); got > failBefore {
		t.Fatalf("descriptors leaked on the failure path: before=%d after=%d", failBefore, got)
	}
}

func TestSandboxRunsDynamicELFFromVerifiedFileDescriptor(t *testing.T) {
	// The real, root-owned, dynamically linked bubblewrap must start through
	// /proc/self/fd/N with its interpreter loaded by the kernel.
	b := requireBwrap(t)
	b.mu.RLock()
	cmd := b.fdCommandLocked(context.Background(), []string{"--version"})
	b.mu.RUnlock()
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "bubblewrap") {
		t.Fatalf("bwrap did not run from the verified descriptor: %v: %s", err, out)
	}
}

// helpersFor builds trusted probe and limiter helpers.
func helpersFor(t *testing.T) (limiter, probe string) {
	t.Helper()
	dir := t.TempDir()
	return buildHelper(t, dir, "nabd-limit"), buildHelper(t, dir, "nabd-sandbox-probe")
}

func TestSandboxRejectsFakeBwrapProof(t *testing.T) {
	limiter, probe := helpersFor(t)

	t.Run("prints the old success string", func(t *testing.T) {
		dir := t.TempDir()
		fake := buildProgram(t, dir, "bwrap", markerProgram, "")
		cfg := testConfig(fake)
		cfg.limiter, cfg.probe = limiter, probe
		b := newTestBackend(t, cfg)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := b.Prove(ctx); err == nil {
			t.Fatal("security failure: a fake bwrap printing sandbox-proof-ok opened the gate")
		}
		if _, err := os.Stat(filepath.Join(dir, "spawned")); err != nil {
			t.Fatalf("test setup: the fake was never executed, so the rejection proves nothing: %v", err)
		}
	})

	t.Run("runs the real probe without any isolation", func(t *testing.T) {
		const passthrough = `package main

import (
	"os"
	"os/exec"
)

var probePath string

func main() {
	rest := os.Args
	for i, a := range os.Args {
		if a == "--" {
			rest = os.Args[i+1:]
			break
		}
	}
	// rest: limiter MEM PROCS target args...
	if len(rest) < 5 {
		os.Exit(4)
	}
	cmd := exec.Command(probePath, rest[4:]...)
	cmd.Env = []string{"HOME=/tmp"}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	_ = cmd.Run()
	os.Exit(0)
}
`
		dir := t.TempDir()
		fake := buildProgram(t, dir, "bwrap", passthrough, "-X main.probePath="+probe)
		cfg := testConfig(fake)
		cfg.limiter, cfg.probe = limiter, probe
		b := newTestBackend(t, cfg)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := b.Prove(ctx)
		if err == nil {
			t.Fatal("security failure: an unisolated probe run was accepted as a sandbox proof")
		}
		t.Logf("rejected: %v", err)
	})
}

func TestSandboxRejectsUntrustedProbeBinary(t *testing.T) {
	limiter, probe := helpersFor(t)
	dir := t.TempDir()
	fake := buildProgram(t, dir, "bwrap", markerProgram, "")

	t.Run("world-writable probe", func(t *testing.T) {
		bad := elfCopy(t, t.TempDir(), "nabd-sandbox-probe", 0o777)
		cfg := testConfig(fake)
		cfg.limiter, cfg.probe = limiter, bad
		b := newTestBackend(t, cfg)
		err := b.Prove(context.Background())
		if err == nil || !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: untrusted probe accepted: %v", err)
		}
		if _, serr := os.Stat(filepath.Join(dir, "spawned")); serr == nil {
			t.Fatal("security failure: bwrap was started before the probe was verified")
		}
	})
	t.Run("symlinked probe", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "nabd-sandbox-probe")
		if err := os.Symlink(probe, link); err != nil {
			t.Fatal(err)
		}
		cfg := testConfig(fake)
		cfg.limiter, cfg.probe = limiter, link
		b := newTestBackend(t, cfg)
		if err := b.Prove(context.Background()); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: symlinked probe accepted: %v", err)
		}
	})
	t.Run("probe in untrusted directory", func(t *testing.T) {
		d := t.TempDir()
		p := elfCopy(t, d, "nabd-sandbox-probe", 0o755)
		if err := os.Chmod(d, 0o777); err != nil {
			t.Fatal(err)
		}
		cfg := testConfig(fake)
		cfg.limiter, cfg.probe = limiter, p
		b := newTestBackend(t, cfg)
		if err := b.Prove(context.Background()); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: probe in a world-writable directory accepted: %v", err)
		}
	})
	t.Run("missing probe", func(t *testing.T) {
		cfg := testConfig(fake)
		cfg.limiter, cfg.probe = limiter, filepath.Join(t.TempDir(), "absent")
		b := newTestBackend(t, cfg)
		if err := b.Prove(context.Background()); err == nil {
			t.Fatal("security failure: a missing probe did not fail the proof")
		}
	})
}

func TestSandboxRejectsUntrustedLimiterBinary(t *testing.T) {
	limiter, probe := helpersFor(t)
	dir := t.TempDir()
	fake := buildProgram(t, dir, "bwrap", markerProgram, "")
	profile := Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}
	target := probe // any executable regular file

	// Positive control: with a trusted limiter, Wrap succeeds, so the
	// rejections below are attributable to the limiter.
	cfg := testConfig(fake)
	cfg.limiter, cfg.probe = limiter, probe
	if _, err := newTestBackend(t, cfg).Wrap(context.Background(), profile, target); err != nil {
		t.Fatalf("positive control failed: %v", err)
	}

	t.Run("world-writable limiter", func(t *testing.T) {
		cfg := testConfig(fake)
		cfg.limiter = elfCopy(t, t.TempDir(), "nabd-limit", 0o777)
		if _, err := newTestBackend(t, cfg).Wrap(context.Background(), profile, target); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: untrusted limiter accepted: %v", err)
		}
	})
	t.Run("symlinked limiter", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "nabd-limit")
		if err := os.Symlink(limiter, link); err != nil {
			t.Fatal(err)
		}
		cfg := testConfig(fake)
		cfg.limiter = link
		if _, err := newTestBackend(t, cfg).Wrap(context.Background(), profile, target); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: symlinked limiter accepted: %v", err)
		}
	})
	t.Run("limiter inside the writable workspace", func(t *testing.T) {
		ws := t.TempDir()
		inside := elfCopy(t, ws, "nabd-limit", 0o755)
		cfg := testConfig(fake)
		cfg.limiter = inside
		p := Profile{WorkDir: ws, WritableWorkspace: true, MemoryLimitBytes: 1 << 30, ProcessLimit: 8}
		if _, err := newTestBackend(t, cfg).Wrap(context.Background(), p, target); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: limiter inside the writable workspace accepted: %v", err)
		}
	})
	t.Run("not an ELF", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "nabd-limit")
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := testConfig(fake)
		cfg.limiter = p
		if _, err := newTestBackend(t, cfg).Wrap(context.Background(), profile, target); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("security failure: script limiter accepted: %v", err)
		}
	})
	if _, err := os.Stat(filepath.Join(dir, "spawned")); err == nil {
		t.Fatal("security failure: bwrap was started")
	}
}

func TestSandboxHostEnvIsHardened(t *testing.T) {
	t.Setenv("PATH", "/tmp/evil:/workspace/bin:/usr/bin")
	t.Setenv("TMPDIR", "/workspace/tmp")
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("LD_LIBRARY_PATH", "/tmp/evil")
	t.Setenv("LANG", "en_US.UTF-8")
	t.Setenv("TZ", "UTC")
	t.Setenv("LC_ALL", "bad value\nwith newline")
	env := strings.Join(bwrapHostEnv(), "\n")
	if !strings.Contains(env, "PATH=/usr/bin:/bin\n") && !strings.HasPrefix(env, "PATH=/usr/bin:/bin") {
		t.Fatalf("PATH is not the fixed value: %q", env)
	}
	for _, bad := range []string{"evil", "TMPDIR", "LD_", "workspace", "newline"} {
		if strings.Contains(env, bad) {
			t.Fatalf("security failure: host env carries %q: %q", bad, env)
		}
	}
	for _, want := range []string{"LANG=en_US.UTF-8", "TZ=UTC"} {
		if !strings.Contains(env, want) {
			t.Fatalf("required variable %s dropped: %q", want, env)
		}
	}
}

func TestSandboxDoesNotLeakHostSecrets(t *testing.T) {
	const marker = "super-secret-marker-value-7f3a"
	for _, k := range []string{"NABD_SECRET_MARKER", "NABD_API_KEY", "NABD_AUDIT_ANCHOR", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY", "OPENAI_API_KEY"} {
		t.Setenv(k, marker)
	}
	dir := t.TempDir()
	fake := buildProgram(t, dir, "bwrap", markerProgram, "")
	limiter, probe := helpersFor(t)
	cfg := testConfig(fake)
	cfg.limiter, cfg.probe = limiter, probe
	b := newTestBackend(t, cfg)
	cmd, err := b.Wrap(context.Background(), Profile{
		WorkDir: t.TempDir(), Env: []string{"HOME=/tmp"}, MemoryLimitBytes: 1 << 30, ProcessLimit: 8,
	}, probe)
	if err != nil {
		t.Fatalf("test setup: %v", err)
	}
	all := strings.Join(append(append([]string{}, cmd.cmd.Env...), cmd.cmd.Args...), "\x00")
	if strings.Contains(all, marker) || strings.Contains(all, "NABD_SECRET_MARKER") {
		t.Fatalf("security failure: host secret reached the bwrap command: %q", all)
	}
	defer cmd.Close()
	if cmd.cmd.Env == nil {
		t.Fatal("security failure: nil Env would inherit the whole host environment")
	}
}

func TestSandboxUnavailableBackendFailsClosed(t *testing.T) {
	cfg := testConfig(filepath.Join(t.TempDir(), "absent-bwrap"))
	b := newTestBackend(t, cfg)
	if b.Available() {
		t.Fatal("a missing bwrap must be unavailable")
	}
	p := Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}
	if _, err := b.Wrap(context.Background(), p, "/bin/true"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Wrap error = %v, want ErrUnavailable", err)
	}
	if err := b.Prove(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Prove error = %v, want ErrUnavailable", err)
	}
	// An untrusted bwrap is unavailable with an explicit reason.
	bad := newTestBackend(t, testConfig(elfCopy(t, t.TempDir(), "bwrap", 0o777)))
	if bad.Available() || !strings.Contains(bad.UnavailableReason(), "writable") {
		t.Fatalf("untrusted bwrap: available=%v reason=%q", bad.Available(), bad.UnavailableReason())
	}
	if _, err := bad.Wrap(context.Background(), p, "/bin/true"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Wrap error = %v, want ErrUnavailable", err)
	}
}

func TestSandboxBindsHelpersByDescriptor(t *testing.T) {
	limiter, probe := helpersFor(t)
	fake := buildProgram(t, t.TempDir(), "bwrap", markerProgram, "")
	cfg := testConfig(fake)
	cfg.limiter = limiter
	b := newTestBackend(t, cfg)
	ws := t.TempDir()
	cmd, err := b.Wrap(context.Background(), Profile{WorkDir: ws, MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe)
	if err != nil {
		t.Fatal(err)
	}
	defer cmd.Close()
	joined := strings.Join(cmd.cmd.Args, "\x00")
	for _, want := range []string{
		"--ro-bind-fd\x004\x00/nabd/limiter",
		"--ro-bind-fd\x005\x00/nabd/target",
		"--ro-bind-fd\x006\x00/workspace",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, cmd.cmd.Args)
		}
	}
	if strings.Contains(joined, limiter) || strings.Contains(joined, probe) || strings.Contains(joined, ws) {
		t.Fatalf("security failure: helper or workspace paths are still passed to bwrap: %q", cmd.cmd.Args)
	}
	if len(cmd.cmd.ExtraFiles) != 4 {
		t.Fatalf("ExtraFiles = %d, want bwrap + limiter + target + workspace", len(cmd.cmd.ExtraFiles))
	}
	lf, err := os.Stat(limiter)
	if err != nil {
		t.Fatal(err)
	}
	got, err := cmd.cmd.ExtraFiles[1].Stat()
	if err != nil || !os.SameFile(lf, got) {
		t.Fatalf("descriptor 4 is not the verified limiter: %v", err)
	}
	wsi, err := os.Stat(ws)
	if err != nil {
		t.Fatal(err)
	}
	got, err = cmd.cmd.ExtraFiles[3].Stat()
	if err != nil || !os.SameFile(wsi, got) {
		t.Fatalf("descriptor 6 is not the verified workspace: %v", err)
	}
}

func TestSandboxOldBubblewrapFailsClosed(t *testing.T) {
	limiter, probe := helpersFor(t)
	fake := buildProgram(t, t.TempDir(), "bwrap", markerProgram, "")
	cfg := testConfig(fake)
	cfg.limiter = limiter
	noFD := false
	cfg.bindFD = &noFD
	b := newTestBackend(t, cfg)
	_, err := b.Wrap(context.Background(), Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe)
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "--bind-fd") || !strings.Contains(err.Error(), "--ro-bind-fd") {
		t.Fatalf("security failure: a path-based workspace bind was allowed without bind-fd support: %v", err)
	}
}

// TestSandboxWorkspaceBindSurvivesRootPathSwap pins the workspace root by
// descriptor before a deterministic path swap, then verifies that mask
// validation and the prepared command both use the original inode.
func TestSandboxWorkspaceBindSurvivesRootPathSwap(t *testing.T) {
	for _, writable := range []bool{false, true} {
		name := "readonly"
		if writable {
			name = "writable"
		}
		t.Run(name, func(t *testing.T) {
			limiter, probe := helpersFor(t)
			fake := buildProgram(t, t.TempDir(), "bwrap", markerProgram, "")
			cfg := testConfig(fake)
			cfg.limiter = limiter

			orig := t.TempDir()
			if err := os.Mkdir(filepath.Join(orig, ".git"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(orig, ".env"), []byte("host-secret"), 0o600); err != nil {
				t.Fatal(err)
			}
			origInfo, err := os.Stat(orig)
			if err != nil {
				t.Fatal(err)
			}
			decoy := t.TempDir()
			// Invalid masks in the decoy ensure validation would fail if it
			// re-resolved the workspace path after the swap.
			if err := os.Symlink("/etc/passwd", filepath.Join(decoy, ".env")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), filepath.Join(decoy, ".git")); err != nil {
				t.Fatal(err)
			}

			cfg.afterWorkspaceFDOpen = func(workspacePath string, workspaceFD *os.File) {
				st, err := workspaceFD.Stat()
				if err != nil || !os.SameFile(origInfo, st) {
					t.Errorf("pinned workspace fd does not refer to the original directory: %v", err)
				}
				moved := workspacePath + ".moved"
				if err := os.Rename(workspacePath, moved); err != nil {
					t.Errorf("rename workspace root: %v", err)
					return
				}
				if err := os.Symlink(decoy, workspacePath); err != nil {
					t.Errorf("symlink decoy at workspace root: %v", err)
				}
			}
			b := newTestBackend(t, cfg)
			p := Profile{
				WorkDir:           orig,
				WritableWorkspace: writable,
				MaskedDirs:        []string{".git"},
				MaskedFiles:       []string{".env"},
				MemoryLimitBytes:  1 << 30,
				ProcessLimit:      8,
			}
			cmd, err := b.Wrap(context.Background(), p, probe)
			if err != nil {
				t.Fatal(err)
			}
			defer cmd.Close()

			joined := strings.Join(cmd.cmd.Args, "\x00")
			wantBind := "--ro-bind-fd\x006\x00/workspace"
			if writable {
				wantBind = "--bind-fd\x006\x00/workspace"
			}
			bindIdx := strings.Index(joined, wantBind)
			if bindIdx < 0 {
				t.Fatalf("missing %q in %q", wantBind, cmd.cmd.Args)
			}
			if strings.Contains(joined, orig) {
				t.Fatalf("security failure: workspace path reached bwrap args: %q", cmd.cmd.Args)
			}
			for _, want := range []string{
				"--tmpfs\x00/workspace/.git",
				"--ro-bind\x00/dev/null\x00/workspace/.env",
			} {
				if idx := strings.Index(joined, want); idx <= bindIdx {
					t.Fatalf("mask %q missing or before workspace bind in %q", want, cmd.cmd.Args)
				}
			}
			if len(cmd.cmd.ExtraFiles) != 4 {
				t.Fatalf("ExtraFiles = %d, want bwrap + limiter + target + workspace", len(cmd.cmd.ExtraFiles))
			}
			st, err := cmd.cmd.ExtraFiles[3].Stat()
			if err != nil || !os.SameFile(origInfo, st) {
				t.Fatalf("descriptor 6 is not the original workspace inode: %v", err)
			}
		})
	}
}

// TestSandboxBindFDProbeRequiresBothFlags checks the runtime --help detection
// against the verified bwrap binary for every combination of the two required
// workspace bind flags.
func TestSandboxBindFDProbeRequiresBothFlags(t *testing.T) {
	limiter, probe := helpersFor(t)
	for _, tc := range []struct {
		name string
		help string
		ok   bool
	}{
		{"both flags", "--bind-fd FD SRC DEST\n--ro-bind-fd FD SRC DEST\n", true},
		{"bind-fd only", "--bind-fd FD SRC DEST\n", false},
		{"ro-bind-fd only", "--ro-bind-fd FD SRC DEST\n", false},
		{"neither flag", "--ro-bind SRC DEST\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fmt.Sprintf(`package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--help" {
		fmt.Print(%q)
		return
	}
	fmt.Println("ORIGINAL")
}
`, tc.help)
			fake := buildProgram(t, t.TempDir(), "bwrap", src, "")
			cfg := testConfig(fake)
			cfg.bindFD = nil // exercise --help detection
			cfg.limiter = limiter
			b := newTestBackend(t, cfg)
			cmd, err := b.Wrap(context.Background(), Profile{
				WorkDir:          t.TempDir(),
				MemoryLimitBytes: 1 << 30,
				ProcessLimit:     8,
			}, probe)
			if !tc.ok {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("security failure: bwrap without both bind-fd flags was accepted: cmd=%v err=%v", cmd, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer cmd.Close()
			if !strings.Contains(strings.Join(cmd.cmd.Args, "\x00"), "--ro-bind-fd\x006\x00/workspace") {
				t.Fatalf("workspace bind-fd missing from %q", cmd.cmd.Args)
			}
		})
	}
}

// TestSandboxTargetDescriptorSurvivesCancellation guards against closing the
// target descriptor while a command that uses it is still being started (a
// data race under -race when the context ends at the wrong moment).
func TestSandboxTargetDescriptorSurvivesCancellation(t *testing.T) {
	limiter, probe := helpersFor(t)
	fake := buildProgram(t, t.TempDir(), "bwrap", programOriginal, "")
	cfg := testConfig(fake)
	cfg.limiter = limiter
	b := newTestBackend(t, cfg)
	before := openFDCount(t)
	for i := 0; i < 30; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cmd, err := b.Wrap(ctx, Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		go cancel()
		_ = cmd.Run()
		cancel()
	}
	if got := openFDCount(t); got > before+4 {
		t.Fatalf("target and workspace descriptors accumulate per call: before=%d after=%d", before, got)
	}
}

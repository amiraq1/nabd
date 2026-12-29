package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/amiraq1/nabd/internal/sandbox"
)

// These tests run the production go_verify path (Registry.goVerifyCommand with
// WritableWorkspace=true, ProcessLimit=64 and the default memory limit) inside
// the real bubblewrap sandbox. They fail instead of skipping when the
// capability exists but a boundary is missing; they skip only when bwrap or Go
// is not installed (see sandboxGoVerifySetup), which the CI isolation step
// turns into a failure.

const probeFS = `package fsprobe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFS(t *testing.T) {
	var r strings.Builder
	rec := func(name string, err error) {
		if err != nil {
			r.WriteString("BLOCKED " + name + "\n")
		} else {
			r.WriteString("ALLOWED " + name + "\n")
		}
	}
	rec("write-workspace", os.WriteFile("ws-write.txt", []byte("inside"), 0o600))
	// The test runs in /workspace/fsprobe, so "../.." is the sandbox root (a
	// private tmpfs), not a host directory.
	_ = os.WriteFile("../../parent-escape.txt", []byte("x"), 0o600)
	_ = os.Symlink("../..", "uplink")
	_ = os.WriteFile("uplink/symlink-escape.txt", []byte("x"), 0o600)
	_ = os.WriteFile("/tmp/nabd-fsprobe-tmp", []byte("x"), 0o600)
	for _, p := range []string{"/etc/passwd", "/etc/hostname", "/root", "/var", "/proc/1/root/etc/passwd", "/sys/class/net"} {
		if _, err := os.Stat(p); err == nil {
			r.WriteString("VISIBLE " + p + "\n")
		} else {
			r.WriteString("HIDDEN " + p + "\n")
		}
	}
	// /home exists only as the parent of read-only toolchain binds; no user
	// dotfiles (ssh keys, shell history, credentials) may be visible there.
	dots, _ := filepath.Glob("/home/*/.*")
	for _, d := range dots {
		r.WriteString("VISIBLE-DOTFILE " + d + "\n")
	}
	status, _ := os.ReadFile("/proc/self/status")
	for _, line := range strings.Split(string(status), "\n") {
		for _, key := range []string{"CapEff:", "CapPrm:", "NoNewPrivs:", "Seccomp:", "Uid:"} {
			if strings.HasPrefix(line, key) {
				r.WriteString("STATUS " + strings.Join(strings.Fields(line), " ") + "\n")
			}
		}
	}
	for _, key := range os.Environ() {
		if strings.Contains(key, "NABD_SECRET_MARKER") {
			r.WriteString("ENVLEAK " + key + "\n")
		}
	}
	if err := os.WriteFile("fs-report.txt", []byte(r.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}
`

const probeNProc = `package nproc

import (
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

func TestSpawn(t *testing.T) {
	if os.Getenv("NABD_PROBE_CHILD") == "1" {
		time.Sleep(30 * time.Second)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var kids []*exec.Cmd
	firstErr := ""
	for i := 0; i < 300; i++ {
		c := exec.Command(exe, "-test.run=^TestSpawn$")
		c.Env = []string{"NABD_PROBE_CHILD=1"}
		if err := c.Start(); err != nil {
			firstErr = err.Error()
			break
		}
		kids = append(kids, c)
	}
	for _, c := range kids {
		_ = c.Process.Kill()
		_ = c.Wait()
	}
	out := "STARTED " + strconv.Itoa(len(kids)) + "\nFIRSTERR " + firstErr + "\n"
	if err := os.WriteFile("nproc-report.txt", []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
}
`

const probeMem = `package memhog

import (
	"os"
	"strconv"
	"testing"
)

func TestHog(t *testing.T) {
	var keep [][]byte
	for i := 1; i <= 128; i++ {
		b := make([]byte, 64<<20)
		for j := 0; j < len(b); j += 4096 {
			b[j] = 1
		}
		keep = append(keep, b)
		_ = os.WriteFile("mem-progress.txt", []byte(strconv.Itoa(i*64)), 0o600)
	}
	_ = os.WriteFile("mem-done.txt", []byte("done"), 0o600)
	_ = keep
}
`

// probeCancel starts a long-lived grandchild whose command line carries a
// unique token, reports readiness, then sleeps. The host cancels mid-run.
const probeCancel = `package cancelprobe

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestHold(t *testing.T) {
	if os.Getenv("NABD_PROBE_CHILD") == "1" {
		time.Sleep(60 * time.Second)
		return
	}
	tok, err := os.ReadFile("token.txt")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(exe, "-test.run=^TestHold$/nabdtok"+strings.TrimSpace(string(tok)))
	c.Env = []string{"NABD_PROBE_CHILD=1"}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("ready.txt", []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Second)
}
`

func writeProbePackage(t *testing.T, workspace, dir, file, src string) {
	t.Helper()
	p := filepath.Join(workspace, dir)
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, file), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
}

func prepareProbeModule(t *testing.T, workspace string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module nabdprobe\n\ngo 1.21\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runGoVerifyOnce(ctx context.Context, t *testing.T, r *Registry, pkg string) string {
	t.Helper()
	args := json.RawMessage(fmt.Sprintf(`{"pkg":%q}`, pkg))
	approval, err := r.Approve("go_verify", args)
	if err != nil {
		t.Fatalf("approve go_verify %s: %v", pkg, err)
	}
	return r.RunApproved(ctx, "go_verify", args, approval)
}

// hostProcessesMatching returns host PIDs whose command line contains any of
// the needles. /proc/<pid>/cmdline is world-readable for same-user processes,
// including those inside a user namespace.
func hostProcessesMatching(needles ...string) []string {
	entries, _ := os.ReadDir("/proc")
	var found []string
	self := strconv.Itoa(os.Getpid())
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil || e.Name() == self {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmd := strings.ReplaceAll(string(raw), "\x00", " ")
		for _, n := range needles {
			if strings.Contains(cmd, n) {
				found = append(found, e.Name())
				break
			}
		}
	}
	return found
}

func TestGoVerifySandboxConfinesFilesystemPrivilegesAndEnvironment(t *testing.T) {
	t.Setenv("NABD_SECRET_MARKER", "must-not-reach-the-sandbox")
	r, workspace := sandboxGoVerifySetup(t)
	prepareProbeModule(t, workspace)
	writeProbePackage(t, workspace, "fsprobe", "fs_test.go", probeFS)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	out := runGoVerifyOnce(ctx, t, r, "./fsprobe")
	if !strings.Contains(out, "PASS") {
		t.Fatalf("go_verify probe did not pass: %s", out)
	}
	raw, err := os.ReadFile(filepath.Join(workspace, "fsprobe", "fs-report.txt"))
	if err != nil {
		t.Fatalf("no probe report: %v\n%s", err, out)
	}
	report := string(raw)

	if !strings.Contains(report, "ALLOWED write-workspace") {
		t.Errorf("the writable workspace must stay writable: %s", report)
	}
	if got, err := os.ReadFile(filepath.Join(workspace, "fsprobe", "ws-write.txt")); err != nil || string(got) != "inside" {
		t.Errorf("a workspace write inside the sandbox did not persist on the host: %v", err)
	}
	if strings.Contains(report, "VISIBLE-DOTFILE") {
		t.Errorf("user dotfiles are visible inside the sandbox: %s", report)
	}
	for _, p := range []string{"/etc/passwd", "/etc/hostname", "/root", "/var", "/proc/1/root/etc/passwd"} {
		if !strings.Contains(report, "HIDDEN "+p) {
			t.Errorf("host path %s is visible inside the sandbox: %s", p, report)
		}
	}
	if strings.Contains(report, "ENVLEAK") {
		t.Errorf("a host environment secret reached the sandbox: %s", report)
	}
	if !strings.Contains(report, "STATUS CapEff: 0000000000000000") {
		t.Errorf("the sandboxed process holds effective capabilities: %s", report)
	}

	// Writes that target "..", a symlink to "..", or /tmp land in bubblewrap's
	// private tmpfs and must never appear on the host.
	hostLeaks := []string{
		filepath.Join(filepath.Dir(workspace), "parent-escape.txt"),
		filepath.Join(filepath.Dir(workspace), "symlink-escape.txt"),
		filepath.Join(workspace, "parent-escape.txt"),
		"/parent-escape.txt", "/symlink-escape.txt", "/tmp/nabd-fsprobe-tmp",
		filepath.Join(os.TempDir(), "nabd-fsprobe-tmp"),
	}
	for _, p := range hostLeaks {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("sandboxed write escaped to the host: %s", p)
		}
	}
	t.Logf("sandbox status lines: %s", strings.Join(grepLines(report, "STATUS "), "; "))
}

func grepLines(s, prefix string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, prefix) {
			out = append(out, strings.TrimPrefix(l, prefix))
		}
	}
	return out
}

func TestGoVerifySandboxEnforcesProcessLimit(t *testing.T) {
	r, workspace := sandboxGoVerifySetup(t)
	prepareProbeModule(t, workspace)
	writeProbePackage(t, workspace, "nproc", "np_test.go", probeNProc)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	out := runGoVerifyOnce(ctx, t, r, "./nproc")
	raw, err := os.ReadFile(filepath.Join(workspace, "nproc", "nproc-report.txt"))
	if err != nil {
		t.Fatalf("no process-limit report: %v\n%s", err, out)
	}
	report := string(raw)
	started := 0
	for _, l := range grepLines(report, "STARTED ") {
		started, _ = strconv.Atoi(strings.TrimSpace(l))
	}
	if started >= 300 {
		t.Fatalf("a fork bomb of 300 children was not constrained: %s", report)
	}
	if !strings.Contains(report, "FIRSTERR ") || strings.TrimSpace(grepLines(report, "FIRSTERR ")[0]) == "" {
		t.Fatalf("spawning stopped without a start error: %s", report)
	}
	if started > 64 {
		t.Errorf("started %d children, above the configured limit of 64", started)
	}
	t.Logf("children started before the limit hit: %d (%s)", started, strings.TrimSpace(report))
	time.Sleep(500 * time.Millisecond)
	if left := hostProcessesMatching(workspace); len(left) > 0 {
		t.Errorf("processes from the sandbox are still running: %v", left)
	}
}

func TestGoVerifySandboxEnforcesMemoryLimit(t *testing.T) {
	r, workspace := sandboxGoVerifySetup(t)
	prepareProbeModule(t, workspace)
	writeProbePackage(t, workspace, "memhog", "mem_test.go", probeMem)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	out := runGoVerifyOnce(ctx, t, r, "./memhog")
	if _, err := os.Stat(filepath.Join(workspace, "memhog", "mem-done.txt")); err == nil {
		t.Fatalf("the probe allocated 8 GiB without hitting the limit: %s", out)
	}
	if strings.Contains(out, "PASS") && !strings.Contains(out, "FAIL") {
		t.Fatalf("go_verify reported success for a memory hog: %s", out)
	}
	raw, err := os.ReadFile(filepath.Join(workspace, "memhog", "mem-progress.txt"))
	if err != nil {
		t.Fatalf("probe made no progress, so the limit test proves nothing: %v\n%s", err, out)
	}
	mib, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	limitMiB := int(sandbox.DefaultMemoryLimit() >> 20)
	if mib <= 0 || mib > limitMiB {
		t.Errorf("allocated %d MiB, outside (0, %d] MiB", mib, limitMiB)
	}
	t.Logf("allocation stopped at %d MiB of a %d MiB limit", mib, limitMiB)
}

// TestGoVerifySandboxCancellationKillsTheWholeTree cancels a real sandboxed
// run that holds a grandchild and proves nothing from the sandbox survives. A
// positive control first proves the host scan can see the token-bearing child.
func TestGoVerifySandboxCancellationKillsTheWholeTree(t *testing.T) {
	r, workspace := sandboxGoVerifySetup(t)
	prepareProbeModule(t, workspace)
	writeProbePackage(t, workspace, "cancelprobe", "cancel_test.go", probeCancel)
	token := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := os.WriteFile(filepath.Join(workspace, "cancelprobe", "token.txt"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan string, 1)
	go func() { done <- runGoVerifyOnce(ctx, t, r, "./cancelprobe") }()

	ready := filepath.Join(workspace, "cancelprobe", "ready.txt")
	deadline := time.Now().Add(120 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("the sandboxed probe never became ready; output: %s", <-done)
		}
		time.Sleep(100 * time.Millisecond)
	}
	before := hostProcessesMatching("nabdtok"+token, workspace)
	if len(before) < 1 {
		cancel()
		<-done
		t.Fatalf("positive control failed: host scan found %v, expected the token-bearing child to be visible", before)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("go_verify did not return within 30s of cancellation")
	}
	var left []string
	for i := 0; i < 100; i++ {
		if left = hostProcessesMatching("nabdtok"+token, workspace); len(left) == 0 {
			t.Logf("tree of %d processes was gone %dms after cancellation returned", len(before), i*100)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("processes survived cancellation: %v", left)
}

// TestGoVerifyFailsClosedWhenBubblewrapDisappears proves that losing bwrap
// after configuration never degrades to an unsandboxed run.
func TestGoVerifyFailsClosedWhenBubblewrapDisappears(t *testing.T) {
	r, workspace := sandboxGoVerifyPrepare(t)
	prepareProbeModule(t, workspace)
	writeProbePackage(t, workspace, "fsprobe", "fs_test.go", probeFS)

	// Bubblewrap is no longer discovered through PATH. Losing it is simulated
	// by an explicit selection of a path that does not exist; there must be no
	// fallback to the default locations or to PATH.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("NABD_BWRAP_PATH", filepath.Join(t.TempDir(), "bwrap-gone"))
	if err := r.EnableExecution(context.Background()); err == nil {
		t.Fatal("EnableExecution succeeded without bubblewrap on PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := json.RawMessage(`{"pkg":"./fsprobe"}`)
	approval, err := r.Approve("go_verify", args)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	out := r.RunApproved(ctx, "go_verify", args, approval)
	if !strings.Contains(out, "Error") {
		t.Errorf("go_verify did not fail closed without a sandbox: %s", out)
	}
	if _, err := os.Stat(filepath.Join(workspace, "fsprobe", "fs-report.txt")); err == nil {
		t.Fatal("project code ran without a sandbox")
	}
}

// TestGoVerifyFailsClosedForMissingAndUntrustedBwrap covers both ways the
// administrative selection can go wrong: the file is absent, or it exists but
// fails the trust policy. In neither case may EnableExecution succeed, may a
// different bwrap be used, or may go_verify run project code.
func TestGoVerifyFailsClosedForMissingAndUntrustedBwrap(t *testing.T) {
	realBwrap := ""
	for _, c := range []string{"/usr/bin/bwrap", "/bin/bwrap"} {
		if resolved, err := filepath.EvalSymlinks(c); err == nil {
			realBwrap = resolved
			break
		}
	}
	if realBwrap == "" {
		t.Skip("no system bubblewrap to copy for the untrusted case")
	}
	data, err := os.ReadFile(realBwrap)
	if err != nil {
		t.Fatal(err)
	}
	untrusted := filepath.Join(t.TempDir(), "bwrap")
	if err := os.WriteFile(untrusted, data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(untrusted, 0o777); err != nil { // world-writable: never trusted
		t.Fatal(err)
	}
	cases := map[string]string{
		"missing":   filepath.Join(t.TempDir(), "bwrap-gone"),
		"untrusted": untrusted,
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			r, workspace := sandboxGoVerifyPrepare(t)
			prepareProbeModule(t, workspace)
			writeProbePackage(t, workspace, "fsprobe", "fs_test.go", probeFS)
			t.Setenv("NABD_BWRAP_PATH", path)

			err := r.EnableExecution(context.Background())
			if err == nil {
				t.Fatal("security failure: EnableExecution succeeded with an unusable bwrap selection")
			}
			if !errors.Is(err, sandbox.ErrUnavailable) {
				t.Fatalf("error = %v, want sandbox.ErrUnavailable", err)
			}
			args := json.RawMessage(`{"pkg":"./fsprobe"}`)
			approval, aerr := r.Approve("go_verify", args)
			if aerr != nil {
				t.Fatalf("approve: %v", aerr)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if out := r.RunApproved(ctx, "go_verify", args, approval); !strings.Contains(out, "Error") {
				t.Errorf("go_verify did not fail closed: %s", out)
			}
			if _, err := os.Stat(filepath.Join(workspace, "fsprobe", "fs-report.txt")); err == nil {
				t.Fatal("security failure: project code ran without a trusted sandbox")
			}
		})
	}
}

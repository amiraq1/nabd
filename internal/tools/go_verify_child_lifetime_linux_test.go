//go:build linux

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// probeChildLifetime spawns a detached (setsid) child that reports readiness,
// waits for a host-created trigger, and then writes late.txt. The parent test
// returns success as soon as the child is ready, so the host can test whether
// the child survives a successful go_verify command and can still write to the
// workspace after the command has returned.
const probeChildLifetime = `package lifetime

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDetachedChildLifetime(t *testing.T) {
	if os.Getenv("NABD_LIFETIME_CHILD") == "1" {
		if err := os.WriteFile("ready.txt", []byte("ready"), 0o600); err != nil {
			_ = os.WriteFile("child-error.txt", []byte("ready: "+err.Error()), 0o600)
			return
		}
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat("trigger.txt"); err == nil {
				if err := os.WriteFile("late.txt", []byte("late-write"), 0o600); err != nil {
					_ = os.WriteFile("late-error.txt", []byte(err.Error()), 0o600)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		_ = os.WriteFile("late-timeout.txt", []byte("no trigger"), 0o600)
		return
	}
	tokenBytes, err := os.ReadFile("token.txt")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(exe, "-test.run=^TestDetachedChildLifetime$")
	c.Args[0] = exe + "#nabdlifetime" + strings.TrimSpace(string(tokenBytes))
	c.Env = append(os.Environ(), "NABD_LIFETIME_CHILD=1")
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	c.Stdin, c.Stdout, c.Stderr = nil, nil, nil
	if err := c.Start(); err != nil {
		t.Fatalf("start detached child: %v", err)
	}
	if err := os.WriteFile("child.pid", []byte(strconv.Itoa(c.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat("ready.txt"); err == nil {
			return
		}
		if time.Now().After(deadline) {
			_ = c.Process.Kill()
			t.Fatal("detached child did not become ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
`

func prepareChildLifetimeProbe(t *testing.T, workspace, token string) string {
	t.Helper()
	prepareProbeModule(t, workspace)
	writeProbePackage(t, workspace, "lifetime", "lifetime_test.go", probeChildLifetime)
	pkgDir := filepath.Join(workspace, "lifetime")
	if err := os.WriteFile(filepath.Join(pkgDir, "token.txt"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return pkgDir
}

// killLifetimeProcesses guarantees no detached fixture process outlives a
// test, including on failure paths.
func killLifetimeProcesses(t *testing.T, needle string) {
	t.Helper()
	t.Cleanup(func() {
		for i := 0; i < 100; i++ {
			pids := hostProcessesMatching(needle)
			if len(pids) == 0 {
				return
			}
			for _, raw := range pids {
				pid, err := strconv.Atoi(raw)
				if err == nil {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

// TestGoVerifySandboxDetachedChildCannotWriteAfterReturn is the sandboxed
// lifetime check: a setsid child is running and has written ready.txt before
// go_verify returns success, but after return it must be gone and must never
// perform the late workspace write.
func TestGoVerifySandboxDetachedChildCannotWriteAfterReturn(t *testing.T) {
	r, workspace := sandboxGoVerifySetup(t)
	token := strconv.FormatInt(time.Now().UnixNano(), 36)
	needle := "nabdlifetime" + token
	killLifetimeProcesses(t, needle)
	pkgDir := prepareChildLifetimeProbe(t, workspace, token)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	out := runGoVerifyOnce(ctx, t, r, "./lifetime")
	if !strings.Contains(out, "PASS") || strings.Contains(out, "FAIL") {
		t.Fatalf("sandboxed lifetime probe did not pass: %s", out)
	}
	if _, err := os.Stat(filepath.Join(pkgDir, "ready.txt")); err != nil {
		t.Fatalf("positive control failed: detached child never wrote ready.txt: %v", err)
	}

	// Namespace teardown must remove the detached child before the command
	// result is accepted. Allow a short reap window for /proc visibility.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if left := hostProcessesMatching(needle); len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("detached child survived successful go_verify return: %v", hostProcessesMatching(needle))
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Even after an explicit trigger is placed in the workspace, a detached
	// child must not have a way to perform the late write.
	if err := os.WriteFile(filepath.Join(pkgDir, "trigger.txt"), []byte("trigger"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(pkgDir, "late.txt")); err == nil {
		t.Fatal("security failure: detached child wrote to the workspace after go_verify returned")
	}
	if left := hostProcessesMatching(needle); len(left) != 0 {
		t.Fatalf("detached child reappeared or remained alive: %v", left)
	}
	t.Logf("sandboxed go_verify returned PASS; ready.txt existed, no detached child survived, late.txt absent after trigger")
}

// TestGoVerifyRawPathDetachedChildWritesAfterReturn is the positive control for
// the probe on the test-only non-isolated path (allowUnsandboxedForTest; the
// production path fails closed without a proven sandbox). It documents that a
// setsid child escapes the process-group cleanup and can write after a
// successful command return when isolation is absent.
func TestGoVerifyRawPathDetachedChildWritesAfterReturn(t *testing.T) {
	workspace := t.TempDir()
	r := mustRegistry(t, workspace)
	r.allowUnsandboxedForTest = true
	token := strconv.FormatInt(time.Now().UnixNano(), 36)
	needle := "nabdlifetime" + token
	killLifetimeProcesses(t, needle)
	pkgDir := prepareChildLifetimeProbe(t, workspace, token)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	out := runGoVerifyOnce(ctx, t, r, "./lifetime")
	if !strings.Contains(out, "PASS") || strings.Contains(out, "FAIL") {
		t.Fatalf("raw lifetime probe did not pass: %s", out)
	}
	if _, err := os.Stat(filepath.Join(pkgDir, "ready.txt")); err != nil {
		t.Fatalf("positive control failed: detached child never wrote ready.txt: %v", err)
	}
	left := hostProcessesMatching(needle)
	if len(left) == 0 {
		t.Fatalf("positive control failed: setsid child did not survive raw go_verify return")
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "trigger.txt"), []byte("trigger"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(pkgDir, "late.txt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("raw-path detached child did not write late.txt after trigger; surviving pids=%v", hostProcessesMatching(needle))
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, err := os.ReadFile(filepath.Join(pkgDir, "late.txt"))
	if err != nil || string(data) != "late-write" {
		t.Fatalf("unexpected late write: data=%q err=%v", data, err)
	}
	t.Logf("raw (unsandboxed, test-only) go_verify returned PASS while detached child survived and wrote late.txt; pids=%v", left)
}

//go:build linux && (amd64 || arm64)

package tools

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// failingWriter makes the exec stderr copy goroutine fail, which surfaces as a
// non-ExitError from cmd.Wait.
type failingWriter struct{}

var errStderrSink = errors.New("stderr sink failed")

func (failingWriter) Write([]byte) (int, error) { return 0, errStderrSink }

// TestSandboxMCPProcessPropagatesWaitError closes the "ignored cmd.Wait error"
// half of NB-MCP-01: watch used to discard it, so a failure while reaping the
// server was reported as a clean shutdown.
func TestSandboxMCPProcessPropagatesWaitError(t *testing.T) {
	old := mcpProcessStderrHook
	mcpProcessStderrHook = func() io.Writer { return failingWriter{} }
	t.Cleanup(func() { mcpProcessStderrHook = old })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.Command("/bin/sh", "-c", "echo boom >&2")
	p, stdin, stdout, err := startMCPProcessWithCmd(ctx, execProc{cmd})
	if err != nil {
		t.Skipf("cannot start /bin/sh: %v", err)
	}
	defer stdin.Close()
	defer stdout.Close()
	time.Sleep(300 * time.Millisecond) // the child exits by itself with status 0
	err = p.closeAndWait()
	if err == nil || !errors.Is(err, errStderrSink) {
		t.Fatalf("closeAndWait() = %v, want it to carry the Wait error %v", err, errStderrSink)
	}
}

// TestSandboxMCPProcessClosesPipesOnCleanup closes the "pipe descriptors" half
// of NB-MCP-01: closeAndWait must release both parent-side pipe ends itself, so
// a caller that forgets (or an early return) cannot leak descriptors.
func TestSandboxMCPProcessClosesPipesOnCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p, stdin, stdout, err := startMCPProcessWithCmd(ctx, execProc{exec.Command("/bin/sleep", "30")})
	if err != nil {
		t.Skipf("cannot start /bin/sleep: %v", err)
	}
	if err := p.closeAndWait(); err != nil {
		t.Fatalf("closeAndWait: %v", err)
	}
	if _, err := stdin.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stdin write after cleanup = %v, want os.ErrClosed", err)
	}
	if _, err := stdout.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stdout read after cleanup = %v, want os.ErrClosed", err)
	}
}

// liveProcessesMentioning returns the PIDs whose command line contains marker.
func liveProcessesMentioning(marker string) []string {
	entries, _ := os.ReadDir("/proc")
	var pids []string
	for _, e := range entries {
		if e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		if strings.Contains(string(raw), marker) {
			pids = append(pids, e.Name())
		}
	}
	return pids
}

func requireNoProcessesMentioning(t *testing.T, marker string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		left := liveProcessesMentioning(marker)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("processes survived cleanup: %v", left)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

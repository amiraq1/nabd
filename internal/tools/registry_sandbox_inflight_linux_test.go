//go:build linux && !android

package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/amiraq1/nabd/internal/sandbox"
)

// TestRegistryCloseDoesNotBreakInflightSandboxCommand runs the real sandboxed
// go_verify command builder, closes the registry (and with it the backend)
// before the command starts, and requires the command to still run with the
// descriptors it already owns. Registry.Close does not wait for operations:
// the ownership model makes waiting unnecessary.
func TestRegistryCloseDoesNotBreakInflightSandboxCommand(t *testing.T) {
	r, workspace := sandboxGoVerifySetup(t)
	prepareProbeModule(t, workspace)
	writeProbePackage(t, workspace, "okprobe", "ok_test.go", "package okprobe\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")

	cmd, err := r.goVerifyCommand(context.Background(), "./okprobe")
	if err != nil {
		t.Fatal(err)
	}
	defer cmd.close()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	out := newBoundedOutput(maxVerifyOutputBytes)
	if err := cmd.setOutput(out); err != nil {
		t.Fatal(err)
	}
	if err := cmd.run(); err != nil {
		head, _, tail := out.segments()
		t.Fatalf("an in-flight sandboxed command failed after Registry.Close: %v\n%s\n%s", err, head, tail)
	}
	if r.currentSandbox() != nil {
		t.Fatal("registry still exposes a backend after Close")
	}
}

// TestRegistryDisableExecutionConcurrentWithGoVerify runs the real sandboxed
// go_verify while execution is disabled concurrently, released by a barrier.
// Every outcome must be either a completed sandboxed run or a closed-gate
// error; nothing may run unsandboxed and nothing may race (run under -race).
// This covers the sandbox part of Registry shutdown; the rest of
// Registry.Close (workspace root, browser) is not concurrent-safe by design.
func TestRegistryDisableExecutionConcurrentWithGoVerify(t *testing.T) {
	for i := 0; i < 4; i++ {
		r, workspace := sandboxGoVerifySetup(t)
		prepareProbeModule(t, workspace)
		writeProbePackage(t, workspace, "okprobe", "ok_test.go", "package okprobe\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")
		gate := make(chan struct{})
		var out string
		var runErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			<-gate
			out, runErr = r.runGoVerify(context.Background(), "./okprobe", 120*time.Second)
		}()
		close(gate)
		if err := r.closeExecution(); err != nil {
			t.Fatal(err)
		}
		<-done
		switch {
		case runErr != nil:
			if !strings.Contains(runErr.Error(), "disabled") && !errors.Is(runErr, sandbox.ErrUnavailable) {
				t.Fatalf("iteration %d: unexpected failure %v", i, runErr)
			}
		case !strings.HasPrefix(strings.TrimSpace(out), "PASS") && !strings.Contains(out, "PASS"):
			t.Fatalf("iteration %d: run completed without a passing sandboxed result: %s", i, out)
		}
		if r.currentSandbox() != nil {
			t.Fatal("execution still enabled after closeExecution")
		}
	}
}

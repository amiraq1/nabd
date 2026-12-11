//go:build linux && (amd64 || arm64)

package tools

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runSandboxMCPScenario runs one approved mcp_call against a probe server in
// the given mode and returns the tool output and the probe directory, which is
// unique per test and appears in every process command line the probe starts.
func runSandboxMCPScenario(t *testing.T, mode string, cancelAfter time.Duration) (out, marker string) {
	t.Helper()
	r, args, server := sandboxMCPSetup(t, mode)
	identity, err := r.MCPIdentity("probe")
	if err != nil {
		t.Fatal(err)
	}
	approval, err := r.ApproveWithIdentity("mcp_call", args, identity)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if cancelAfter > 0 {
		time.AfterFunc(cancelAfter, cancel)
	}
	done := make(chan string, 1)
	go func() { done <- r.RunApproved(ctx, "mcp_call", args, approval) }()
	select {
	case out = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("mcp_call did not return within the test budget")
	}
	return out, filepath.Dir(server)
}

// (a) Natural completion leaves nothing behind.
func TestSandboxMCPNaturalExitLeavesNoProcesses(t *testing.T) {
	out, marker := runSandboxMCPScenario(t, "env", 0)
	if strings.Contains(out, "Error:") {
		t.Fatalf("natural call failed: %s", out)
	}
	requireNoProcessesMentioning(t, marker)
}

// (b) Cancelling in the middle of a streamed response yields no partial output
// and leaves no process or descriptor behind.
func TestSandboxMCPCancelMidStreamRejectsPartialResponse(t *testing.T) {
	out, marker := runSandboxMCPScenario(t, "streamhang", 1500*time.Millisecond)
	if !strings.Contains(out, "Error:") || !strings.Contains(out, "canceled") {
		t.Fatalf("cancellation was not reported as an error: %q", out)
	}
	if strings.Contains(out, "PARTIAL-STREAM-MUST-NOT-SURFACE") {
		t.Fatalf("partial response surfaced to the caller: %q", out)
	}
	requireNoProcessesMentioning(t, marker)
}

// (c) A server that exits while a child keeps stdout open must not leave the
// orphan running or keep the call blocked until the 60 s timeout.
func TestSandboxMCPOrphanChildIsKilled(t *testing.T) {
	start := time.Now()
	out, marker := runSandboxMCPScenario(t, "earlyexit", 0)
	if !strings.Contains(out, "Error:") {
		t.Fatalf("server that never answered was reported as success: %q", out)
	}
	if elapsed := time.Since(start); elapsed > 25*time.Second {
		t.Fatalf("call stayed blocked on the orphan's stdout for %v", elapsed)
	}
	requireNoProcessesMentioning(t, marker)
}

// (d) A response above the 1 MiB wire limit is rejected whole.
func TestSandboxMCPOversizedResponseIsRejected(t *testing.T) {
	out, marker := runSandboxMCPScenario(t, "large", 0)
	if !strings.Contains(out, "Error:") || !strings.Contains(out, "1 MiB wire limit") {
		t.Fatalf("oversized response was not rejected: %.200q", out)
	}
	if strings.Contains(out, "XXXXXXXX") {
		t.Fatal("part of the oversized response reached the caller")
	}
	requireNoProcessesMentioning(t, marker)
}

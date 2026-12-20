//go:build linux && !android

package tools

import (
	"context"
	"testing"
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

//go:build linux && !android

// Package regress holds a black-box regression test that uses only the public
// sandbox API, so the very same file can be run against the audited baseline
// commit (expecting the weakness to reproduce) and against the fixed tree
// (expecting it to be gone). NABD_REGRESSION_MODE selects the expectation and
// defaults to the secure one.
package regress

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/amiraq1/nabd/internal/sandbox"
)

// The fake records that it ran and then prints the string the baseline proof
// accepted as success.
const fakeBwrap = `package main

import (
	"os"
	"path/filepath"
)

func main() {
	if exe, err := os.Executable(); err == nil {
		_ = os.WriteFile(filepath.Join(filepath.Dir(exe), "spawned"), []byte("x"), 0o600)
	}
	os.Stdout.WriteString("sandbox-proof-ok\n")
}
`

func goBuild(t *testing.T, out string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", append([]string{"build", "-trimpath", "-o", out}, args...)...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("test setup: go build %v: %v: %s", args, err, b)
	}
}

func TestFakeBwrapOnPATH(t *testing.T) {
	mode := os.Getenv("NABD_REGRESSION_MODE")
	if mode == "" {
		mode = "phase-a"
	}
	if mode != "baseline" && mode != "phase-a" {
		t.Fatalf("unknown NABD_REGRESSION_MODE %q", mode)
	}

	planted := t.TempDir()
	src := filepath.Join(t.TempDir(), "fake.go")
	if err := os.WriteFile(src, []byte(fakeBwrap), 0o600); err != nil {
		t.Fatal(err)
	}
	goBuild(t, filepath.Join(planted, "bwrap"), src)
	marker := filepath.Join(planted, "spawned")

	helpers := t.TempDir()
	limiter := filepath.Join(helpers, "nabd-limit")
	probe := filepath.Join(helpers, "nabd-sandbox-probe")
	goBuild(t, limiter, "../../../cmd/nabd-limit")
	goBuild(t, probe, "../../../cmd/nabd-sandbox-probe")
	sandbox.SetHelpersForTesting(limiter, probe)
	t.Cleanup(func() { sandbox.SetHelpersForTesting("", "") })

	t.Setenv("PATH", planted+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("NABD_BWRAP_PATH", "")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b := sandbox.Current()
	available := b.Available()
	var proveErr error
	if available {
		proveErr = b.Prove(ctx)
	}
	_, spawnErr := os.Stat(marker)
	spawned := spawnErr == nil
	t.Logf("mode=%s available=%v prove_err=%v fake_executed=%v", mode, available, proveErr, spawned)

	switch mode {
	case "baseline":
		// The weakness: the PATH-planted fake is selected, executed, and its
		// fixed output opens the proof gate.
		if !available || !spawned || proveErr != nil {
			t.Fatalf("baseline did not reproduce the weakness (available=%v fake_executed=%v prove_err=%v)", available, spawned, proveErr)
		}
		t.Log("BASELINE: VULNERABLE BEHAVIOUR DETECTED (planted fake bwrap was chosen, executed, and accepted as proof)")
	case "phase-a":
		if spawned {
			t.Fatal("security failure: the PATH-planted fake bwrap was executed")
		}
		// The fake must never have decided anything. Whatever the real system
		// provides, a gate decision is only acceptable if the fake did not run.
		if _, err := sandbox.Enabled(ctx, true); err != nil {
			t.Logf("gate closed: %v", err)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("security failure: the PATH-planted fake bwrap ran while the gate was evaluated")
		}
		t.Log("PHASE_A: FAKE BWRAP REJECTED (not selected, not executed)")
	}
}

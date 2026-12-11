//go:build windows

// Package safefstest simulates the Windows directory-swap race for regression
// tests in packages that open files through internal/safefs. It is imported by
// tests only.
package safefstest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/amiraq1/nabd/internal/safefs"
)

// SwapOnVerify arranges that the first time safefs verifies the directory
// victim, victim is renamed to victim+"_old" and replaced by a directory
// junction to target. That is the attacker move the check must survive: the
// verified handle is still held, and the next open by path resolves through the
// junction. The returned function reports whether the swap happened, so a test
// can fail when it does not exercise the race. The test is skipped when a
// junction cannot be created.
func SwapOnVerify(t testing.TB, victim, target string) (swapped func() bool) {
	t.Helper()
	var done atomic.Bool
	want := filepath.Clean(victim)
	restore := safefs.SetAfterDirVerifiedHookForTest(func(p string) {
		if !strings.EqualFold(filepath.Clean(p), want) || !done.CompareAndSwap(false, true) {
			return
		}
		if err := os.Rename(victim, victim+"_old"); err != nil {
			t.Errorf("cannot rename %s: %v", victim, err)
			return
		}
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", victim, target).CombinedOutput(); err != nil {
			t.Errorf("cannot create junction: %v: %s", err, out)
		}
	})
	t.Cleanup(restore)
	// Probe once so an environment without junction support skips instead of
	// failing the real assertion.
	probe := filepath.Join(t.TempDir(), "probe")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", probe, target).CombinedOutput(); err != nil {
		t.Skipf("cannot create a junction here: %v: %s", err, out)
	}
	_ = os.Remove(probe)
	return done.Load
}

//go:build linux && !android

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Ownership model under test (A-11, A-14):
//   - The backend owns the verified bubblewrap and helper descriptors. Only
//     Backend.Close releases them, under b.mu exclusively.
//   - Every Command owns private duplicates of the backend descriptors it uses
//     plus its own per-call target descriptor. The Command releases them under
//     its own mutex when Start returns, or in Close if it is never started.
//   - Nothing is closed by context cancellation.
// Consequently Backend.Close cannot invalidate an existing Command, a Command
// cannot close a backend descriptor, and no close can race with Cmd.Start.

// programReadFD4 stands in for bwrap: it prints what it can read from the
// inherited descriptor 4.
const programReadFD4 = `package main

import (
	"fmt"
	"io"
	"os"
)

func main() {
	f := os.NewFile(4, "inherited")
	b, err := io.ReadAll(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	fmt.Print(string(b))
}
`

// programIdentity stands in for bwrap: it prints a fixed marker. Built twice
// with different markers to tell executables apart.
const programIdentity = `package main

import (
	"fmt"
	"os"
	"time"
)

var marker = "unset"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "sleep" {
		time.Sleep(1500 * time.Millisecond)
	}
	fmt.Print(marker)
}
`

func assertBackendFDsOpen(t *testing.T, b *linuxBackend) {
	t.Helper()
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.exe == nil {
		t.Fatal("backend lost its verified bwrap")
	}
	files := []*os.File{b.exe.f}
	for _, h := range b.helpers {
		files = append(files, h.f)
	}
	for _, f := range files {
		if _, err := f.Stat(); err != nil {
			t.Fatalf("security failure: a backend-owned descriptor (%s) was closed: %v", f.Name(), err)
		}
	}
}

func lifecycleBackend(t *testing.T, bwrapSrc string) (*linuxBackend, string) {
	t.Helper()
	limiter, probe := helpersFor(t)
	fake := buildProgram(t, t.TempDir(), "bwrap", bwrapSrc, "")
	cfg := testConfig(fake)
	cfg.limiter = limiter
	return newTestBackend(t, cfg), probe
}

func smallProfile(t *testing.T) Profile {
	return Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}
}

func TestSandboxFDLifecycleChildKeepsInheritedFD(t *testing.T) {
	b, _ := lifecycleBackend(t, programReadFD4)
	extra, err := os.CreateTemp(t.TempDir(), "payload")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := extra.WriteString("payload-from-parent"); err != nil {
		t.Fatal(err)
	}
	if _, err := extra.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	b.mu.RLock()
	cmd := b.fdCommandLocked(context.Background(), nil, extra)
	b.mu.RUnlock()
	var out bytes.Buffer
	if err := cmd.SetStdout(&out); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Start released the parent's copy; the child's duplicate must stay valid.
	if cmd.ownedCount() != 0 {
		t.Fatalf("Start returned with %d parent descriptors still owned", cmd.ownedCount())
	}
	if _, err := extra.Stat(); err == nil {
		t.Fatal("the parent copy of the per-command descriptor was not released by Start")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child failed: %v", err)
	}
	if out.String() != "payload-from-parent" {
		t.Fatalf("child read %q through its inherited descriptor", out.String())
	}
	assertBackendFDsOpen(t, b)
}

func TestSandboxFDLifecycleStartFailureLeavesBackendIntact(t *testing.T) {
	b, _ := lifecycleBackend(t, programOriginal)
	before := openFDCount(t)
	for i := 0; i < 25; i++ {
		b.mu.RLock()
		cmd := b.fdCommandLocked(context.Background(), nil)
		b.mu.RUnlock()
		cmd.cmd.Dir = filepath.Join(t.TempDir(), "does-not-exist")
		if err := cmd.Start(); err == nil {
			t.Fatal("Start was expected to fail")
		}
		if cmd.ownedCount() != 0 {
			t.Fatal("a failed Start kept its descriptors")
		}
		if err := cmd.Start(); err == nil {
			t.Fatal("a Command must not be startable twice")
		}
	}
	if got := openFDCount(t); got > before {
		t.Fatalf("descriptors leaked by failed starts: before=%d after=%d", before, got)
	}
	assertBackendFDsOpen(t, b)
}

func TestSandboxFDLifecycleCancelBeforeStart(t *testing.T) {
	b, _ := lifecycleBackend(t, programOriginal)
	before := openFDCount(t)
	for i := 0; i < 25; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		b.mu.RLock()
		cmd := b.fdCommandLocked(ctx, nil)
		b.mu.RUnlock()
		err := cmd.Start()
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("Start with a cancelled context = %v, want context.Canceled", err)
		}
		if cmd.Process() != nil {
			t.Fatal("a process was started with a cancelled context")
		}
	}
	if got := openFDCount(t); got > before {
		t.Fatalf("descriptors leaked: before=%d after=%d", before, got)
	}
	assertBackendFDsOpen(t, b)
}

// TestSandboxFDLifecycleCancellationDuringStart releases the cancel and the
// Start at the same instant through a barrier, many times. Under -race any
// close of a descriptor that Start is reading would be reported.
func TestSandboxFDLifecycleCancellationDuringStart(t *testing.T) {
	b, probe := lifecycleBackend(t, programOriginal)
	for i := 0; i < 60; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cmd, err := b.Wrap(ctx, smallProfile(t), probe)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		gate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			cancel()
		}()
		close(gate)
		if err := cmd.Start(); err == nil {
			_ = cmd.Wait()
		}
		wg.Wait()
		cancel()
	}
	assertBackendFDsOpen(t, b)
}

func TestSandboxFDLifecycleCancellationAfterStart(t *testing.T) {
	b, _ := lifecycleBackend(t, programOriginal)
	ctx, cancel := context.WithCancel(context.Background())
	b.mu.RLock()
	cmd := b.fdCommandLocked(ctx, []string{"sleep"})
	b.mu.RUnlock()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := cmd.Wait(); err == nil {
		t.Fatal("a cancelled running command reported success")
	}
	assertBackendFDsOpen(t, b)
}

// TestSandboxFDLifecycleAbandonedCommandsReleasedByClose: a Command that is
// never started holds its descriptors until Close, which releases them
// deterministically and is idempotent.
func TestSandboxFDLifecycleAbandonedCommandsReleasedByClose(t *testing.T) {
	b, probe := lifecycleBackend(t, programOriginal)
	if c, err := b.Wrap(context.Background(), smallProfile(t), probe); err != nil { // prime helper cache
		t.Fatal(err)
	} else {
		_ = c.Close()
	}
	before := openFDCount(t)
	var cmds []*Command
	for i := 0; i < 20; i++ {
		c, err := b.Wrap(context.Background(), smallProfile(t), probe)
		if err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	if during := openFDCount(t); during < before+20*3 {
		t.Fatalf("expected each unstarted Command to own 3 descriptors: before=%d during=%d", before, during)
	}
	for _, c := range cmds {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("second Close must be a no-op: %v", err)
		}
		if err := c.Start(); !errors.Is(err, ErrCommandClosed) {
			t.Fatalf("Start after Close = %v, want ErrCommandClosed", err)
		}
	}
	if got := openFDCount(t); got > before {
		t.Fatalf("Close did not release abandoned commands: before=%d after=%d", before, got)
	}
	assertBackendFDsOpen(t, b)
}

func TestSandboxFDLifecycleCloseIsIdempotent(t *testing.T) {
	limiter, probe := helpersFor(t)
	fake := buildProgram(t, t.TempDir(), "bwrap", programOriginal, "")
	cfg := testConfig(fake)
	cfg.limiter = limiter
	b := newLinuxBackend(cfg)
	if c, err := b.Wrap(context.Background(), smallProfile(t), probe); err != nil {
		t.Fatal(err)
	} else {
		_ = c.Close()
	}
	exe := b.exe.f
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("second Close must be a no-op: %v", err)
	}
	if _, err := exe.Stat(); err == nil {
		t.Fatal("Close did not release the verified bwrap descriptor")
	}
	if _, err := b.Wrap(context.Background(), smallProfile(t), probe); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Wrap after Close = %v, want ErrUnavailable", err)
	}
}

func TestSandboxFDLifecycleRepeatedRunsDoNotLeak(t *testing.T) {
	b, probe := lifecycleBackend(t, programOriginal)
	if cmd, err := b.Wrap(context.Background(), smallProfile(t), probe); err != nil { // prime caches
		t.Fatal(err)
	} else if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	before := openFDCount(t)
	for i := 0; i < 60; i++ {
		switch i % 5 {
		case 0: // normal exit
			cmd, err := b.Wrap(context.Background(), smallProfile(t), probe)
			if err != nil {
				t.Fatal(err)
			}
			if out, err := cmd.Output(); err != nil || !strings.Contains(string(out), "ORIGINAL") {
				t.Fatalf("run %d: %q %v", i, out, err)
			}
		case 1: // Start fails
			cmd, err := b.Wrap(context.Background(), smallProfile(t), probe)
			if err != nil {
				t.Fatal(err)
			}
			cmd.cmd.Dir = filepath.Join(t.TempDir(), "gone")
			if cmd.Start() == nil {
				t.Fatal("Start was expected to fail")
			}
		case 2: // cancelled before Start
			ctx, cancel := context.WithCancel(context.Background())
			cmd, err := b.Wrap(ctx, smallProfile(t), probe)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			cancel()
			_ = cmd.Start()
		case 3: // cancelled right after Start
			ctx, cancel := context.WithCancel(context.Background())
			cmd, err := b.Wrap(ctx, smallProfile(t), probe)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			if cmd.Start() == nil {
				cancel()
				_ = cmd.Wait()
			}
			cancel()
		case 4: // abandoned and closed
			cmd, err := b.Wrap(context.Background(), smallProfile(t), probe)
			if err != nil {
				t.Fatal(err)
			}
			_ = cmd.Close()
		}
	}
	if got := openFDCount(t); got > before {
		t.Fatalf("descriptors accumulate across runs: before=%d after=%d", before, got)
	}
	assertBackendFDsOpen(t, b)
}

func TestSandboxWrapFDLifecycleRaceFree(t *testing.T) {
	b, probe := lifecycleBackend(t, programOriginal)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				ctx, cancel := context.WithCancel(context.Background())
				cmd, err := b.Wrap(ctx, smallProfile(t), probe)
				if err != nil {
					cancel()
					errs <- err
					return
				}
				go cancel()
				_ = cmd.Run()
				cancel()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	assertBackendFDsOpen(t, b)
}

// --- A-14: backend shutdown ---

func TestBackendCloseRejectsNewWraps(t *testing.T) {
	b, probe := lifecycleBackend(t, programOriginal)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := b.Wrap(context.Background(), smallProfile(t), probe); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Wrap after Close = %v, want ErrUnavailable", err)
		}
	}
	if err := b.Prove(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Prove after Close = %v, want ErrUnavailable", err)
	}
}

// Scenario 1: Wrap, Close, Start. The Command owns duplicates, so it runs the
// same verified file it was created with, not an invalid or substituted one.
func TestBackendCloseDoesNotInvalidateUnstartedCommand(t *testing.T) {
	b, probe := lifecycleBackend(t, programOriginal)
	cmd, err := b.Wrap(context.Background(), smallProfile(t), probe)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("a Command created before Close must still run: %v", err)
	}
	if strings.TrimSpace(string(out)) != "ORIGINAL" {
		t.Fatalf("the Command ran %q, not the verified bwrap", out)
	}
}

// Scenario 3: Close while the child runs. The child finishes normally.
func TestBackendCloseWhileCommandRuns(t *testing.T) {
	b, _ := lifecycleBackend(t, programIdentity)
	b.mu.RLock()
	cmd := b.fdCommandLocked(context.Background(), []string{"sleep"})
	b.mu.RUnlock()
	var out bytes.Buffer
	_ = cmd.SetStdout(&out)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the running child was disturbed by backend Close: %v", err)
	}
	if out.String() != "unset" {
		t.Fatalf("unexpected child output %q", out.String())
	}
}

// Scenario 2: Start and Close released together by a barrier, repeatedly.
// freshBackends returns a constructor for independent backends that share
// one set of built helpers, so a test can create many cheaply.
func freshBackends(t *testing.T) (func() *linuxBackend, string) {
	t.Helper()
	limiter, probe := helpersFor(t)
	fake := buildProgram(t, t.TempDir(), "bwrap", programOriginal, "")
	cfg := testConfig(fake)
	cfg.limiter = limiter
	return func() *linuxBackend { return newTestBackend(t, cfg) }, probe
}

func TestBackendCloseConcurrentWithStart(t *testing.T) {
	newB, probe := freshBackends(t)
	for i := 0; i < 40; i++ {
		b := newB()
		cmd, err := b.Wrap(context.Background(), smallProfile(t), probe)
		if err != nil {
			t.Fatal(err)
		}
		gate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			_ = b.Close()
		}()
		close(gate)
		out, err := cmd.Output()
		wg.Wait()
		if err != nil || strings.TrimSpace(string(out)) != "ORIGINAL" {
			t.Fatalf("iteration %d: %q %v", i, out, err)
		}
	}
}

func TestBackendCloseConcurrentWithWrap(t *testing.T) {
	newB, probe := freshBackends(t)
	for i := 0; i < 40; i++ {
		b := newB()
		gate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			_ = b.Close()
		}()
		close(gate)
		cmd, err := b.Wrap(context.Background(), smallProfile(t), probe)
		wg.Wait()
		switch {
		case err != nil:
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("Wrap racing Close failed with %v, want ErrUnavailable", err)
			}
		default:
			out, rerr := cmd.Output()
			if rerr != nil || strings.TrimSpace(string(out)) != "ORIGINAL" {
				t.Fatalf("a Command won against Close but did not run correctly: %q %v", out, rerr)
			}
		}
	}
}

func TestBackendCloseConcurrentWithProve(t *testing.T) {
	limiter, probe := helpersFor(t)
	for i := 0; i < 10; i++ {
		fake := buildProgram(t, t.TempDir(), "bwrap", programOriginal, "")
		cfg := testConfig(fake)
		cfg.limiter, cfg.probe = limiter, probe
		b := newLinuxBackend(cfg)
		gate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			_ = b.Close()
		}()
		close(gate)
		// The fake bwrap cannot produce a valid proof, so Prove must fail,
		// either with ErrUnavailable (Close won) or with a rejected proof.
		if err := b.Prove(context.Background()); err == nil {
			t.Fatal("security failure: Prove succeeded with a fake bwrap")
		}
		wg.Wait()
	}
}

func TestBackendCloseIsIdempotent(t *testing.T) {
	b, _ := lifecycleBackend(t, programOriginal)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := b.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if b.Available() {
		t.Fatal("backend still available after Close")
	}
}

// Scenario 5: the target path is replaced repeatedly while commands are
// active. Each running child keeps the file it was given; no descriptor
// accumulates in the backend.
func TestSandboxTargetReplacementWhileCommandActive(t *testing.T) {
	b, _ := lifecycleBackend(t, programReadFD4Target)
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	write := func(content string) {
		tmp := filepath.Join(dir, "next")
		if err := os.WriteFile(tmp, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, target); err != nil {
			t.Fatal(err)
		}
	}
	write("generation-0")
	if c, err := b.Wrap(context.Background(), smallProfile(t), target); err != nil { // prime helpers
		t.Fatal(err)
	} else {
		_ = c.Close()
	}
	before := openFDCount(t)
	beforeFiles, _ := fileFDCount(t)
	type running struct {
		cmd  *Command
		out  string
		want string
	}
	var active []running
	for gen := 0; gen < 30; gen++ {
		want := "generation-" + strings.Repeat("x", gen+1)
		write(want)
		cmd, err := b.Wrap(context.Background(), smallProfile(t), target)
		if err != nil {
			t.Fatal(err)
		}
		// Output goes to a file, not a pipe, so the test itself holds no
		// descriptor per running child and the count measures the backend.
		outPath := filepath.Join(dir, "out-"+strings.Repeat("o", gen+1))
		outFile, err := os.Create(outPath)
		if err != nil {
			t.Fatal(err)
		}
		_ = cmd.SetStdout(outFile)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = outFile.Close() // the child has its own copy
		active = append(active, running{cmd, outPath, want})
		// While children run, os.Process holds one pidfd per child until
		// Wait. Those are process handles, not backend descriptors, so they
		// are excluded here and the full count is checked after Wait.
		if during, kinds := fileFDCount(t); during > beforeFiles+4 {
			t.Fatalf("descriptors accumulate with target replacement: before=%d during=%d (gen %d) %v", beforeFiles, during, gen, kinds)
		}
	}
	for i, r := range active {
		if err := r.cmd.Wait(); err != nil {
			t.Fatalf("child %d: %v", i, err)
		}
		got, err := os.ReadFile(r.out)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != r.want {
			t.Fatalf("child %d read %q, want the generation it was started with (%q)", i, got, r.want)
		}
	}
	if got := openFDCount(t); got > before {
		t.Fatalf("descriptors did not return to baseline: before=%d after=%d", before, got)
	}
	assertBackendFDsOpen(t, b)
}

// programReadFD4Target stands in for bwrap: it waits briefly so commands
// overlap, then prints the content of descriptor 5 (the target).
const programReadFD4Target = `package main

import (
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	time.Sleep(200 * time.Millisecond)
	f := os.NewFile(5, "target")
	b, err := io.ReadAll(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	fmt.Print(string(b))
}
`

func TestSandboxDescriptorCountsReturnToBaseline(t *testing.T) {
	before := openFDCount(t)
	func() {
		b, probe := lifecycleBackend(t, programOriginal)
		for i := 0; i < 10; i++ {
			cmd, err := b.Wrap(context.Background(), smallProfile(t), probe)
			if err != nil {
				t.Fatal(err)
			}
			if i%2 == 0 {
				_ = cmd.Run()
			} else {
				_ = cmd.Close()
			}
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	// Allow the test's own helper builds to settle; nothing is left by the
	// backend or its commands.
	deadline := time.Now().Add(2 * time.Second)
	for openFDCount(t) > before && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := openFDCount(t); got > before {
		t.Fatalf("descriptors did not return to baseline after backend Close: before=%d after=%d", before, got)
	}
}

// fileFDCount counts open descriptors excluding pidfds, and returns the link
// targets of the counted ones for diagnostics.
func fileFDCount(t *testing.T) (int, []string) {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("test setup: %v", err)
	}
	var kinds []string
	for _, e := range entries {
		link, err := os.Readlink("/proc/self/fd/" + e.Name())
		if err != nil {
			continue // the directory handle used for this listing
		}
		if link == "anon_inode:[pidfd]" {
			continue
		}
		kinds = append(kinds, link)
	}
	return len(kinds), kinds
}

// Commands created before a backend Close keep working, and a Command whose
// parent-side release fails after a successful start still reports success
// (the process runs and must be waited for). A14-R1.
func TestCommandStartSucceedsDespiteReleaseFailure(t *testing.T) {
	b, _ := lifecycleBackend(t, programOriginal)
	injected := errors.New("injected close failure")
	old := closeOwnedFile
	closeOwnedFile = func(f *os.File) error { _ = f.Close(); return injected }
	t.Cleanup(func() { closeOwnedFile = old })

	b.mu.RLock()
	cmd := b.fdCommandLocked(context.Background(), nil)
	b.mu.RUnlock()
	var out bytes.Buffer
	_ = cmd.SetStdout(&out)
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start reported %v although the process started; the caller would never Wait", err)
	}
	if cmd.Process() == nil {
		t.Fatal("no process after a successful Start")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if strings.TrimSpace(out.String()) != "ORIGINAL" {
		t.Fatalf("unexpected output %q", out.String())
	}
	if !errors.Is(cmd.ReleaseErr(), injected) {
		t.Fatalf("ReleaseErr = %v, want the injected failure", cmd.ReleaseErr())
	}

	// A failed start still reports both the start error and the release error.
	b.mu.RLock()
	bad := b.fdCommandLocked(context.Background(), nil)
	b.mu.RUnlock()
	bad.cmd.Dir = filepath.Join(t.TempDir(), "gone")
	err := bad.Start()
	if err == nil || !errors.Is(err, injected) || bad.Process() != nil {
		t.Fatalf("failed Start = %v (process %v), want the start error joined with the release error", err, bad.Process())
	}
}

// KillProcessGroupOnCancel must apply its settings atomically with respect to
// Start: if it reports an error because Start won, it must not have changed
// the command. A14-R2.
func TestCommandKillProcessGroupOnCancelIsAtomic(t *testing.T) {
	b, _ := lifecycleBackend(t, programOriginal)
	for i := 0; i < 200; i++ {
		b.mu.RLock()
		cmd := b.fdCommandLocked(context.Background(), nil)
		b.mu.RUnlock()
		gate := make(chan struct{})
		var cfgErr error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			cfgErr = cmd.KillProcessGroupOnCancel()
		}()
		close(gate)
		startErr := cmd.Start()
		wg.Wait()
		if startErr == nil {
			_ = cmd.Wait()
		}
		cmd.mu.Lock()
		pgid := cmd.cmd.SysProcAttr != nil && cmd.cmd.SysProcAttr.Setpgid
		cmd.mu.Unlock()
		if cfgErr != nil && pgid {
			t.Fatalf("iteration %d: configuration failed (%v) but left Setpgid applied: partial configuration", i, cfgErr)
		}
		if cfgErr == nil && !pgid {
			t.Fatalf("iteration %d: configuration succeeded but Setpgid is missing", i)
		}
	}
}

// A14-R1 follow-up: a failed Start leaves no process, so Wait must refuse
// instead of calling exec.Cmd.Wait on a command that never ran; a second
// Start is refused too.
func TestCommandWaitRejectsAfterFailedStart(t *testing.T) {
	b, _ := lifecycleBackend(t, programOriginal)
	b.mu.RLock()
	cmd := b.fdCommandLocked(context.Background(), nil)
	b.mu.RUnlock()
	cmd.cmd.Dir = filepath.Join(t.TempDir(), "gone")
	if err := cmd.Start(); err == nil {
		t.Fatal("Start was expected to fail")
	}
	if err := cmd.Wait(); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("Wait after a failed Start = %v, want ErrNotStarted", err)
	}
	if err := cmd.Start(); err == nil {
		t.Fatal("a second Start after a failed one must be refused")
	}
	// Never started at all.
	b.mu.RLock()
	fresh := b.fdCommandLocked(context.Background(), nil)
	b.mu.RUnlock()
	defer fresh.Close()
	if err := fresh.Wait(); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("Wait before Start = %v, want ErrNotStarted", err)
	}
}

// exec.Cmd.Wait supports one caller: concurrent or repeated Waits must get
// ErrWaitCalled, exactly one Wait reaps the process.
func TestCommandWaitIsSingleUse(t *testing.T) {
	b, _ := lifecycleBackend(t, programIdentity)
	b.mu.RLock()
	cmd := b.fdCommandLocked(context.Background(), []string{"sleep"})
	b.mu.RUnlock()
	_ = cmd.SetStdout(io.Discard)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	const n = 8
	results := make(chan error, n)
	gate := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			<-gate
			results <- cmd.Wait()
		}()
	}
	close(gate)
	reaped, refused := 0, 0
	for i := 0; i < n; i++ {
		switch err := <-results; {
		case err == nil:
			reaped++
		case errors.Is(err, ErrWaitCalled):
			refused++
		default:
			t.Fatalf("unexpected Wait error: %v", err)
		}
	}
	if reaped != 1 || refused != n-1 {
		t.Fatalf("reaped=%d refused=%d, want exactly one successful Wait", reaped, refused)
	}
	if err := cmd.Wait(); !errors.Is(err, ErrWaitCalled) {
		t.Fatalf("Wait after completion = %v, want ErrWaitCalled", err)
	}
}

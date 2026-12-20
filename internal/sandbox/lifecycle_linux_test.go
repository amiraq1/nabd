//go:build linux && !android

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Ownership model under test: every descriptor handed to a child through
// ExtraFiles (bubblewrap, limiter, target) is owned by the backend and closed
// only by Backend.Close. os/exec duplicates ExtraFiles into the child and never
// closes them, so a command owns nothing that could be closed while another
// goroutine is inside Cmd.Start. These tests pin that model.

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

// assertBackendFDsOpen fails if any descriptor owned by the backend was closed.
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
	for _, h := range b.targets {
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
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The parent's copy may be closed as soon as Start has returned; the
	// child's duplicate must stay valid.
	if err := extra.Close(); err != nil {
		t.Fatal(err)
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
		cmd.Dir = filepath.Join(t.TempDir(), "does-not-exist")
		if err := cmd.Start(); err == nil {
			t.Fatal("Start was expected to fail")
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
		if cmd.Process != nil {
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
		cmd, err := b.Wrap(ctx, Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe)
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

func TestSandboxFDLifecycleUnstartedCommandsOwnNothing(t *testing.T) {
	b, probe := lifecycleBackend(t, programOriginal)
	// Prime caches so the measurement only sees per-command effects.
	if _, err := b.Wrap(context.Background(), Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe); err != nil {
		t.Fatal(err)
	}
	before := openFDCount(t)
	for i := 0; i < 50; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		if _, err := b.Wrap(ctx, Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe); err != nil {
			t.Fatal(err)
		}
		cancel() // abandoned: never started, never waited
	}
	if got := openFDCount(t); got > before {
		t.Fatalf("abandoned commands hold descriptors: before=%d after=%d", before, got)
	}
	assertBackendFDsOpen(t, b)
}

func TestSandboxFDLifecycleCloseIsIdempotent(t *testing.T) {
	limiter, probe := helpersFor(t)
	fake := buildProgram(t, t.TempDir(), "bwrap", programOriginal, "")
	cfg := testConfig(fake)
	cfg.limiter = limiter
	b := newLinuxBackend(cfg)
	if _, err := b.Wrap(context.Background(), Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe); err != nil {
		t.Fatal(err)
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
	if _, err := b.Wrap(context.Background(), Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Wrap after Close = %v, want ErrUnavailable", err)
	}
}

func TestSandboxFDLifecycleRepeatedRunsDoNotLeak(t *testing.T) {
	b, probe := lifecycleBackend(t, programOriginal)
	prof := func() Profile {
		return Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}
	}
	if cmd, err := b.Wrap(context.Background(), prof(), probe); err != nil { // prime caches
		t.Fatal(err)
	} else if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	before := openFDCount(t)
	for i := 0; i < 60; i++ {
		switch i % 4 {
		case 0: // normal exit
			cmd, err := b.Wrap(context.Background(), prof(), probe)
			if err != nil {
				t.Fatal(err)
			}
			if out, err := cmd.Output(); err != nil || !strings.Contains(string(out), "ORIGINAL") {
				t.Fatalf("run %d: %q %v", i, out, err)
			}
		case 1: // Start fails
			cmd, err := b.Wrap(context.Background(), prof(), probe)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Dir = filepath.Join(t.TempDir(), "gone")
			if cmd.Start() == nil {
				t.Fatal("Start was expected to fail")
			}
		case 2: // cancelled before Start
			ctx, cancel := context.WithCancel(context.Background())
			cmd, err := b.Wrap(ctx, prof(), probe)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			cancel()
			_ = cmd.Start()
		case 3: // cancelled right after Start
			ctx, cancel := context.WithCancel(context.Background())
			cmd, err := b.Wrap(ctx, prof(), probe)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			if cmd.Start() == nil {
				cancel()
				_ = cmd.Wait()
			}
			cancel()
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
				cmd, err := b.Wrap(ctx, Profile{WorkDir: t.TempDir(), MemoryLimitBytes: 1 << 30, ProcessLimit: 8}, probe)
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

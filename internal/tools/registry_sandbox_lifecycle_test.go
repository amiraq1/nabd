package tools

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/amiraq1/nabd/internal/sandbox"
)

// fakeBackend is a controlled sandbox.Backend for Registry ownership tests. It
// never runs anything; it records how often it is closed.
type fakeBackend struct {
	id     int
	closes atomic.Int32
}

func (f *fakeBackend) Name() string                { return "fake" }
func (f *fakeBackend) Available() bool             { return f.closes.Load() == 0 }
func (f *fakeBackend) Prove(context.Context) error { return nil }
func (f *fakeBackend) Wrap(context.Context, sandbox.Profile, string, ...string) (*sandbox.Command, error) {
	return nil, sandbox.ErrUnavailable
}
func (f *fakeBackend) Close() error { f.closes.Add(1); return nil }

// withFakeGate replaces the proof gate with one that hands out fresh fake
// backends, or fails when fail is set.
func withFakeGate(t *testing.T) (*[]*fakeBackend, *sync.Mutex, *atomic.Bool) {
	t.Helper()
	var mu sync.Mutex
	var made []*fakeBackend
	var fail atomic.Bool
	old := sandboxEnabled
	sandboxEnabled = func(context.Context, bool) (sandbox.Backend, error) {
		if fail.Load() {
			return nil, sandbox.ErrUnavailable
		}
		mu.Lock()
		defer mu.Unlock()
		b := &fakeBackend{id: len(made)}
		made = append(made, b)
		return b, nil
	}
	t.Cleanup(func() { sandboxEnabled = old })
	return &made, &mu, &fail
}

func lifecycleRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.mcpConfig = &MCPConfig{servers: map[string]MCPServer{}}
	return r
}

func TestRegistryCloseReleasesSandboxBackend(t *testing.T) {
	made, _, _ := withFakeGate(t)
	r := lifecycleRegistry(t)
	if err := r.EnableExecution(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if n := (*made)[0].closes.Load(); n != 1 {
		t.Fatalf("backend closed %d times, want exactly 1", n)
	}
	if r.currentSandbox() != nil {
		t.Fatal("a closed registry still exposes a backend")
	}
}

func TestRegistryEnableExecutionDoesNotLeakPreviousBackend(t *testing.T) {
	made, _, fail := withFakeGate(t)
	r := lifecycleRegistry(t)
	for i := 0; i < 5; i++ {
		if err := r.EnableExecution(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for i, b := range (*made)[:4] {
		if n := b.closes.Load(); n != 1 {
			t.Fatalf("replaced backend %d closed %d times, want 1", i, n)
		}
	}
	if (*made)[4].closes.Load() != 0 || r.currentSandbox() != (*made)[4] {
		t.Fatal("the current backend must be the newest and still open")
	}
	// A failed re-proof closes the gate and releases the last backend.
	fail.Store(true)
	if err := r.EnableExecution(context.Background()); !errors.Is(err, sandbox.ErrUnavailable) {
		t.Fatalf("failed re-proof = %v, want ErrUnavailable", err)
	}
	if r.currentSandbox() != nil {
		t.Fatal("security failure: a failed re-proof left the previous backend enabled")
	}
	if n := (*made)[4].closes.Load(); n != 1 {
		t.Fatalf("dropped backend closed %d times, want 1", n)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	for i, b := range *made {
		if n := b.closes.Load(); n != 1 {
			t.Fatalf("backend %d closed %d times in total, want exactly 1", i, n)
		}
	}
}

func TestRegistryEnableExecutionConcurrentWithClose(t *testing.T) {
	for iter := 0; iter < 50; iter++ {
		made, mu, _ := withFakeGate(t)
		r := lifecycleRegistry(t)
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				_ = r.EnableExecution(context.Background())
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			_ = r.Close()
		}()
		close(gate)
		wg.Wait()
		// Whatever the interleaving: the registry is closed, exposes nothing,
		// later enables fail, and every backend ever created was closed once.
		if r.currentSandbox() != nil {
			t.Fatal("security failure: a backend was installed after Close")
		}
		if err := r.EnableExecution(context.Background()); !errors.Is(err, sandbox.ErrUnavailable) {
			t.Fatalf("EnableExecution after Close = %v, want ErrUnavailable", err)
		}
		mu.Lock()
		for i, b := range *made {
			if n := b.closes.Load(); n != 1 {
				t.Fatalf("iteration %d: backend %d closed %d times, want 1", iter, i, n)
			}
		}
		mu.Unlock()
	}
}

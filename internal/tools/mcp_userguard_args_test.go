package tools

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/amiraq1/nabd/internal/sandbox"
)

var errCaptureWrapArgs = errors.New("captured Wrap arguments")

type captureWrapBackend struct {
	gotExecutable string
	gotArgs       []string
}

func (b *captureWrapBackend) Name() string    { return "capture-wrap-test" }
func (b *captureWrapBackend) Available() bool { return true }
func (b *captureWrapBackend) Prove(context.Context) error {
	return errors.New("not implemented in test backend")
}

func (b *captureWrapBackend) Close() error { return nil }

func (b *captureWrapBackend) Wrap(_ context.Context, _ sandbox.Profile, executable string, args ...string) (*sandbox.Command, error) {
	b.gotExecutable = executable
	b.gotArgs = append([]string(nil), args...)
	return nil, errCaptureWrapArgs
}

// callExternalMCPServer must build a child command line matching the wrapper
// contract: [UserGuard, UserGuardArgs..., guard, executable, args...] when a
// user guard is configured, and [guard, executable, args...] otherwise.
func TestCallExternalMCPServerUserGuardArgvOrder(t *testing.T) {
	baseConfig := func() MCPServerConfig {
		return MCPServerConfig{
			Guard:      "/opt/nabd/nabd-mcp-guard",
			Executable: "/opt/mcp/example-server",
			Args:       []string{"--stdio", "--verbose"},
		}
	}

	t.Run("without UserGuard", func(t *testing.T) {
		cfg := baseConfig()
		b := &captureWrapBackend{}
		server := MCPServer{Name: "srv", Config: cfg}
		_, err := callExternalMCPServer(context.Background(), t.TempDir(), b, server, "ping", map[string]any{})
		if !errors.Is(err, errCaptureWrapArgs) {
			t.Fatalf("expected captureWrap error, got %v", err)
		}
		gotArgv := append([]string{b.gotExecutable}, b.gotArgs...)
		wantArgv := []string{cfg.Guard, cfg.Executable, "--stdio", "--verbose"}
		if !reflect.DeepEqual(gotArgv, wantArgv) {
			t.Fatalf("child argv mismatch:\n got: %q\nwant: %q", gotArgv, wantArgv)
		}
	})

	t.Run("with UserGuard", func(t *testing.T) {
		cfg := baseConfig()
		cfg.UserGuard = "/opt/custom/user-guard"
		cfg.UserGuardArgs = []string{"--policy", "strict"}
		b := &captureWrapBackend{}
		server := MCPServer{Name: "srv", Config: cfg}
		_, err := callExternalMCPServer(context.Background(), t.TempDir(), b, server, "ping", map[string]any{})
		if !errors.Is(err, errCaptureWrapArgs) {
			t.Fatalf("expected captureWrap error, got %v", err)
		}
		gotArgv := append([]string{b.gotExecutable}, b.gotArgs...)
		wantArgv := []string{
			cfg.UserGuard,
			"--policy", "strict",
			cfg.Guard,
			cfg.Executable,
			"--stdio", "--verbose",
		}
		if !reflect.DeepEqual(gotArgv, wantArgv) {
			t.Fatalf("child argv mismatch:\n got: %q\nwant: %q", gotArgv, wantArgv)
		}
	})
}

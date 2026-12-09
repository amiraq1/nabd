package llm

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amiraq1/nabd/internal/safefs"
)

func TestGeminiEncodeRejectsInvalidToolArguments(t *testing.T) {
	c := NewGeminiClient(Config{
		Provider: ProviderGemini,
		BaseURL:  "https://example.invalid",
		Model:    "gemini-2.5-flash",
		APIKey:   "secret-gemini-key-12345",
	})
	_, err := c.encode(Request{
		Messages: []Message{
			{
				Role: "assistant",
				ToolCalls: []ToolCall{
					{
						ID:   "call_1",
						Type: "function",
						Function: struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						}{
							Name:      "read_file",
							Arguments: `{"path":`,
						},
					},
				},
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "arguments") {
		t.Fatalf("expected error for malformed tool arguments, got %v", err)
	}
}

func TestGeminiParseNilFunctionCallArgsDefaultsToEmptyObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates": [{
				"content": {
					"parts": [{"functionCall": {"name": "get_pwd"}}],
					"role": "model"
				},
				"finishReason": "STOP"
			}]
		}`))
	}))
	defer srv.Close()

	c := NewGeminiClient(Config{
		Provider: ProviderGemini,
		BaseURL:  srv.URL,
		Model:    "gemini-2.5-flash",
		APIKey:   "secret-gemini-key-12345",
	})
	resp, err := c.Chat(context.Background(), Request{
		Messages: []Message{{Role: "user", Content: "pwd"}},
	})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].Function.Arguments != "{}" {
		t.Fatalf("unexpected tool calls: %+v", resp.Message.ToolCalls)
	}
}

func TestConfigFromEnvGeminiKeyFileErrorNamesEnvAndWrapsSymlink(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real_key")
	if err := os.WriteFile(realFile, []byte("secret-gemini-key-12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	symFile := filepath.Join(dir, "sym_key")
	if err := os.Symlink(realFile, symFile); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	t.Setenv("NABD_PROVIDER", "gemini")
	t.Setenv("NABD_API_KEY", "")
	t.Setenv("NABD_API_KEY_FILE", "")
	t.Setenv("NABD_GEMINI_API_KEY", "")
	t.Setenv("NABD_GEMINI_API_KEY_FILE", symFile)

	_, err := ConfigFromEnv()
	if err == nil {
		t.Fatal("expected symlinked NABD_GEMINI_API_KEY_FILE to be rejected")
	}
	if !strings.Contains(err.Error(), "NABD_GEMINI_API_KEY_FILE") {
		t.Fatalf("expected error to name NABD_GEMINI_API_KEY_FILE, got: %v", err)
	}
	if !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected error to wrap safefs.ErrSymlink, got: %v", err)
	}
}

type failingResolver struct{ err error }

func (f failingResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return nil, f.err
}

func TestDialVerifiedLoopbackWrapsNetErrors(t *testing.T) {
	sentinel := errors.New("dns boom")
	_, err := dialVerifiedLoopback(context.Background(), "tcp", "localhost:8080", failingResolver{err: sentinel}, nil)
	if !errors.Is(err, sentinel) || !errors.Is(err, errNonLoopbackAddress) {
		t.Fatalf("expected wrapped resolver & sentinel errors, got: %v", err)
	}
}

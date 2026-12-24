package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amiraq1/nabd/internal/llm"
	"github.com/amiraq1/nabd/internal/memory"
	"github.com/amiraq1/nabd/internal/tools"
	tea "github.com/charmbracelet/bubbletea"
)

// NB-MEM-01: the HTTP request that actually reaches the model provider must not
// carry tool output the user has not approved, and must never carry the
// provider API key in its body, in error text or in the audit log.
//
// The canaries below deliberately do not match any advisory secret pattern, so
// nothing but the disclosure gate keeps them out of the request.

type capturedRequest struct {
	header http.Header
	body   string
}

type fakeProvider struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []capturedRequest
	// status and echo make the server fail and reflect the credential back, to
	// prove error text does not repeat it.
	status int
}

func newFakeProvider(t *testing.T, status int) *fakeProvider {
	t.Helper()
	p := &fakeProvider{status: status}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		p.mu.Lock()
		p.reqs = append(p.reqs, capturedRequest{header: r.Header.Clone(), body: string(raw)})
		p.mu.Unlock()
		if p.status != 0 && p.status != http.StatusOK {
			w.WriteHeader(p.status)
			_, _ = w.Write([]byte(`{"error":{"message":"rejected credential ` + r.Header.Get("Authorization") + `"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *fakeProvider) bodies() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.reqs))
	for _, r := range p.reqs {
		out = append(out, r.body)
	}
	return out
}

func (p *fakeProvider) lastHeader() http.Header {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.reqs) == 0 {
		return nil
	}
	return p.reqs[len(p.reqs)-1].header
}

// sendHistory sends the model's current history to the provider exactly the way
// startLLM builds it.
func sendHistory(t *testing.T, m uiModel) error {
	t.Helper()
	snapshot, _ := historyForLLMWithProject(m.messages, m.projectCtx, m.historyBudget)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := m.client.Chat(ctx, llm.Request{Messages: snapshot, Tools: m.registry.OpenAITools()})
	return err
}

func readTree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if raw, rerr := os.ReadFile(path); rerr == nil {
			b.WriteString(path + "\n")
			b.Write(raw)
			b.WriteString("\n")
		}
		return nil
	})
	return b.String()
}

func TestProviderPayloadNeverCarriesUnapprovedToolOutput(t *testing.T) {
	const (
		memCanary  = "CANARY-MEMORY-9d41c7e2"
		fileCanary = "CANARY-FILE-5b0a83f1"
		webCanary  = "CANARY-WEB-c2e6471a"
	)
	apiKey := "sk-provider-" + strings.Repeat("Z", 28)

	type source struct {
		name, tool, args, canary string
		output                   func(t *testing.T, reg *tools.Registry, dir string) string
	}
	sources := []source{
		{
			name: "bm25_memory", tool: "memory_search", args: `{"query":"deployment checklist"}`, canary: memCanary,
			output: func(t *testing.T, reg *tools.Registry, _ string) string {
				if _, err := reg.RememberMemory(context.Background(), memory.SaveInput{
					Kind: "note", Title: "deployment checklist", Body: "deployment checklist token " + memCanary,
				}); err != nil {
					t.Fatalf("seed memory: %v", err)
				}
				out := reg.Run(context.Background(), "memory_search", json.RawMessage(`{"query":"deployment checklist"}`))
				if !strings.Contains(out, memCanary) {
					t.Fatalf("BM25 retrieval did not surface the seeded entry: %s", out)
				}
				return out
			},
		},
		{
			name: "local_file", tool: "read_file", args: `{"path":"notes.txt"}`, canary: fileCanary,
			output: func(t *testing.T, reg *tools.Registry, dir string) string {
				if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("local config "+fileCanary+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				out := reg.Run(context.Background(), "read_file", json.RawMessage(`{"path":"notes.txt"}`))
				if !strings.Contains(out, fileCanary) {
					t.Fatalf("read_file did not return the seeded file: %s", out)
				}
				return out
			},
		},
		{
			// A live web provider cannot be pointed at a loopback server (SSRF
			// guard), so the result is injected in the shape web_search returns.
			name: "web_search_result", tool: "web_search", args: `{"query":"release notes"}`, canary: webCanary,
			output: func(*testing.T, *tools.Registry, string) string {
				return `{"provider":"searxng","untrusted":true,"results":[{"title":"Release notes","url":"https://example.org/r","snippet":"internal ` + webCanary + `"}]}`
			},
		},
	}
	decisions := []string{"pending", "rejected", "cancelled", "approved"}

	for _, src := range sources {
		for _, decision := range decisions {
			src, decision := src, decision
			t.Run(src.name+"/"+decision, func(t *testing.T) {
				provider := newFakeProvider(t, 0)
				client, err := llm.NewClient(llm.Config{
					Provider: llm.ProviderOpenAI, BaseURL: provider.URL + "/v1", Model: "test-model",
					APIKey: llm.Secret(apiKey), Timeout: 10 * time.Second,
				})
				if err != nil {
					t.Fatal(err)
				}
				dir, m := testModelWithClient(t, client)
				m.viewport.Width, m.viewport.Height = 20, 3

				tc := testToolCall(src.tool, src.args)
				tc.ID = "call-" + src.name
				m.messages = append(m.messages,
					Message{Role: "user", Content: "please look this up"},
					Message{Role: "assistant", ToolCalls: []ToolCall{tc}},
				)
				m.pendingTools = []ToolCall{tc}
				output := src.output(t, m.registry, dir)

				updated, _ := m.Update(toolExecutedMsg{toolMsg: Message{Role: "tool", ToolCallID: tc.ID, Content: output}})
				m = updated.(uiModel)
				if m.pendingDisclosure == nil {
					t.Fatal("tool output was not held for disclosure review")
				}

				switch decision {
				case "rejected":
					updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
					m = updated.(uiModel)
				case "cancelled":
					updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
					m = updated.(uiModel)
				case "approved":
					m.viewport.GotoBottom()
					updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
					m = updated.(uiModel)
				}

				if err := sendHistory(t, m); err != nil {
					t.Fatalf("provider request failed: %v", err)
				}
				// Rejecting or approving advances the turn, and the agent then
				// sends its own request to the provider in the background.
				// Wait for it so every real request is inspected, not only the
				// one sent above.
				want := 1
				if decision == "rejected" || decision == "approved" {
					want = 2
				}
				deadline := time.Now().Add(5 * time.Second)
				for len(provider.bodies()) < want && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
				}
				time.Sleep(150 * time.Millisecond)
				bodies := provider.bodies()
				if len(bodies) < want {
					t.Fatalf("provider received %d requests, want at least %d", len(bodies), want)
				}
				body := strings.Join(bodies, "\n---\n")

				if decision == "approved" {
					// Positive control: the capture can see the canary once the
					// user approved it, so the absence checks are meaningful.
					if !strings.Contains(body, src.canary) {
						t.Fatalf("approved output is missing from the provider payload")
					}
				} else {
					for _, canary := range []string{memCanary, fileCanary, webCanary} {
						if strings.Contains(body, canary) {
							t.Fatalf("%s: canary %q reached the provider", decision, canary)
						}
					}
				}
				if strings.Contains(body, apiKey) {
					t.Fatal("provider API key was placed in the request body")
				}
				if got := provider.lastHeader().Get("Authorization"); got != "Bearer "+apiKey {
					t.Fatalf("API key is not sent in the Authorization header: %q", got)
				}
				if tree := readTree(t, filepath.Join(dir, ".nabd")); strings.Contains(tree, apiKey) {
					t.Fatal("provider API key was written under .nabd (audit log or state)")
				}
			})
		}
	}
}

func TestProviderErrorAndAuditNeverContainAPIKey(t *testing.T) {
	apiKey := "sk-provider-" + strings.Repeat("E", 28)
	// The server reflects the Authorization header in its 401 body, the worst
	// case for a client that formats upstream errors into messages.
	provider := newFakeProvider(t, http.StatusUnauthorized)
	client, err := llm.NewClient(llm.Config{
		Provider: llm.ProviderOpenAI, BaseURL: provider.URL + "/v1", Model: "test-model",
		APIKey: llm.Secret(apiKey), Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir, m := testModelWithClient(t, client)
	m.messages = append(m.messages, Message{Role: "user", Content: "hello"})
	err = sendHistory(t, m)
	if err == nil {
		t.Fatal("expected the 401 to surface as an error")
	}
	if strings.Contains(err.Error(), apiKey) {
		t.Fatalf("error text repeats the API key: %v", err)
	}
	if strings.Contains(provider.bodies()[0], apiKey) {
		t.Fatal("API key in request body")
	}
	// Audit entries written while the registry was active must not hold it.
	if _ = m.registry.RecordDenied("read_file", json.RawMessage(`{"path":"x"}`)); strings.Contains(readTree(t, filepath.Join(dir, ".nabd")), apiKey) {
		t.Fatal("API key found in the audit log")
	}
}

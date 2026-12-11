package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amiraq1/nabd/internal/tools"
	"github.com/mark3labs/mcp-go/mcp"
)

// TestMCPServerRedactsSecretsBeforeTheyReachTheClient closes NB-MCP-02.
//
// The stdio server has no interactive disclosure gate, so what a read-only tool
// returns goes straight to an MCP client. Credential-shaped content must be
// masked in results and in error messages, while ordinary content and the
// reserved sensitive paths keep behaving as before.
func TestMCPServerRedactsSecretsBeforeTheyReachTheClient(t *testing.T) {
	// Built at run time so this file does not itself look like a leaked key.
	apiKey := "sk-" + strings.Repeat("Q", 24)
	pat := "ghp_" + strings.Repeat("R", 30)
	pemHeader := "-----BEGIN " + "RSA PRIVATE KEY-----"
	assign := "password = hunter2hunter2"

	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("notes.txt", "public line one\nkey: "+apiKey+"\n"+assign+"\nlast "+pat+" line\npublic line two\n")
	write("key.pem.txt", pemHeader+"\nMIIBOgIBAAJBAK\n")
	write("plain.txt", "nothing secret here\n")
	write(".env", "API_KEY="+apiKey+"\n")

	reg, err := tools.NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	s, err := newServer(reg)
	if err != nil {
		t.Fatal(err)
	}
	c := testClient(t, s)

	text := func(res *mcp.CallToolResult) string {
		var b strings.Builder
		for _, part := range res.Content {
			if tc, ok := part.(mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		return b.String()
	}
	secrets := []string{apiKey, pat, "hunter2hunter2", pemHeader}
	assertNoSecret := func(t *testing.T, label, got string) {
		t.Helper()
		for _, secret := range secrets {
			if strings.Contains(got, secret) {
				t.Fatalf("%s leaked %q to the MCP client:\n%s", label, secret, got)
			}
		}
	}

	t.Run("file content is masked but the rest survives", func(t *testing.T) {
		res, err := call(t, c, "read_file", map[string]any{"path": "notes.txt"})
		if err != nil {
			t.Fatal(err)
		}
		got := text(res)
		assertNoSecret(t, "read_file", got)
		if !strings.Contains(got, "public line one") || !strings.Contains(got, "public line two") {
			t.Fatalf("redaction removed non-secret content: %s", got)
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("no redaction marker in %s", got)
		}
	})

	t.Run("private key header is masked", func(t *testing.T) {
		res, err := call(t, c, "read_file", map[string]any{"path": "key.pem.txt"})
		if err != nil {
			t.Fatal(err)
		}
		assertNoSecret(t, "read_file(pem)", text(res))
	})

	t.Run("search results are masked", func(t *testing.T) {
		res, err := call(t, c, "grep_search", map[string]any{"query": "public line"})
		if err != nil {
			t.Fatal(err)
		}
		assertNoSecret(t, "grep_search", text(res))
		res, err = call(t, c, "grep_search", map[string]any{"query": "QQQQ"})
		if err != nil {
			t.Fatal(err)
		}
		assertNoSecret(t, "grep_search(secret query)", text(res))
	})

	t.Run("error messages are masked", func(t *testing.T) {
		missing := apiKey + ".txt"
		res, err := call(t, c, "read_file", map[string]any{"path": missing})
		if err != nil {
			t.Fatal(err)
		}
		assertNoSecret(t, "read_file(error)", text(res))
	})

	t.Run("reserved sensitive paths stay denied", func(t *testing.T) {
		res, err := call(t, c, "read_file", map[string]any{"path": ".env"})
		if err != nil {
			t.Fatal(err)
		}
		assertNoSecret(t, "read_file(.env)", text(res))
		if !strings.Contains(strings.ToLower(text(res)), "denied") {
			t.Fatalf(".env was not denied: %s", text(res))
		}
	})

	t.Run("ordinary files are unchanged", func(t *testing.T) {
		res, err := call(t, c, "read_file", map[string]any{"path": "plain.txt"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text(res), "nothing secret here") || strings.Contains(text(res), "[REDACTED]") {
			t.Fatalf("plain file was altered: %s", text(res))
		}
	})
}

// TestMCPServerDeniedToolsStayDenied guards the deny list that the redaction
// layer complements: memory and mutating tools never reach an MCP client.
func TestMCPServerDeniedToolsStayDenied(t *testing.T) {
	dir := t.TempDir()
	reg, err := tools.NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	for _, name := range []string{"memory_search", "memory_save", "write_file", "edit_file"} {
		if !isMCPDeniedTool(reg, name) {
			t.Errorf("%s must stay denied over MCP", name)
		}
	}
}

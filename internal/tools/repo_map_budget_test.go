package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoMapNeedsClaimingSymbols builds a workspace whose repo_map output lands in
// a target byte window. symbols is the number of exported type+func pairs; each
// pair renders to roughly 130 bytes in the map, which lets a test request a
// size inside (lo, hi] without depending on exact formatting.
func workspaceWithSymbols(t *testing.T, dir string, symbols int) {
	t.Helper()
	pkgDir := filepath.Join(dir, "bigpkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var code strings.Builder
	code.WriteString("package bigpkg\n\n")
	for i := 0; i < symbols; i++ {
		code.WriteString(fmt.Sprintf("type AuditFixtureType%05d struct{ Value string }\n", i))
		code.WriteString(fmt.Sprintf("func AuditFixtureFunc%05d(arg string) (string, error) { return arg, nil }\n", i))
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "fixture.go"), []byte(code.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// rawRepoMapSize runs the tool's Execute directly, bypassing the registry cap, so
// a test can size its fixture against the tool's own budget.
func rawRepoMapSize(t *testing.T, dir string) int {
	t.Helper()
	reg, err := NewRegistry(dir)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	defer reg.Close()
	out, err := reg.handlers["repo_map"].Execute(context.Background(), json.RawMessage(`{"path":".","max_files":400}`))
	if err != nil {
		t.Fatalf("repo_map execute: %v", err)
	}
	return len(out)
}

// F-01: the ToolSpec must declare the same budget the tool enforces, so a map
// between 6 KiB and 12 KiB is delivered through Registry intact.
func TestRepoMapRegistryDeliversFullOutputUnderBudget(t *testing.T) {
	dir := t.TempDir()
	// Grow the fixture until the raw tool output sits just under the 12 KiB cap.
	symbols := 40
	for i := 0; i < 8; i++ {
		workspaceWithSymbols(t, dir, symbols)
		size := rawRepoMapSize(t, dir)
		if size >= 6<<10 && size <= maxRepoMapOutputBytes {
			break
		}
		if size > maxRepoMapOutputBytes {
			symbols -= 4
			if symbols < 4 {
				symbols = 4
			}
			continue
		}
		symbols += 8
	}
	workspaceWithSymbols(t, dir, symbols)

	rawSize := rawRepoMapSize(t, dir)
	if rawSize < 6<<10 || rawSize > maxRepoMapOutputBytes {
		t.Fatalf("fixture did not reach the 6 KiB..12 KiB window: raw %d bytes (symbols=%d)", rawSize, symbols)
	}

	reg, err := NewRegistry(dir)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	defer reg.Close()

	out := reg.Run(context.Background(), "repo_map", json.RawMessage(`{"path":".","max_files":400}`))
	if strings.HasPrefix(out, "Error:") {
		t.Fatalf("repo_map failed through Registry: %s", out)
	}
	if strings.Contains(out, "...[output truncated]...") {
		t.Fatalf("registry truncated a %d-byte map that is under the declared %d-byte cap", rawSize, maxRepoMapOutputBytes)
	}
	if len(out) != rawSize {
		t.Fatalf("registry delivered %d bytes, tool produced %d", len(out), rawSize)
	}
	if !strings.Contains(out, "=== REPO MAP") {
		t.Fatalf("map header missing from delivered output")
	}
}

// F-01: over the cap, the tool truncates itself and the declared text matches
// the enforced numbers. The registry must not add a second, silent cut.
func TestRepoMapTruncationMatchesDeclaredCap(t *testing.T) {
	dir := t.TempDir()
	workspaceWithSymbols(t, dir, 400)

	reg, err := NewRegistry(dir)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	defer reg.Close()

	out := reg.Run(context.Background(), "repo_map", json.RawMessage(`{"path":".","max_files":400}`))
	if strings.HasPrefix(out, "Error:") {
		t.Fatalf("repo_map failed: %s", out)
	}
	if len(out) > maxRepoMapOutputBytes {
		t.Fatalf("output %d exceeds declared cap %d", len(out), maxRepoMapOutputBytes)
	}
	if strings.Contains(out, "...[output truncated]...") {
		t.Fatalf("registry applied its 4 KiB cap on top of the tool's own 12 KiB budget")
	}
	if !strings.Contains(out, "capped at 12 KiB") {
		t.Fatalf("truncation text does not name the enforced 12 KiB cap")
	}
	if !strings.Contains(out, fmt.Sprintf("capped at %d KiB", maxRepoMapOutputBytes>>10)) {
		t.Fatalf("truncation text does not match maxRepoMapOutputBytes")
	}
	if !strings.Contains(out, "symbols: 800") {
		t.Fatalf("truncated map lost the header total")
	}
}

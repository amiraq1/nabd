package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Regression: the mcp_call identity path must decode the full documented
// argument object. It previously used a struct with only "command", so the
// strict decoder rejected legitimate payloads with
// `invalid memory input: json: unknown field "tool"` and every approved MCP
// call failed before reaching the executor.
func TestMCPCallIdentityAcceptsToolAndArguments(t *testing.T) {
	_, reg := newTestRegistry(t)
	payloads := []string{
		`{"command":"probe","tool":"inspect"}`,
		`{"command":"probe","tool":"inspect","arguments":{"x":1}}`,
		`{"command":"probe","tool":"inspect","arguments":null}`,
	}
	for _, raw := range payloads {
		_, err := reg.expectedApprovalIdentity("mcp_call", json.RawMessage(raw))
		// Without a configured allowlist the lookup fails, but it must never fail
		// with a decoder error: reaching MCPIdentity proves the payload decoded.
		if err != nil && strings.Contains(err.Error(), "unknown field") {
			t.Errorf("%s: identity decoder rejected a valid payload: %v", raw, err)
		}
		if err == nil || !strings.Contains(err.Error(), "allowlist is not configured") {
			t.Errorf("%s: expected allowlist-missing error, got %v", raw, err)
		}
	}
}

// The full path the UI takes must behave the same way: RunApproved validates the
// identity before consuming the token, so a decoder rejection surfaced here as a
// failed MCP call in CI.
func TestMCPCallRunApprovedDoesNotFailOnDecoder(t *testing.T) {
	_, reg := newTestRegistry(t)
	raw := json.RawMessage(`{"command":"probe","tool":"inspect","arguments":{}}`)
	out := reg.RunApproved(context.Background(), "mcp_call", raw, Approval{})
	if strings.Contains(out, "unknown field") || strings.Contains(out, "invalid memory input") {
		t.Fatalf("RunApproved still fails in the argument decoder: %q", out)
	}
}

// Fixing the identity path must not weaken validation: a duplicate command key,
// an unknown field and trailing data are still rejected.
func TestMCPCallIdentityStillStrict(t *testing.T) {
	_, reg := newTestRegistry(t)
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"duplicate_command", `{"command":"a","command":"b","tool":"t"}`, "duplicate"},
		{"unknown_field", `{"command":"a","tool":"t","extra":1}`, "unknown field"},
		{"trailing_token", `{"command":"a","tool":"t"}{"x":1}`, "trailing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := reg.expectedApprovalIdentity("mcp_call", json.RawMessage(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q rejection, got %v", tc.want, err)
			}
		})
	}
}

// The approval preview path shares the strict validation and must accept the
// same documented shape.
func TestMCPCallApprovalPreviewAcceptsTool(t *testing.T) {
	_, reg := newTestRegistry(t)
	raw := json.RawMessage(`{"command":"probe","tool":"inspect","arguments":{}}`)
	if _, err := reg.PreviewApproval("mcp_call", raw); err != nil {
		t.Fatalf("preview rejected a valid mcp_call payload: %v", err)
	}
}

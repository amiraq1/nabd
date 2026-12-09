package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/amiraq1/nabd/internal/browser"
	"github.com/amiraq1/nabd/internal/memory"
	"github.com/amiraq1/nabd/internal/tools"
)

const maxApprovalChars = 1600
const maxApprovalArgs = 4000
const mcpIdentityWarning = "approval is bound to the configured server, guard and environment digests; a local user may still replace a file in the short verification window; filesystem and network bounds come from the proven sandbox, not from this prompt"

type approvalPreview struct {
	Summary        string
	GuardPath      string
	GuardSHA       string
	GuardAbsent    bool
	IdentitySHA256 string
	State          tools.ApprovalState
}

func (m *uiModel) approvalStillValid() bool {
	if m.approval.GuardPath == "" {
		return true
	}
	if m.approval.GuardAbsent {
		absent, err := m.registry.PathAbsent(m.approval.GuardPath)
		return err == nil && absent
	}
	sum, err := m.registry.FileDigest(m.approval.GuardPath)
	if err != nil {
		return false
	}
	return sum == m.approval.GuardSHA
}

func buildApprovalPreview(reg *tools.Registry, tc ToolCall) approvalPreview {
	switch tc.Function.Name {
	case "edit_file":
		var p struct {
			Path    string `json:"path"`
			OldText string `json:"old_text"`
			NewText string `json:"new_text"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &p); err != nil {
			return approvalPreview{Summary: clip(sanitizeForDisplay("arguments: "+tc.Function.Arguments), maxApprovalChars)}
		}

		preview := approvalPreview{GuardPath: p.Path}
		base := "base sha256: (unavailable)"
		if reg != nil {
			if sum, err := reg.FileDigest(p.Path); err == nil {
				base = "base sha256: " + sum
				preview.GuardSHA = sum
			} else {
				preview.GuardPath = ""
				base = "base sha256: (unavailable: " + sanitizeForDisplay(err.Error()) + ")"
			}
		}

		var b strings.Builder
		fmt.Fprintf(&b, "path: %s\n%s\nold sha256: %s\nnew sha256: %s\n",
			sanitizeForDisplay(p.Path), base, sha256Hex(p.OldText), sha256Hex(p.NewText))
		b.WriteString("--- old\n")
		b.WriteString(prefixBlock(p.OldText, "- "))
		b.WriteString("+++ new\n")
		b.WriteString(prefixBlock(p.NewText, "+ "))
		preview.Summary = clip(sanitizeForDisplay(b.String()), maxApprovalChars)
		return preview

	case "create_file":
		var p struct {
			Path    string  `json:"path"`
			Content *string `json:"content"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &p); err != nil {
			return approvalPreview{Summary: clip(sanitizeForDisplay("arguments: "+tc.Function.Arguments), maxApprovalChars)}
		}
		content := ""
		if p.Content != nil {
			content = *p.Content
		}
		var b strings.Builder
		fmt.Fprintf(&b, "path: %s\nstatus: new file (does not exist)\nsize: %d bytes\ncontent sha256: %s",
			sanitizeForDisplay(p.Path), len(content), sha256Hex(content))
		return approvalPreview{
			Summary:     b.String(),
			GuardPath:   p.Path,
			GuardAbsent: true,
		}

	case "mcp_call":
		var p struct {
			Command   string          `json:"command"`
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &p); err != nil {
			return approvalPreview{Summary: "invalid mcp_call arguments: " + sanitizeForDisplay(err.Error())}
		}

		var b strings.Builder
		b.WriteString("runs with your user permissions only after an isolation backend proved filesystem, network, memory and process limits; only user-preconfigured servers are accepted\n")
		b.WriteString(mcpIdentityWarning + "\n")
		fmt.Fprintf(&b, "command: %s\ntool: %s\narguments sha256: %s\n",
			sanitizeForDisplay(p.Command), sanitizeForDisplay(p.Tool), sha256Hex(string(p.Arguments)))
		return approvalPreview{Summary: clip(sanitizeForDisplay(b.String()), maxApprovalChars)}

	case "go_verify":
		var p struct {
			Pkg string `json:"pkg"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &p); err != nil {
			return approvalPreview{Summary: "invalid go_verify arguments: " + sanitizeForDisplay(err.Error())}
		}
		pkg := p.Pkg
		if pkg == "" {
			pkg = "./..."
		}
		summary := fmt.Sprintf("runs project tests via go test with your user permissions inside the proven sandbox when enabled; otherwise the tool is disabled\nfilesystem and network access are bounded, with memory and process limits\npkg: %s", sanitizeForDisplay(pkg))
		return approvalPreview{Summary: clip(sanitizeForDisplay(summary), maxApprovalChars)}

	case "web_search":
		query, maxRes, id, err := reg.CanonicalWebSearch(json.RawMessage(tc.Function.Arguments))
		if err != nil {
			return approvalPreview{Summary: "web_search: " + sanitizeForDisplay(err.Error())}
		}
		provider, destHost := "disabled", "(unknown)"
		if reg != nil {
			provider = reg.WebSearchProvider()
			if h := reg.WebSearchDestinationHost(); h != "" {
				destHost = h
			}
		}
		return approvalPreview{
			Summary:        formatWebSearchApprovalSummary(query, maxRes, provider, destHost),
			IdentitySHA256: id,
		}

	case "web_fetch":
		canonicalURL, u, id, urlErr := tools.CanonicalWebFetchURL(json.RawMessage(tc.Function.Arguments))
		summary := formatWebFetchApprovalSummary(reg, u, canonicalURL, urlErr)
		return approvalPreview{
			Summary:        clip(sanitizeForDisplay(summary), maxApprovalArgs),
			IdentitySHA256: id,
		}

	case "memory_save":
		if reg == nil {
			return approvalPreview{Summary: "memory_save: registry unavailable"}
		}
		canon, id, err := reg.CanonicalMemorySave(json.RawMessage(tc.Function.Arguments))
		if err != nil {
			return approvalPreview{Summary: "memory_save: " + sanitizeForDisplay(err.Error())}
		}
		return approvalPreview{
			Summary:        formatMemorySaveApprovalSummary(canon),
			IdentitySHA256: id,
		}

	case "browser_start":
		if reg == nil {
			return approvalPreview{Summary: "browser_start: registry unavailable"}
		}
		canon, resolvedDir, id, err := reg.CanonicalBrowserStart(json.RawMessage(tc.Function.Arguments))
		if err != nil {
			return approvalPreview{Summary: "browser_start: " + sanitizeForDisplay(err.Error())}
		}
		return approvalPreview{
			Summary:        formatBrowserStartApprovalSummary(canon, resolvedDir),
			IdentitySHA256: id,
		}

	default:
		return approvalPreview{Summary: clip(sanitizeForDisplay("arguments: "+tc.Function.Arguments), maxApprovalChars)}
	}
}

// prepareApprovalPreview refuses to ask for consent if any relevant material
// would be hidden or sanitized, and records the exact file state shown.
func prepareApprovalPreview(reg *tools.Registry, tc ToolCall) (approvalPreview, error) {
	raw := tc.Function.Arguments
	if len(raw) > maxApprovalArgs {
		if tc.Function.Name == "create_file" {
			return approvalPreview{}, fmt.Errorf("arguments are %d bytes, above the %d-byte approval limit; create a smaller file first and extend it with edit_file", len(raw), maxApprovalArgs)
		}
		if tc.Function.Name == "memory_save" {
			return approvalPreview{}, fmt.Errorf("arguments are %d bytes, above the %d-byte approval limit; shorten title or body and retry", len(raw), maxApprovalArgs)
		}
		return approvalPreview{}, fmt.Errorf("arguments are %d bytes, above the %d-byte approval limit; split into smaller edits and retry", len(raw), maxApprovalArgs)
	}
	p := buildApprovalPreview(reg, tc)
	if tc.Function.Name == "edit_file" || tc.Function.Name == "create_file" {
		preview, err := reg.PreviewApproval(tc.Function.Name, json.RawMessage(raw))
		if err != nil {
			return approvalPreview{}, err
		}
		if sanitizeForDisplay(preview.Display) != preview.Display {
			return approvalPreview{}, fmt.Errorf("approval diff contains undisplayable control characters")
		}
		if sanitizeForDisplay(p.Summary) != p.Summary {
			return approvalPreview{}, fmt.Errorf("approval preview contains undisplayable control characters")
		}
		p.State = preview.State
		p.Summary += "\n" + preview.Display
	} else {
		if sanitizeForDisplay(raw) != raw {
			return approvalPreview{}, fmt.Errorf("arguments contain undisplayable control characters")
		}
		if tc.Function.Name == "mcp_call" {
			var a struct {
				Command string `json:"command"`
				Tool    string `json:"tool"`
			}
			if err := json.Unmarshal([]byte(raw), &a); err != nil {
				return approvalPreview{}, err
			}
			if strings.ContainsAny(a.Command, "\n\r\t") || sanitizeForDisplay(a.Command) != a.Command || !strings.Contains(p.Summary, "command: "+a.Command+"\n") {
				return approvalPreview{}, fmt.Errorf("command cannot be fully displayed for approval")
			}
			if strings.ContainsAny(a.Tool, "\n\r\t") || sanitizeForDisplay(a.Tool) != a.Tool || !strings.Contains(p.Summary, "tool: "+a.Tool+"\n") {
				return approvalPreview{}, fmt.Errorf("tool name cannot be fully displayed for approval")
			}
		}
		if tc.Function.Name == "go_verify" {
			var a struct {
				Pkg string `json:"pkg"`
			}
			if err := json.Unmarshal([]byte(raw), &a); err != nil {
				return approvalPreview{}, err
			}
			pkg := a.Pkg
			if pkg == "" {
				pkg = "./..."
			}
			if strings.ContainsAny(pkg, "\n\r\t") || sanitizeForDisplay(pkg) != pkg || !strings.Contains(p.Summary, "pkg: "+pkg) {
				return approvalPreview{}, fmt.Errorf("pkg cannot be fully displayed for approval")
			}
		}
		if tc.Function.Name == "web_search" {
			query, maxRes, id, err := reg.CanonicalWebSearch(json.RawMessage(raw))
			if err != nil {
				return approvalPreview{}, err
			}
			// Check the decoded query, not the raw JSON: \u200b / \u202E escapes
			// decode into characters that would be hidden or reordered on screen.
			if sanitizeForDisplay(query) != query {
				return approvalPreview{}, fmt.Errorf("web_search query contains control, bidirectional or invisible characters that cannot be displayed faithfully; rewrite it in plain text")
			}
			wrapped := wrapApprovalText(query, webSearchApprovalWrapWidth)
			if len(wrapped) > webSearchApprovalMaxLines {
				return approvalPreview{}, fmt.Errorf("web_search query is too long to display in full for approval (%d wrapped lines, limit %d); shorten it and retry", len(wrapped), webSearchApprovalMaxLines)
			}
			provider, destHost := "disabled", "(unknown)"
			if reg != nil {
				provider = reg.WebSearchProvider()
				if h := reg.WebSearchDestinationHost(); h != "" {
					destHost = h
				}
			}
			fullSummary := formatWebSearchApprovalSummary(query, maxRes, provider, destHost)
			if sanitizeForDisplay(fullSummary) != fullSummary {
				return approvalPreview{}, fmt.Errorf("web_search approval preview contains undisplayable control characters")
			}
			if len(fullSummary) > maxApprovalArgs {
				return approvalPreview{}, fmt.Errorf("web_search approval preview exceeds the %d-byte limit; shorten the query", maxApprovalArgs)
			}
			p.Summary = fullSummary
			p.IdentitySHA256 = id
		}
		if tc.Function.Name == "web_fetch" {
			canonicalURL, u, id, urlErr := tools.CanonicalWebFetchURL(json.RawMessage(raw))
			if urlErr != nil {
				return approvalPreview{}, urlErr
			}
			if sanitizeForDisplay(canonicalURL) != canonicalURL || sanitizeForDisplay(u.RawQuery) != u.RawQuery {
				return approvalPreview{}, fmt.Errorf("web_fetch URL contains undisplayable control characters")
			}
			fullSummary := formatWebFetchApprovalSummary(reg, u, canonicalURL, nil)
			if sanitizeForDisplay(fullSummary) != fullSummary {
				return approvalPreview{}, fmt.Errorf("web_fetch approval preview contains undisplayable control characters")
			}
			if len(fullSummary) > maxApprovalArgs {
				return approvalPreview{}, fmt.Errorf("approval preview exceeds the %d-byte limit; shorten URL or split the request", maxApprovalArgs)
			}
			p.Summary = fullSummary
			p.IdentitySHA256 = id
		} else if tc.Function.Name == "memory_save" {
			if reg == nil {
				return approvalPreview{}, fmt.Errorf("memory_save requires an initialized registry")
			}
			canon, id, err := reg.CanonicalMemorySave(json.RawMessage(raw))
			if err != nil {
				return approvalPreview{}, err
			}
			fullSummary := formatMemorySaveApprovalSummary(canon)
			if sanitizeForDisplay(fullSummary) != fullSummary {
				return approvalPreview{}, fmt.Errorf("memory_save approval preview contains undisplayable control characters")
			}
			if len(fullSummary) > maxApprovalArgs {
				return approvalPreview{}, fmt.Errorf("memory_save approval preview exceeds the %d-byte limit; shorten title or body", maxApprovalArgs)
			}
			p.Summary = fullSummary
			p.IdentitySHA256 = id
		} else if tc.Function.Name == "browser_start" {
			if reg == nil {
				return approvalPreview{}, fmt.Errorf("browser_start requires an initialized registry")
			}
			canon, resolvedDir, id, err := reg.CanonicalBrowserStart(json.RawMessage(raw))
			if err != nil {
				return approvalPreview{}, err
			}
			fullSummary := formatBrowserStartApprovalSummary(canon, resolvedDir)
			if sanitizeForDisplay(fullSummary) != fullSummary {
				return approvalPreview{}, fmt.Errorf("browser_start approval preview contains undisplayable control characters")
			}
			if len(fullSummary) > maxApprovalArgs {
				return approvalPreview{}, fmt.Errorf("browser_start approval preview exceeds the %d-byte limit", maxApprovalArgs)
			}
			p.Summary = fullSummary
			p.IdentitySHA256 = id
		} else if tc.Function.Name != "web_search" {
			p.Summary += "\narguments: " + raw
		}
	}
	if len(p.Summary) > maxApprovalArgs {
		if tc.Function.Name == "create_file" {
			return approvalPreview{}, fmt.Errorf("approval preview exceeds the %d-byte limit; create a smaller file first and extend it with edit_file", maxApprovalArgs)
		}
		if tc.Function.Name == "memory_save" {
			return approvalPreview{}, fmt.Errorf("memory_save approval preview exceeds the %d-byte limit; shorten title or body", maxApprovalArgs)
		}
		return approvalPreview{}, fmt.Errorf("approval preview exceeds the %d-byte limit; split the request", maxApprovalArgs)
	}
	return p, nil
}

func formatBrowserStartApprovalSummary(canon browser.StartRequest, resolvedDir string) string {
	var b strings.Builder
	b.WriteString("browser session launch (browser_start)\n")
	fmt.Fprintf(&b, "mode: %s\n", canon.Mode)
	fmt.Fprintf(&b, "profile: %s\n", canon.Profile)
	if canon.Profile == "persistent" {
		if canon.UserDataDir != "" {
			fmt.Fprintf(&b, "profile_name: %s\n", canon.UserDataDir)
		}
		if resolvedDir != "" {
			fmt.Fprintf(&b, "user_data_dir: %s\n", resolvedDir)
		}
	} else {
		b.WriteString("user_data_dir: (ephemeral temp profile)\n")
	}
	b.WriteString("warning: launches a local browser session under workspace audit and egress policy")
	return b.String()
}

func formatMemorySaveApprovalSummary(canon memory.SaveInput) string {
	tagsText := "(none)"
	if len(canon.Tags) > 0 {
		tagsText = strings.Join(canon.Tags, ", ")
	}
	var b strings.Builder
	b.WriteString("local workspace memory write (.nabd/memory/entries.jsonl)\n")
	fmt.Fprintf(&b, "kind: %s\n", canon.Kind)
	fmt.Fprintf(&b, "title (%d bytes): %s\n", len(canon.Title), canon.Title)
	fmt.Fprintf(&b, "tags (%d): %s\n", len(canon.Tags), tagsText)
	fmt.Fprintf(&b, "body (%d bytes):\n%s\n", len(canon.Body), canon.Body)
	b.WriteString("warning: stored as plain text under user-scoped permissions without encryption; do not store secrets")
	return b.String()
}

const (
	webSearchApprovalWrapWidth = 72
	webSearchApprovalMaxLines  = 12
)

// formatWebSearchApprovalSummary renders every byte of the canonical query in
// a bounded, explicitly wrapped form. It never clips: callers reject a query
// that would exceed the display bound instead of showing a shortened one.
func formatWebSearchApprovalSummary(query string, maxResults int, provider, destHost string) string {
	wrapped := wrapApprovalText(query, webSearchApprovalWrapWidth)
	var b strings.Builder
	fmt.Fprintf(&b, "outbound network request: web search via %s\n", sanitizeForDisplay(provider))
	fmt.Fprintf(&b, "destination: %s\n", sanitizeForDisplay(destHost))
	fmt.Fprintf(&b, "max_results: %d\n", maxResults)
	fmt.Fprintf(&b, "query (%d bytes, %d characters, %d wrapped lines):\n", len(query), utf8.RuneCountInString(query), len(wrapped))
	for _, line := range wrapped {
		b.WriteString("query: ")
		b.WriteString(line)
		b.WriteString("\n")
	}
	b.WriteString("warning: the search query leaves your machine to the external search provider; verify it before approving")
	return b.String()
}

func wrapApprovalText(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	runes := []rune(text)
	if len(runes) == 0 {
		return []string{""}
	}
	lines := make([]string, 0, len(runes)/width+1)
	for len(runes) > width {
		lines = append(lines, string(runes[:width]))
		runes = runes[width:]
	}
	return append(lines, string(runes))
}

func formatWebFetchApprovalSummary(reg *tools.Registry, u *url.URL, canonicalURL string, urlErr error) string {
	dest := "(invalid URL)"
	queryDisplay := "none"
	if urlErr != nil {
		dest = "(blocked: " + sanitizeForDisplay(urlErr.Error()) + ")"
	} else if u != nil && u.Hostname() != "" {
		dest = u.Scheme + "://" + u.Hostname()
		if port := u.Port(); port != "" {
			dest += ":" + port
		}
		dest += u.EscapedPath()
		if u.RawQuery != "" {
			queryDisplay = "?" + u.RawQuery
		}
	}
	isFirecrawl := reg != nil && reg.WebSearchProvider() == "firecrawl"
	var b strings.Builder
	if isFirecrawl {
		fcHost := "api.firecrawl.dev"
		if h := reg.WebSearchDestinationHost(); h != "" {
			fcHost = h
		}
		b.WriteString("outbound network request: delegated scrape via Firecrawl API (25s timeout)\n")
		fmt.Fprintf(&b, "firecrawl_endpoint: %s\n", sanitizeForDisplay(fcHost))
		fmt.Fprintf(&b, "destination: %s\n", sanitizeForDisplay(dest))
		fmt.Fprintf(&b, "query_string: %s\n", sanitizeForDisplay(queryDisplay))
		if canonicalURL != "" {
			fmt.Fprintf(&b, "canonical_url: %s\n", sanitizeForDisplay(canonicalURL))
		}
		b.WriteString("delegation_limit: local SSRF/DNS check runs before sending, but Firecrawl resolves DNS, follows redirects, runs JavaScript, and loads subresources remotely (Nabd cannot enforce SSRF/rebinding on Firecrawl servers)\n")
		b.WriteString("warning: target URL leaves your device to third-party Firecrawl; verify destination and query parameters carefully")
	} else {
		b.WriteString("outbound network request: direct public HTTPS fetch (max 3 verified redirects, 15s timeout)\n")
		fmt.Fprintf(&b, "destination: %s\n", sanitizeForDisplay(dest))
		fmt.Fprintf(&b, "query_string: %s\n", sanitizeForDisplay(queryDisplay))
		if canonicalURL != "" {
			fmt.Fprintf(&b, "canonical_url: %s\n", sanitizeForDisplay(canonicalURL))
		}
		b.WriteString("warning: request leaves your device; verify destination and full query parameters for any embedded secrets")
	}
	return b.String()
}

func prefixBlock(text, prefix string) string {
	const maxLines = 12
	const maxLine = 160

	lines := strings.Split(sanitizeForDisplay(text), "\n")
	truncated := len(lines) > maxLines
	if truncated {
		lines = lines[:maxLines]
	}

	var b strings.Builder
	for _, line := range lines {
		b.WriteString(prefix)
		b.WriteString(clip(line, maxLine))
		b.WriteString("\n")
	}
	if truncated {
		b.WriteString(prefix + "...\n")
	}
	return b.String()
}

// sanitizeForDisplay removes ANSI escape sequences and control characters so
// model- or file-controlled text cannot repaint the terminal or spoof the
// approval prompt. Zero-width format characters and Unicode Tags are stripped,
// while bidirectional controls are rendered visibly.
func sanitizeForDisplay(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		if c < 0x20 {
			if c == '\n' || c == '\t' {
				b.WriteByte(c)
			}
			i++
			continue
		}
		if c == 0x7f {
			i++
			continue
		}
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r >= 0x80 && r <= 0x9f {
				i += size
				continue
			}
			if isInvisibleOrTagRune(r) {
				i += size
				continue
			}
			if r == '\u061c' || r == '\u200e' || r == '\u200f' || (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u206f') {
				fmt.Fprintf(&b, "\\u%04X", r)
				i += size
				continue
			}
			b.WriteString(s[i : i+size])
			i += size
			continue
		}
		b.WriteByte(c)
		i++
	}
	return strings.ToValidUTF8(b.String(), "\uFFFD")
}

func isInvisibleOrTagRune(r rune) bool {
	if r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\u2060' || r == '\ufeff' {
		return true
	}
	return r >= 0xE0000 && r <= 0xE007F
}

func sanitizeSingleLineDisplay(s string) string {
	clean := sanitizeForDisplay(s)
	clean = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(clean)
	return strings.TrimSpace(clean)
}

func skipEscape(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	switch s[i+1] {
	case '[':
		for j := i + 2; j < len(s); j++ {
			if s[j] >= 0x40 && s[j] <= 0x7e {
				return j + 1
			}
		}
		return len(s)
	case ']':
		for j := i + 2; j < len(s); j++ {
			if s[j] == 0x07 {
				return j + 1
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
		}
		return len(s)
	default:
		_, size := utf8.DecodeRuneInString(s[i+1:])
		return i + 1 + size
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return truncate(s, n)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

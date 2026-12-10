package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// TestWebFetchSchemeRejectedBeforeApproval covers M-09: the scheme is validated
// in the approval path, so an approval token is never issued for http://,
// file://, ftp://, javascript: or any other non-HTTPS scheme.
func TestWebFetchSchemeRejectedBeforeApproval(t *testing.T) {
	reg, _ := newWebTestRegistry(t, map[string]string{
		WebSearchProviderEnv: "brave",
		WebBraveAPIKeyEnv:    "scheme-test-key",
	}, nil)

	for _, raw := range []string{
		"http://example.com/page",
		"HTTP://example.com/page",
		"ftp://example.com/file",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"data:text/html,<b>x</b>",
		"ws://example.com/socket",
		"gopher://example.com:70/_test",
	} {
		rawArgs := json.RawMessage(`{"url":` + strconv.Quote(raw) + `}`)
		if _, _, _, err := CanonicalWebFetchURL(rawArgs); err == nil || !strings.Contains(err.Error(), "only https://") {
			t.Fatalf("CanonicalWebFetchURL(%q) error = %v, want an https-only rejection", raw, err)
		}
		if _, err := reg.Approve("web_fetch", rawArgs); err == nil {
			t.Fatalf("Approve accepted %q: no approval may be issued for a non-HTTPS URL", raw)
		}
	}

	// HTTPS stays accepted at the same early layer.
	for _, raw := range []string{"https://example.com/", "https://example.com:443/x"} {
		if _, _, _, err := CanonicalWebFetchURL(json.RawMessage(`{"url":` + strconv.Quote(raw) + `}`)); err != nil {
			t.Fatalf("CanonicalWebFetchURL(%q) rejected a valid HTTPS URL: %v", raw, err)
		}
	}
}

// TestWebFetchPortAllowlist covers M-05: only the default HTTPS port 443 is
// reachable, with or without an explicit ":443".
func TestWebFetchPortAllowlist(t *testing.T) {
	for _, raw := range []string{
		"https://example.com/",
		"https://example.com/page",
		"https://example.com:443/page",
		"https://example.com/path?q=1#frag",
	} {
		u, err := validateFetchTargetURL(raw)
		if err != nil {
			t.Fatalf("validateFetchTargetURL(%q) rejected a valid URL: %v", raw, err)
		}
		if u.Scheme != "https" {
			t.Fatalf("validateFetchTargetURL(%q) returned scheme %q", raw, u.Scheme)
		}
	}

	for _, port := range []string{"80", "8080", "8443", "22", "6379", "3000", "9200"} {
		raw := "https://example.com:" + port + "/admin"
		if _, err := validateFetchTargetURL(raw); err == nil || !strings.Contains(err.Error(), "443") {
			t.Fatalf("validateFetchTargetURL(%q) error = %v, want a port 443 rejection", raw, err)
		}
	}
}

// TestWebFetchRedirectToNonStandardPortBlocked proves the port rule also
// applies to redirect hops: the follow-up request is never built.
func TestWebFetchRedirectToNonStandardPortBlocked(t *testing.T) {
	var finalHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com:8080/final", http.StatusFound)
	})
	mux.HandleFunc("/final", func(w http.ResponseWriter, r *http.Request) {
		finalHits.Add(1)
		_, _ = io.WriteString(w, "redirect target must not be read")
	})

	_, hooks, _ := newTestTLSServer(t, mux)
	reg, _ := newWebTestRegistry(t, map[string]string{
		WebSearchProviderEnv: "brave",
		WebBraveAPIKeyEnv:    "redirect-port-key",
	}, nil)
	reg.webConfig.netHooks = hooks

	out := runWebToolApproved(t, reg, "web_fetch", map[string]any{"url": "https://example.com/start"})
	if !strings.Contains(out, "Error:") || !strings.Contains(out, "443") {
		t.Fatalf("expected redirect port rejection, got: %s", out)
	}
	if finalHits.Load() != 0 {
		t.Fatal("web_fetch followed a redirect to a non-standard port")
	}
}

// TestWebFetchRejectsBinaryContentTypeBeforeBody covers M-01: binary and
// unsupported media types are refused from the header, and the payload never
// reaches the model. Safe textual types (with parameters) keep working.
func TestWebFetchRejectsBinaryContentTypeBeforeBody(t *testing.T) {
	const payloadMarker = "BINARY_PAYLOAD_MARKER"

	binaryTypes := map[string]string{
		"/pdf":     "application/pdf",
		"/octet":   "application/octet-stream",
		"/png":     "image/png",
		"/gif":     "image/gif",
		"/mp3":     "audio/mpeg",
		"/mp4":     "video/mp4",
		"/zip":     "application/zip",
		"/woff":    "font/woff2",
		"/gz":      "application/gzip",
		"/unknown": "application/x-msdownload",
	}

	mux := http.NewServeMux()
	for path, contentType := range binaryTypes {
		path, contentType := path, contentType
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = io.WriteString(w, payloadMarker)
		})
	}
	mux.HandleFunc("/csv", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8; header=present")
		_, _ = io.WriteString(w, "name,value\nnabd,1\n")
	})
	mux.HandleFunc("/xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = io.WriteString(w, "<root><value>xml okay</value></root>")
	})
	mux.HandleFunc("/txml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		_, _ = io.WriteString(w, "<root>text xml okay</root>")
	})
	mux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "Application/JSON; charset=UTF-8")
		_, _ = io.WriteString(w, `{"status":"json okay"}`)
	})
	mux.HandleFunc("/markdown", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = io.WriteString(w, "# markdown okay")
	})

	_, hooks, _ := newTestTLSServer(t, mux)
	reg, _ := newWebTestRegistry(t, map[string]string{
		WebSearchProviderEnv: "brave",
		WebBraveAPIKeyEnv:    "content-type-key",
	}, nil)
	reg.webConfig.netHooks = hooks

	for path, contentType := range binaryTypes {
		out := runWebToolApproved(t, reg, "web_fetch", map[string]any{"url": "https://example.com" + path})
		if !strings.Contains(out, "Error:") || !strings.Contains(out, "unsupported Content-Type") {
			t.Fatalf("%s (%s): expected unsupported Content-Type error, got: %s", path, contentType, out)
		}
		if strings.Contains(out, payloadMarker) {
			t.Fatalf("%s (%s): binary payload reached the output: %s", path, contentType, out)
		}
	}

	accepted := []struct {
		path        string
		contentType string
		want        string
	}{
		{"/csv", "text/csv", "nabd,1"},
		{"/xml", "application/xml", "xml okay"},
		{"/txml", "text/xml", "text xml okay"},
		{"/json", "application/json", "json okay"},
		{"/markdown", "text/markdown", "markdown okay"},
	}
	for _, tc := range accepted {
		out := runWebToolApproved(t, reg, "web_fetch", map[string]any{"url": "https://example.com" + tc.path})
		var parsed webFetchOutput
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("%s: expected JSON output, got %q (%v)", tc.path, out, err)
		}
		if parsed.ContentType != tc.contentType {
			t.Fatalf("%s: content_type = %q, want %q", tc.path, parsed.ContentType, tc.contentType)
		}
		if !strings.Contains(parsed.Content, tc.want) {
			t.Fatalf("%s: content %q missing %q", tc.path, parsed.Content, tc.want)
		}
	}
}

// TestExtractHTMLTextStripsActiveContentAndUnclosedTags covers the HTML half of
// M-01: script/style/noscript blocks and comments are removed, common entities
// are decoded, unclosed tags keep their text, and whitespace is normalized.
func TestExtractHTMLTextStripsActiveContentAndUnclosedTags(t *testing.T) {
	raw := `<html><head><title>عنوان &amp; نص</title>` +
		`<style>.secret{color:red}</style>` +
		`<script>var STOLEN="token";</script>` +
		`</head><body>` +
		`<!-- HIDDEN_COMMENT -->` +
		`<noscript>NOSCRIPT_MARKER</noscript>` +
		`<p>Hello   <b>bold</b> <i>text</i></p>` +
		`<div class="a > b">kept text` +
		`<p>unclosed <b>bold text</span>` +
		`<img src=x onerror=alert(1)>` +
		`</body></html>`

	title, text := extractHTMLText(raw)
	if title != "عنوان & نص" {
		t.Fatalf("title = %q, want %q", title, "عنوان & نص")
	}
	for _, hidden := range []string{"STOLEN", ".secret", "HIDDEN_COMMENT", "NOSCRIPT_MARKER", "onerror"} {
		if strings.Contains(text, hidden) {
			t.Fatalf("active or hidden content %q leaked into extracted text: %q", hidden, text)
		}
	}
	if !strings.Contains(text, "Hello bold text") {
		t.Fatalf("inline text was not extracted: %q", text)
	}
	if !strings.Contains(text, "unclosed bold text") {
		t.Fatalf("text after an unclosed tag was lost: %q", text)
	}
	if strings.Contains(text, "  ") || strings.Contains(text, "\n\n\n") || strings.Contains(text, "\t") {
		t.Fatalf("whitespace was not normalized: %q", text)
	}
}

// TestProviderErrorsDoNotLeakRawBody covers M-08: provider failures expose only
// the status and a fixed category, never the raw body, hostnames, or keys.
func TestProviderErrorsDoNotLeakRawBody(t *testing.T) {
	const (
		providerKey = "provider-secret-key"
		leakMarker  = "sk-live-LEAK"
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/err500", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "upstream failure password=hunter2 host=10.0.0.9 key="+leakMarker)
	})
	mux.HandleFunc("/err401", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "invalid token "+leakMarker)
	})
	mux.HandleFunc("/err429", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":"quota exhausted for key `+leakMarker+`"}`)
	})
	mux.HandleFunc("/err404", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "no such endpoint at 10.0.0.9")
	})

	_, hooks, _ := newTestTLSServer(t, mux)
	reg, _ := newWebTestRegistry(t, map[string]string{
		WebSearchProviderEnv: "brave",
		WebBraveAPIKeyEnv:    providerKey,
	}, nil)
	reg.webConfig.netHooks = hooks

	searchCases := map[string]string{
		"/err500": "provider server error",
		"/err401": "authentication failed",
		"/err429": "rate limited",
		"/err404": "endpoint not found",
	}
	for path, want := range searchCases {
		reg.webConfig.Endpoint = "https://example.com" + path
		out := runWebToolApproved(t, reg, "web_search", map[string]any{"query": "harmless query"})
		if !strings.Contains(out, want) || !strings.Contains(out, "HTTP ") {
			t.Fatalf("%s: error missing %q or status: %s", path, want, out)
		}
		for _, leak := range []string{leakMarker, "hunter2", "10.0.0.9", providerKey, "upstream failure", "quota exhausted"} {
			if strings.Contains(out, leak) {
				t.Fatalf("%s: provider error leaked %q: %s", path, leak, out)
			}
		}
	}

	// web_fetch uses the same formatter, so it must not echo the body either.
	reg.webConfig.Endpoint = "https://example.com/base"
	outFetch := runWebToolApproved(t, reg, "web_fetch", map[string]any{"url": "https://example.com/err500"})
	if !strings.Contains(outFetch, "HTTP 500") || strings.Contains(outFetch, leakMarker) || strings.Contains(outFetch, "hunter2") {
		t.Fatalf("web_fetch leaked provider error details: %s", outFetch)
	}
}

package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "SYNTHETIC_KEY_12345678"

// recorded is one request the fake server saw.
type recorded struct {
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

type fakeServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recorded
	hits atomic.Int32
}

func (f *fakeServer) requests() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.reqs...)
}

func newFakeServer(t *testing.T, h func(n int, w http.ResponseWriter, r *http.Request)) *fakeServer {
	t.Helper()
	f := &fakeServer{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		f.mu.Lock()
		f.reqs = append(f.reqs, recorded{Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
		f.mu.Unlock()
		n := int(f.hits.Add(1))
		h(n, w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func sseHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
}

// sendEvents writes each event as "data: <e>\n\n" and flushes after each one.
func sendEvents(w http.ResponseWriter, events ...string) {
	for _, e := range events {
		fmt.Fprintf(w, "data: %s\n\n", e)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}
}

// sendBytewise writes raw bytes one at a time, flushing each, so every network
// read is as small as possible.
func sendBytewise(w http.ResponseWriter, raw string) {
	fl, _ := w.(http.Flusher)
	for i := 0; i < len(raw); i++ {
		_, _ = w.Write([]byte{raw[i]})
		if fl != nil {
			fl.Flush()
		}
	}
}

func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// ocText builds an OpenAI chunk with a content delta.
func ocText(s string) string {
	return `{"choices":[{"index":0,"delta":{"content":` + jsonStr(s) + `},"finish_reason":null}],"usage":null}`
}

func ocFinish(reason string) string {
	return `{"choices":[{"index":0,"delta":{},"finish_reason":` + jsonStr(reason) + `}],"usage":null}`
}

func ocTool(index int, id, name, args string) string {
	idx := fmt.Sprint(index)
	var fn []string
	if name != "" {
		fn = append(fn, `"name":`+jsonStr(name))
	}
	if args != "" {
		fn = append(fn, `"arguments":`+jsonStr(args))
	}
	tc := `{"index":` + idx
	if id != "" {
		tc += `,"id":` + jsonStr(id) + `,"type":"function"`
	}
	tc += `,"function":{` + strings.Join(fn, ",") + `}}`
	return `{"choices":[{"index":0,"delta":{"tool_calls":[` + tc + `]},"finish_reason":null}]}`
}

const ocUsage = `{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107,"prompt_tokens_details":{"cached_tokens":64}}}`

func newTestOpenAI(t *testing.T, base string) *OpenAIClient {
	t.Helper()
	c := NewOpenAIClient(Config{BaseURL: base, APIKey: Secret(testKey), Timeout: 3 * time.Second})
	c.backoffBase = time.Millisecond
	c.sleep = func(ctx_ context.Context, d time.Duration) error { return nil }
	return c
}

func newTestGemini(t *testing.T, base string) *GeminiClient {
	t.Helper()
	c := NewGeminiClient(Config{BaseURL: base, APIKey: Secret(testKey), Timeout: 3 * time.Second})
	c.backoffBase = time.Millisecond
	c.sleep = func(ctx_ context.Context, d time.Duration) error { return nil }
	return c
}

type deltaSink struct {
	mu    sync.Mutex
	parts []string
}

func (d *deltaSink) add(x Delta) {
	d.mu.Lock()
	d.parts = append(d.parts, x.Text)
	d.mu.Unlock()
}

func (d *deltaSink) joined() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.parts, "")
}

func simpleReq() Request {
	return Request{Messages: []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}}}
}

// settleGoroutines fails if goroutines started during the test do not exit.
func settleGoroutines(t *testing.T, before int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		http.DefaultClient.CloseIdleConnections()
		if runtime.NumGoroutine() <= before+2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	buf := make([]byte, 1<<16)
	n := runtime.Stack(buf, true)
	t.Fatalf("goroutine leak: before=%d now=%d\n%s", before, runtime.NumGoroutine(), buf[:n])
}

package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"
)

func asStreamErr(t *testing.T, err error) *StreamError {
	t.Helper()
	var se *StreamError
	if !errors.As(err, &se) {
		t.Fatalf("want *StreamError, got %T: %v", err, err)
	}
	return se
}

func TestOpenAIStreamTextAndUsage(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, ocText("Hel"), ocText("lo "), ocText("مرحبا"), ocFinish("stop"), ocUsage, "[DONE]")
	})
	c := newTestOpenAI(t, srv.URL)
	var sink deltaSink
	resp, err := c.ChatStream(context.Background(), simpleReq(), sink.add)
	if err != nil {
		t.Fatal(err)
	}
	if got := sink.joined(); got != "Hello مرحبا" {
		t.Fatalf("deltas: %q", got)
	}
	if resp.Message.Content != "Hello مرحبا" || resp.Message.Role != "assistant" || resp.FinishReason != "stop" {
		t.Fatalf("response: %+v", resp)
	}
	if !resp.Usage.Reported || resp.Usage.PromptTokens != 100 || resp.Usage.CompletionTokens != 7 {
		t.Fatalf("usage: %+v", resp.Usage)
	}
	if n, ok := resp.Usage.CacheTokens(); !ok || n != 64 {
		t.Fatalf("cache tokens: %d %v", n, ok)
	}

	req := srv.requests()[0]
	if req.Path != "/chat/completions" {
		t.Fatalf("path %q", req.Path)
	}
	if req.Header.Get("Authorization") != "Bearer "+testKey || req.Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("headers: %v", req.Header)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatal(err)
	}
	if string(body["stream"]) != "true" || !strings.Contains(string(body["stream_options"]), `"include_usage":true`) {
		t.Fatalf("stream flags missing: %s", req.Body)
	}
}

func TestOpenAIStreamUsageAbsentIsNotZero(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, ocText("x"), ocFinish("stop"), "[DONE]")
	})
	resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Usage.Reported || resp.Usage.PromptReported {
		t.Fatalf("absent usage must stay unreported: %+v", resp.Usage)
	}
	if _, ok := resp.Usage.CacheTokens(); ok {
		t.Fatal("cache tokens must be unavailable")
	}
}

func TestOpenAIStreamByteAtATime(t *testing.T) {
	var raw strings.Builder
	for _, e := range []string{ocText("مر"), ocText("حبا 👋"), ocFinish("stop"), ocUsage, "[DONE]"} {
		raw.WriteString("data: " + e + "\r\n\r\n")
	}
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendBytewise(w, raw.String())
	})
	var sink deltaSink
	resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), sink.add)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Content != "مرحبا 👋" || sink.joined() != "مرحبا 👋" {
		t.Fatalf("content %q deltas %q", resp.Message.Content, sink.joined())
	}
	if !resp.Usage.Reported {
		t.Fatal("usage lost across byte-sized reads")
	}
}

func TestOpenAIStreamToolCallsInterleaved(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w,
			ocText("working"),
			ocTool(0, "call_a", "read_file", ""),
			ocTool(1, "call_b", "list_dir", `{"pa`),
			ocTool(0, "", "", `{"path":`),
			ocTool(1, "", "", `th":"."}`),
			ocTool(0, "", "", `"a.go"}`),
			ocFinish("tool_calls"), "[DONE]")
	})
	var sink deltaSink
	resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), sink.add)
	if err != nil {
		t.Fatal(err)
	}
	if sink.joined() != "working" {
		t.Fatalf("tool fragments leaked into deltas: %q", sink.joined())
	}
	calls := resp.Message.ToolCalls
	if len(calls) != 2 {
		t.Fatalf("calls: %+v", calls)
	}
	if calls[0].ID != "call_a" || calls[0].Function.Name != "read_file" || calls[0].Function.Arguments != `{"path":"a.go"}` {
		t.Fatalf("call 0: %+v", calls[0])
	}
	if calls[1].ID != "call_b" || calls[1].Function.Name != "list_dir" || calls[1].Function.Arguments != `{"path":"."}` {
		t.Fatalf("call 1: %+v", calls[1])
	}
	if calls[0].Type != "function" {
		t.Fatalf("type: %q", calls[0].Type)
	}
}

func TestOpenAIStreamToolCallEdgeCases(t *testing.T) {
	cases := []struct {
		name   string
		events []string
		ok     bool
	}{
		{"missing id gets generated", []string{ocTool(0, "", "read_file", `{}`), ocFinish("tool_calls")}, true},
		{"index absent with new id", []string{
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"id":"x1","type":"function","function":{"name":"read_file","arguments":"{}"}}]}}]}`,
			ocFinish("tool_calls")}, true},
		{"index absent without id", []string{
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"function":{"name":"read_file","arguments":"{}"}}]}}]}`,
			ocFinish("tool_calls")}, false},
		{"index absent with repeated id", []string{
			ocTool(0, "x1", "read_file", `{}`),
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"id":"x1","function":{"arguments":"{}"}}]}}]}`,
			ocFinish("tool_calls")}, false},
		{"index gap", []string{ocTool(0, "a", "read_file", `{}`), ocTool(2, "b", "read_file", `{}`), ocFinish("tool_calls")}, false},
		{"index out of range", []string{ocTool(64, "a", "read_file", `{}`), ocFinish("tool_calls")}, false},
		{"negative index", []string{ocTool(-1, "a", "read_file", `{}`), ocFinish("tool_calls")}, false},
		{"conflicting ids", []string{ocTool(0, "a", "read_file", `{`), ocTool(0, "b", "", `}`), ocFinish("tool_calls")}, false},
		{"conflicting names", []string{ocTool(0, "a", "read_file", `{`), ocTool(0, "", "edit_file", `}`), ocFinish("tool_calls")}, false},
		{"repeated same name is fine", []string{ocTool(0, "a", "read_file", `{`), ocTool(0, "a", "read_file", `}`), ocFinish("tool_calls")}, true},
		{"duplicate ids across slots", []string{ocTool(0, "a", "read_file", `{}`), ocTool(1, "a", "read_file", `{}`), ocFinish("tool_calls")}, false},
		{"incomplete json", []string{ocTool(0, "a", "read_file", `{"path":`), ocFinish("tool_calls")}, false},
		{"empty arguments", []string{ocTool(0, "a", "read_file", ``), ocFinish("tool_calls")}, false},
		{"args not object", []string{ocTool(0, "a", "read_file", `[1]`), ocFinish("tool_calls")}, false},
		{"missing name", []string{ocTool(0, "a", "", `{}`), ocFinish("tool_calls")}, false},
		{"finish length discards tools", []string{ocTool(0, "a", "read_file", `{}`), ocFinish("length")}, false},
		{"finish content_filter discards tools", []string{ocTool(0, "a", "read_file", `{}`), ocFinish("content_filter")}, false},
		{"finish length without tools ok", []string{ocText("cut"), ocFinish("length")}, true},
		{"wrong type", []string{`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"code","function":{"name":"x","arguments":"{}"}}]}}]}`, ocFinish("tool_calls")}, false},
		{"oversized id", []string{ocTool(0, strings.Repeat("i", 300), "read_file", `{}`), ocFinish("tool_calls")}, false},
		{"oversized name", []string{ocTool(0, "a", strings.Repeat("n", 300), `{}`), ocFinish("tool_calls")}, false},
		{"bad role", []string{`{"choices":[{"index":0,"delta":{"role":"user","content":"x"}}]}`, ocFinish("stop")}, false},
		{"second choice ignored", []string{`{"choices":[{"index":1,"delta":{"content":"IGNORED"},"finish_reason":"stop"}]}`, ocText("a"), ocFinish("stop")}, true},
		{"bad json", []string{`{"choices":[`, ocFinish("stop")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
				sseHeaders(w)
				sendEvents(w, append(tc.events, "[DONE]")...)
			})
			resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
			if tc.ok {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if strings.Contains(resp.Message.Content, "IGNORED") {
					t.Fatal("choice index 1 leaked")
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error, got %+v", resp)
			}
			if resp != nil {
				t.Fatal("a failed stream must not return a response")
			}
			if srv.hits.Load() != 1 {
				t.Fatalf("request repeated after SSE data: %d", srv.hits.Load())
			}
		})
	}
}

func TestOpenAIStreamTooManyToolCalls(t *testing.T) {
	var ev []string
	for i := 0; i < 64; i++ {
		ev = append(ev, ocTool(i, "", "read_file", `{}`))
	}
	ev = append(ev, ocFinish("tool_calls"), "[DONE]")
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, ev...)
	})
	resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
	if err != nil || len(resp.Message.ToolCalls) != 64 {
		t.Fatalf("64 calls must be accepted: %v", err)
	}
}

func TestOpenAIStreamCompletionRules(t *testing.T) {
	t.Run("clean EOF after finish without DONE", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, ocText("ok"), ocFinish("stop"))
		})
		resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || resp.Message.Content != "ok" {
			t.Fatalf("%v %+v", err, resp)
		}
	})
	t.Run("DONE before finish is incomplete", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, ocText("ok"), "[DONE]")
		})
		_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if !errors.Is(err, ErrStreamIncomplete) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("EOF before finish after visible text", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, ocText("partial"))
		})
		var sink deltaSink
		resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), sink.add)
		if resp != nil || !errors.Is(err, ErrStreamIncomplete) {
			t.Fatalf("%v %+v", err, resp)
		}
		se := asStreamErr(t, err)
		if !se.Delivered || !se.Received {
			t.Fatalf("flags: %+v", se)
		}
		if srv.hits.Load() != 1 {
			t.Fatalf("retried after a visible delta: %d requests", srv.hits.Load())
		}
	})
	t.Run("event cut mid JSON is not applied", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, ocText("a"))
			_, _ = w.Write([]byte("data: " + ocFinish("stop")[:20]))
		})
		_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if !errors.Is(err, ErrStreamIncomplete) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("tool args cut off never become a response", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, ocTool(0, "a", "go_verify", `{"x":`))
		})
		resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if resp != nil || err == nil {
			t.Fatalf("got %+v %v", resp, err)
		}
	})
	t.Run("late usage after finish", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, ocText("a"), ocFinish("stop"))
			time.Sleep(50 * time.Millisecond)
			sendEvents(w, ocUsage, "[DONE]")
		})
		resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || !resp.Usage.Reported {
			t.Fatalf("%v %+v", err, resp)
		}
	})
	t.Run("usage that never arrives is accepted after grace", func(t *testing.T) {
		old := streamUsageGrace
		streamUsageGrace = 80 * time.Millisecond
		defer func() { streamUsageGrace = old }()
		release := make(chan struct{})
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, ocText("a"), ocFinish("stop"))
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
		defer close(release)
		start := time.Now()
		resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || resp.Message.Content != "a" || resp.Usage.Reported {
			t.Fatalf("%v %+v", err, resp)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatal("grace period not applied")
		}
	})
}

func TestOpenAIStreamInStreamErrorIsRedacted(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, ocText("a"), `{"error":{"message":"bad key `+testKey+` rejected"}}`)
	})
	_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("error must exist and not contain the key: %v", err)
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected redaction marker: %v", err)
	}
}

func TestOpenAIStreamHTTPErrors(t *testing.T) {
	t.Run("401 not retried and redacted", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			_, _ = w.Write([]byte("invalid " + testKey))
		})
		_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if !errors.Is(err, ErrUnauthorized) || strings.Contains(err.Error(), testKey) || srv.hits.Load() != 1 {
			t.Fatalf("%v hits=%d", err, srv.hits.Load())
		}
	})
	t.Run("503 then success retries before any body", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			if n < 3 {
				w.WriteHeader(503)
				return
			}
			sseHeaders(w)
			sendEvents(w, ocText("ok"), ocFinish("stop"), "[DONE]")
		})
		resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || resp.Message.Content != "ok" || srv.hits.Load() != 3 {
			t.Fatalf("%v hits=%d", err, srv.hits.Load())
		}
	})
	t.Run("retries exhausted", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) })
		_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if err == nil || srv.hits.Load() != maxAttempts {
			t.Fatalf("%v hits=%d", err, srv.hits.Load())
		}
	})
	t.Run("redirect is not followed", func(t *testing.T) {
		target := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		})
		_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if err == nil || target.hits.Load() != 0 || srv.hits.Load() != 1 {
			t.Fatalf("%v target=%d srv=%d", err, target.hits.Load(), srv.hits.Load())
		}
	})
	t.Run("unsafe base URL is refused", func(t *testing.T) {
		c := newTestOpenAI(t, "http://example.invalid/v1")
		if _, err := c.ChatStream(context.Background(), simpleReq(), nil); err == nil {
			t.Fatal("remote http must be refused")
		}
	})
}

func TestOpenAIStreamContentTypes(t *testing.T) {
	t.Run("json reply from a server that ignores stream", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"plain"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`))
		})
		var sink deltaSink
		resp, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), sink.add)
		if err != nil || resp.Message.Content != "plain" || !resp.Usage.Reported || sink.joined() != "" {
			t.Fatalf("%v %+v sink=%q", err, resp, sink.joined())
		}
		if srv.hits.Load() != 1 {
			t.Fatal("must not re-request")
		}
	})
	t.Run("html is rejected", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>proxy</html>"))
		})
		_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if !errors.Is(err, ErrStreamContentType) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("json with a bad tool call is rejected", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"x","arguments":"nope"}}]}}]}`))
		})
		if _, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil); err == nil {
			t.Fatal("invalid tool arguments accepted")
		}
	})
}

func TestOpenAIStreamRejectionAndDowngrade(t *testing.T) {
	isStream := func(b []byte) (stream, opts bool) {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(b, &m)
		_, opts = m["stream_options"]
		return string(m["stream"]) == "true", opts
	}
	t.Run("stream_options rejected then dropped for the session", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			b := srv_body(r)
			_, opts := isStream(b)
			if opts {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":"unknown field stream_options"}`))
				return
			}
			sseHeaders(w)
			sendEvents(w, ocText("ok"), ocFinish("stop"), "[DONE]")
		})
		c := newTestOpenAI(t, srv.URL)
		resp, err := c.ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || resp.StreamDowngraded || resp.Usage.Reported || srv.hits.Load() != 2 {
			t.Fatalf("%v %+v hits=%d", err, resp, srv.hits.Load())
		}
		if _, err := c.ChatStream(context.Background(), simpleReq(), nil); err != nil || srv.hits.Load() != 3 {
			t.Fatalf("second call: %v hits=%d", err, srv.hits.Load())
		}
		if c.noStream.Load() {
			t.Fatal("stream must stay enabled")
		}
	})
	t.Run("stream rejected falls back to one Chat and disables streaming", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			if st, _ := isStream(srv_body(r)); st {
				w.WriteHeader(422)
				_, _ = w.Write([]byte(`stream not supported`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"plain"},"finish_reason":"stop"}]}`))
		})
		c := newTestOpenAI(t, srv.URL)
		resp, err := c.ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || !resp.StreamDowngraded || resp.Message.Content != "plain" {
			t.Fatalf("%v %+v", err, resp)
		}
		// 1 stream with options, 1 stream without, 1 plain Chat.
		if srv.hits.Load() != 3 {
			t.Fatalf("hits=%d", srv.hits.Load())
		}
		resp, err = c.ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || resp.StreamDowngraded || srv.hits.Load() != 4 {
			t.Fatalf("after downgrade: %v hits=%d", err, srv.hits.Load())
		}
		if st, _ := isStream(srv.requests()[3].Body); st {
			t.Fatal("streaming must stay off after a downgrade")
		}
	})
	t.Run("an unrelated 400 does not disable streaming", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`context too long`))
		})
		c := newTestOpenAI(t, srv.URL)
		if _, err := c.ChatStream(context.Background(), simpleReq(), nil); err == nil || !strings.Contains(err.Error(), "400") {
			t.Fatalf("got %v", err)
		}
		if c.noStream.Load() {
			t.Fatal("streaming disabled by an unrelated rejection")
		}
	})
}

func TestOpenAIStreamCancellation(t *testing.T) {
	before := runtime.NumGoroutine()
	started := make(chan struct{})
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, ocText("first"))
		close(started)
		<-r.Context().Done()
	})
	c := newTestOpenAI(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan struct{})
	var sink deltaSink
	errc := make(chan error, 1)
	go func() {
		_, err := c.ChatStream(ctx, simpleReq(), func(d Delta) {
			sink.add(d)
			select {
			case <-got:
			default:
				close(got)
			}
		})
		errc <- err
	}()
	<-started
	<-got
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ChatStream did not return after cancel")
	}
	srv.CloseClientConnections()
	settleGoroutines(t, before)
}

func TestOpenAIStreamIdleTimeout(t *testing.T) {
	before := runtime.NumGoroutine()
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, ocText("one"))
		<-r.Context().Done()
	})
	c := NewOpenAIClient(Config{BaseURL: srv.URL, Timeout: 200 * time.Millisecond})
	start := time.Now()
	_, err := c.ChatStream(context.Background(), simpleReq(), nil)
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("idle timeout took too long")
	}
	if se := asStreamErr(t, err); !se.Delivered {
		t.Fatal("Delivered must be true after a visible delta")
	}
	srv.CloseClientConnections()
	settleGoroutines(t, before)
}

func TestOpenAIStreamNoTotalRequestTimeout(t *testing.T) {
	// A healthy stream may outlive cfg.Timeout as long as data keeps flowing.
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		for i := 0; i < 8; i++ {
			sendEvents(w, ocText("x"))
			time.Sleep(60 * time.Millisecond)
		}
		sendEvents(w, ocFinish("stop"), "[DONE]")
	})
	c := NewOpenAIClient(Config{BaseURL: srv.URL, Timeout: 250 * time.Millisecond})
	resp, err := c.ChatStream(context.Background(), simpleReq(), nil)
	if err != nil || resp.Message.Content != "xxxxxxxx" {
		t.Fatalf("%v %+v", err, resp)
	}
}

func TestOpenAIStreamTotalCap(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		for r.Context().Err() == nil {
			sendEvents(w, ocText("x"))
			time.Sleep(30 * time.Millisecond)
		}
	})
	c := NewOpenAIClient(Config{BaseURL: srv.URL, Timeout: 2 * time.Second})
	c.streamMaxTotal = 300 * time.Millisecond
	_, err := c.ChatStream(context.Background(), simpleReq(), nil)
	if !errors.Is(err, ErrStreamDeadline) {
		t.Fatalf("got %v", err)
	}
}

func TestOpenAIStreamSizeLimits(t *testing.T) {
	t.Run("line too long", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			_, _ = w.Write([]byte("data: " + strings.Repeat("a", maxSSELineBytes+5) + "\n\n"))
		})
		_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if !errors.Is(err, ErrStreamLineTooLong) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("content over the cap", func(t *testing.T) {
		chunk := strings.Repeat("a", 200<<10)
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			for i := 0; i < 30; i++ {
				if _, err := w.Write([]byte("data: " + ocText(chunk) + "\n\n")); err != nil {
					return
				}
			}
			sendEvents(w, ocFinish("stop"), "[DONE]")
		})
		_, err := newTestOpenAI(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if !errors.Is(err, ErrStreamTooLarge) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestStreamEncodingKeepsPromptPrefixIdentical(t *testing.T) {
	c := NewOpenAIClient(Config{BaseURL: "http://127.0.0.1:1/v1", Model: "m"})
	req := Request{Messages: stabilityMessages(), Tools: stabilityTools()}
	plain, err := c.encode(req)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := c.encodePayload(req, map[string]any{"stream": true, "stream_options": map[string]any{"include_usage": true}})
	if err != nil {
		t.Fatal(err)
	}
	var a, b map[string]json.RawMessage
	if err := json.Unmarshal(plain, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stream, &b); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"messages", "tools", "model", "temperature", "max_tokens"} {
		if string(a[k]) != string(b[k]) {
			t.Fatalf("%s differs between Chat and ChatStream bodies", k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok && k != "stream" && k != "stream_options" {
			t.Fatalf("unexpected extra key %q", k)
		}
	}
	// encode() itself must be byte-for-byte what it was.
	if strings.Contains(string(plain), `"stream"`) {
		t.Fatal("plain Chat body gained stream keys")
	}
}

func TestOpenAIStreamClientRetriesUseSleep(t *testing.T) {
	var slept int
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(429)
			return
		}
		sseHeaders(w)
		sendEvents(w, ocFinish("stop"), "[DONE]")
	})
	c := newTestOpenAI(t, srv.URL)
	c.sleep = func(ctx context.Context, d time.Duration) error {
		slept++
		if d != 2*time.Second {
			t.Errorf("Retry-After ignored: %v", d)
		}
		return nil
	}
	if _, err := c.ChatStream(context.Background(), simpleReq(), nil); err != nil || slept != 1 {
		t.Fatalf("%v slept=%d", err, slept)
	}
}

func srv_body(r *http.Request) []byte {
	b, _ := io.ReadAll(r.Body)
	return b
}

func TestOpenAIStreamToolArgumentBytesCountTowardsTheCap(t *testing.T) {
	st := newOpenAIStream(func(Delta) {}, "")
	chunk := strings.Repeat("a", 900<<10)
	var err error
	for i := 0; i < 6 && err == nil; i++ {
		_, err = st.event([]byte(ocTool(0, "a", "read_file", chunk)))
	}
	if !errors.Is(err, ErrStreamTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestOpenAIStreamHeaderStallTimesOutAndRetriesBeforeAnyBody(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	c := NewOpenAIClient(Config{BaseURL: srv.URL, Timeout: 100 * time.Millisecond})
	c.backoffBase = time.Millisecond
	c.sleep = func(context.Context, time.Duration) error { return nil }
	start := time.Now()
	_, err := c.ChatStream(context.Background(), simpleReq(), nil)
	if err == nil {
		t.Fatal("expected a timeout")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("header timeout not applied: %v", time.Since(start))
	}
	if srv.hits.Load() != maxAttempts {
		t.Fatalf("hits=%d want %d (retry is allowed only before any body)", srv.hits.Load(), maxAttempts)
	}
}

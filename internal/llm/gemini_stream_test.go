package llm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func gtext(s string) string {
	return `{"candidates":[{"content":{"role":"model","parts":[{"text":` + jsonStr(s) + `}]},"index":0}]}`
}

func gfinish(reason, usage string) string {
	u := ""
	if usage != "" {
		u = `,"usageMetadata":` + usage
	}
	return `{"candidates":[{"content":{"role":"model","parts":[{"text":""}]},"finishReason":` + jsonStr(reason) + `,"index":0}]` + u + `}`
}

func gcall(name, args, sig string) string {
	part := `{"functionCall":{"name":` + jsonStr(name) + `,"args":` + args + `}`
	if sig != "" {
		part += `,"thoughtSignature":` + jsonStr(sig)
	}
	part += `}`
	return `{"candidates":[{"content":{"role":"model","parts":[` + part + `]},"index":0}]}`
}

const gUsage = `{"promptTokenCount":50,"candidatesTokenCount":5,"totalTokenCount":55,"cachedContentTokenCount":32}`

func TestGeminiStreamTextAndUsage(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, gtext("مرحبا "), gtext("بالعالم"), gfinish("STOP", gUsage))
	})
	c := newTestGemini(t, srv.URL)
	var sink deltaSink
	resp, err := c.ChatStream(context.Background(), simpleReq(), sink.add)
	if err != nil {
		t.Fatal(err)
	}
	if sink.joined() != "مرحبا بالعالم" || resp.Message.Content != "مرحبا بالعالم" || resp.FinishReason != "STOP" {
		t.Fatalf("%q %+v", sink.joined(), resp)
	}
	if n, ok := resp.Usage.CacheTokens(); !ok || n != 32 || resp.Usage.PromptTokens != 50 {
		t.Fatalf("usage %+v", resp.Usage)
	}
	req := srv.requests()[0]
	if !strings.HasSuffix(req.Path, ":streamGenerateContent") || req.Query != "alt=sse" {
		t.Fatalf("endpoint %q ? %q", req.Path, req.Query)
	}
	if req.Header.Get("x-goog-api-key") != testKey {
		t.Fatal("key header missing")
	}
	if strings.Contains(req.Query, testKey) || strings.Contains(req.Path, testKey) {
		t.Fatal("key leaked into the URL")
	}
}

func TestGeminiStreamNoDoneSentinelNeeded(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendBytewise(w, "data: "+gtext("a")+"\r\n\r\ndata: "+gfinish("STOP", "")+"\r\n\r\n")
	})
	resp, err := newTestGemini(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
	if err != nil || resp.Message.Content != "a" || resp.Usage.Reported {
		t.Fatalf("%v %+v", err, resp)
	}
}

func TestGeminiStreamFunctionCallsAndSignatures(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w,
			gtext("checking"),
			`{"candidates":[{"content":{"parts":[{"text":"hidden thought","thought":true}]},"index":0}]}`,
			gcall("read_file", `{"path":"a.go"}`, "sig-1"),
			gcall("list_dir", `{"path":"."}`, ""),
			gfinish("STOP", gUsage))
	})
	var sink deltaSink
	resp, err := newTestGemini(t, srv.URL).ChatStream(context.Background(), simpleReq(), sink.add)
	if err != nil {
		t.Fatal(err)
	}
	if sink.joined() != "checking" || strings.Contains(resp.Message.Content, "hidden") {
		t.Fatalf("thought part leaked: %q / %q", sink.joined(), resp.Message.Content)
	}
	calls := resp.Message.ToolCalls
	if len(calls) != 2 || calls[0].Function.Name != "read_file" || calls[0].ThoughtSignature != "sig-1" ||
		calls[0].Function.Arguments != `{"path":"a.go"}` || calls[1].ThoughtSignature != "" || calls[0].ID == calls[1].ID || calls[0].ID == "" {
		t.Fatalf("calls %+v", calls)
	}
}

func TestGeminiStreamFailures(t *testing.T) {
	cases := []struct {
		name      string
		events    []string
		delivered bool
		is        error
		contains  string
	}{
		{"no finish reason", []string{gtext("a")}, true, ErrStreamIncomplete, ""},
		{"block reason", []string{`{"promptFeedback":{"blockReason":"SAFETY"}}`}, false, nil, "prompt blocked"},
		{"safety after text", []string{gtext("partial"), gfinish("SAFETY", "")}, true, nil, "terminated with SAFETY"},
		{"malformed call", []string{gfinish("MALFORMED_FUNCTION_CALL", "")}, false, nil, "MALFORMED_FUNCTION_CALL"},
		{"bad json", []string{`{"candidates":[`}, false, nil, "decode"},
		{"empty call name", []string{gcall("", `{}`, ""), gfinish("STOP", "")}, false, nil, "invalid tool call"},
		{"error event", []string{`{"error":{"code":500,"message":"boom ` + testKey + `"}}`}, false, nil, "provider error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
				sseHeaders(w)
				sendEvents(w, tc.events...)
			})
			resp, err := newTestGemini(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
			if err == nil || resp != nil {
				t.Fatalf("expected failure, got %+v %v", resp, err)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("want %v got %v", tc.is, err)
			}
			if tc.contains != "" && !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("want %q in %v", tc.contains, err)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Fatal("key leaked in error")
			}
			if se := asStreamErr(t, err); se.Delivered != tc.delivered {
				t.Fatalf("Delivered=%v want %v", se.Delivered, tc.delivered)
			}
			if srv.hits.Load() != 1 {
				t.Fatalf("request repeated: %d", srv.hits.Load())
			}
		})
	}
}

func TestGeminiStreamCandidatesAndGrounding(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w,
			`{"candidates":[{"content":{"parts":[{"text":"A"}]},"index":0},{"content":{"parts":[{"text":"OTHER"}]},"index":1}]}`,
			`{"candidates":[{"content":{"parts":[{"text":"B"}]},"index":0,"groundingMetadata":{"groundingChunks":[`+
				`{"web":{"uri":"https://a.example/x","title":"A"}},{"web":{"uri":"http://insecure.example","title":"no"}}]}}]}`,
			`{"candidates":[{"content":{"parts":[]},"index":0,"finishReason":"STOP","groundingMetadata":{"groundingChunks":[`+
				`{"web":{"uri":"https://a.example/x","title":"A"}},{"web":{"uri":"https://b.example","title":""}}]}}]}`)
	})
	resp, err := newTestGemini(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "AB\n\nSources:\n- [A](https://a.example/x)\n- [https://b.example](https://b.example)"
	if resp.Message.Content != want {
		t.Fatalf("got %q want %q", resp.Message.Content, want)
	}
}

func TestGeminiStreamHTTPAndContentType(t *testing.T) {
	t.Run("json on the stream endpoint is an error", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"candidates":[]}]`))
		})
		_, err := newTestGemini(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if !errors.Is(err, ErrStreamContentType) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("invalid key is unauthorized, not a downgrade", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`))
		})
		c := newTestGemini(t, srv.URL)
		_, err := c.ChatStream(context.Background(), simpleReq(), nil)
		if !errors.Is(err, ErrUnauthorized) || c.noStream.Load() || srv.hits.Load() != 1 {
			t.Fatalf("%v noStream=%v hits=%d", err, c.noStream.Load(), srv.hits.Load())
		}
	})
	t.Run("rejection falls back to generateContent once and disables streaming", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`streaming not enabled`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"plain"}]},"finishReason":"STOP"}]}`))
		})
		c := newTestGemini(t, srv.URL)
		resp, err := c.ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || !resp.StreamDowngraded || resp.Message.Content != "plain" {
			t.Fatalf("%v %+v", err, resp)
		}
		resp, err = c.ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || resp.StreamDowngraded || srv.hits.Load() != 3 {
			t.Fatalf("%v hits=%d", err, srv.hits.Load())
		}
		if strings.HasSuffix(srv.requests()[2].Path, ":streamGenerateContent") {
			t.Fatal("stream endpoint used after downgrade")
		}
	})
	t.Run("503 retried before the body", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			if n == 1 {
				w.WriteHeader(503)
				return
			}
			sseHeaders(w)
			sendEvents(w, gtext("ok"), gfinish("STOP", ""))
		})
		resp, err := newTestGemini(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || resp.Message.Content != "ok" || srv.hits.Load() != 2 {
			t.Fatalf("%v hits=%d", err, srv.hits.Load())
		}
	})
}

func TestGeminiStreamTimeouts(t *testing.T) {
	t.Run("stall after finish is accepted after grace", func(t *testing.T) {
		old := streamUsageGrace
		streamUsageGrace = 80 * time.Millisecond
		defer func() { streamUsageGrace = old }()
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, gtext("a"), gfinish("STOP", ""))
			<-r.Context().Done()
		})
		resp, err := newTestGemini(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil)
		if err != nil || resp.Message.Content != "a" {
			t.Fatalf("%v %+v", err, resp)
		}
	})
	t.Run("stall before finish is an idle error", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, gtext("a"))
			<-r.Context().Done()
		})
		c := NewGeminiClient(Config{BaseURL: srv.URL, Timeout: 200 * time.Millisecond})
		if _, err := c.ChatStream(context.Background(), simpleReq(), nil); !errors.Is(err, ErrStreamIdle) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			sendEvents(w, gtext("a"))
			<-r.Context().Done()
		})
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(100 * time.Millisecond); cancel() }()
		_, err := newTestGemini(t, srv.URL).ChatStream(ctx, simpleReq(), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestGeminiStreamTooManyToolCalls(t *testing.T) {
	var ev []string
	for i := 0; i < 65; i++ {
		ev = append(ev, gcall("read_file", `{}`, ""))
	}
	ev = append(ev, gfinish("STOP", ""))
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, ev...)
	})
	if _, err := newTestGemini(t, srv.URL).ChatStream(context.Background(), simpleReq(), nil); err == nil || !strings.Contains(err.Error(), "too many tool calls") {
		t.Fatalf("got %v", err)
	}
}

func TestGeminiStreamBodyMatchesChatBody(t *testing.T) {
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			sseHeaders(w)
			sendEvents(w, gfinish("STOP", ""))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"STOP"}]}`))
	})
	c := newTestGemini(t, srv.URL)
	req := Request{Messages: stabilityMessages(), Tools: stabilityTools()}
	if _, err := c.ChatStream(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	var streamBody, chatBody []byte
	for _, r := range srv.requests() {
		if strings.HasSuffix(r.Path, ":streamGenerateContent") {
			streamBody = r.Body
		} else {
			chatBody = r.Body
		}
	}
	if string(streamBody) != string(chatBody) || len(chatBody) == 0 {
		t.Fatalf("gemini stream and chat bodies differ:\n%s\n%s", streamBody, chatBody)
	}
}

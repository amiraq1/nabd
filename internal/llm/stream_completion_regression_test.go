package llm

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// serveHoldOpen flushes the already-written stream payload and then keeps the
// connection open. It reports when the client closed the response body.
func serveHoldOpen(w http.ResponseWriter, r *http.Request, keepalive bool, release <-chan struct{}, closed chan<- struct{}) {
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			close(closed)
			return
		case <-release:
			return
		case <-ticker.C:
			if !keepalive {
				continue
			}
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				close(closed)
				return
			}
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		}
	}
}

func TestOpenAIStreamReturnsPromptlyAfterDone(t *testing.T) {
	for _, keepalive := range []bool{false, true} {
		name := "silent"
		if keepalive {
			name = "keepalive"
		}
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			closed := make(chan struct{})
			srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
				sseHeaders(w)
				sendEvents(w, ocText("ok"), ocFinish("stop"), ocUsage, "[DONE]")
				serveHoldOpen(w, r, keepalive, release, closed)
			})
			t.Cleanup(func() { close(release) })

			c := newTestOpenAI(t, srv.URL)
			c.streamMaxTotal = 2 * time.Second
			start := time.Now()
			resp, err := c.ChatStream(context.Background(), simpleReq(), nil)
			elapsed := time.Since(start)
			if err != nil || resp == nil || resp.Message.Content != "ok" {
				t.Fatalf("response=%+v err=%v; want success after [DONE]", resp, err)
			}
			if !resp.Usage.Reported || resp.Usage.PromptTokens != 100 {
				t.Fatalf("usage before [DONE] was lost: %+v", resp.Usage)
			}
			if elapsed > time.Second {
				t.Fatalf("ChatStream took %v after [DONE]; want a prompt return", elapsed)
			}
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Fatal("response body was not closed after [DONE]")
			}
		})
	}
}

// Gemini sends no [DONE]. After finishReason it waits a fixed grace period for
// a late usage chunk. Keep-alive comments must not extend that wait.
func TestGeminiStreamReturnsAfterFinishWithoutDone(t *testing.T) {
	for _, keepalive := range []bool{false, true} {
		name := "silent"
		if keepalive {
			name = "keepalive"
		}
		t.Run(name, func(t *testing.T) {
			old := streamUsageGrace
			streamUsageGrace = 120 * time.Millisecond
			defer func() { streamUsageGrace = old }()

			release := make(chan struct{})
			closed := make(chan struct{})
			srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
				sseHeaders(w)
				sendEvents(w, gtext("ok"), gfinish("STOP", gUsage))
				serveHoldOpen(w, r, keepalive, release, closed)
			})
			t.Cleanup(func() { close(release) })

			c := newTestGemini(t, srv.URL)
			c.streamMaxTotal = 2 * time.Second
			start := time.Now()
			resp, err := c.ChatStream(context.Background(), simpleReq(), nil)
			elapsed := time.Since(start)
			if err != nil || resp == nil || resp.Message.Content != "ok" || resp.FinishReason != "STOP" {
				t.Fatalf("response=%+v err=%v; want success after the finish event", resp, err)
			}
			if !resp.Usage.Reported || resp.Usage.PromptTokens != 50 {
				t.Fatalf("usage in the finish event was lost: %+v", resp.Usage)
			}
			if elapsed > time.Second {
				t.Fatalf("ChatStream took %v after finish; want bounded return", elapsed)
			}
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Fatal("response body was not closed after the finish event")
			}
		})
	}
}

func TestGeminiStreamKeepsLateUsageAfterFinish(t *testing.T) {
	old := streamUsageGrace
	streamUsageGrace = 200 * time.Millisecond
	defer func() { streamUsageGrace = old }()

	release := make(chan struct{})
	closed := make(chan struct{})
	srv := newFakeServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sendEvents(w, gtext("ok"), gfinish("STOP", ""))
		time.Sleep(50 * time.Millisecond)
		sendEvents(w, `{"usageMetadata":`+gUsage+`}`)
		serveHoldOpen(w, r, false, release, closed)
	})
	t.Cleanup(func() { close(release) })

	c := newTestGemini(t, srv.URL)
	c.streamMaxTotal = 2 * time.Second
	start := time.Now()
	resp, err := c.ChatStream(context.Background(), simpleReq(), nil)
	elapsed := time.Since(start)
	if err != nil || resp == nil || resp.Message.Content != "ok" {
		t.Fatalf("response=%+v err=%v; want success with late usage", resp, err)
	}
	if !resp.Usage.Reported || resp.Usage.PromptTokens != 50 {
		t.Fatalf("late usage after finish was lost: %+v", resp.Usage)
	}
	if elapsed > time.Second {
		t.Fatalf("ChatStream took %v; want bounded return", elapsed)
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("response body was not closed after the finish event")
	}
}

package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type shortReadCounter struct {
	r         io.Reader
	chunkSize int
	consumed  int
}

func (r *shortReadCounter) Read(p []byte) (int, error) {
	if len(p) > r.chunkSize {
		p = p[:r.chunkSize]
	}
	n, err := r.r.Read(p)
	r.consumed += n
	return n, err
}

func TestWireLimitReaderExactLimitAndArbitrarySplits(t *testing.T) {
	const limit = 17
	src := &shortReadCounter{r: strings.NewReader(strings.Repeat("a", limit)), chunkSize: 3}
	limited := &wireLimitReader{r: src, limit: limit}
	got, err := io.ReadAll(limited)
	if err != nil {
		t.Fatalf("ReadAll at exact limit: %v", err)
	}
	if len(got) != limit || src.consumed != limit || string(got) != strings.Repeat("a", limit) {
		t.Fatalf("got %d bytes, consumed %d; want %d", len(got), src.consumed, limit)
	}
}

func TestWireLimitReaderProbesOnlyOneOverflowByte(t *testing.T) {
	const limit = 17
	src := &shortReadCounter{r: strings.NewReader(strings.Repeat("b", limit+20)), chunkSize: 2}
	limited := &wireLimitReader{r: src, limit: limit}
	got, err := io.ReadAll(limited)
	if !errors.Is(err, ErrStreamWireTooLarge) {
		t.Fatalf("ReadAll error = %v, want ErrStreamWireTooLarge", err)
	}
	if len(got) != limit || src.consumed != limit+1 {
		t.Fatalf("delivered %d bytes and consumed %d; want %d and %d", len(got), src.consumed, limit, limit+1)
	}
	if _, err := limited.Read(make([]byte, 8)); !errors.Is(err, ErrStreamWireTooLarge) || src.consumed != limit+1 {
		t.Fatalf("subsequent read = %v, consumed = %d; expected stable overflow without more reads", err, src.consumed)
	}
}

func readSSEWithWireLimit(raw string, limit int64) ([]string, int, error) {
	src := &shortReadCounter{r: strings.NewReader(raw), chunkSize: 5}
	limited := &wireLimitReader{r: src, limit: limit}
	reader := newSSEReader(limited)
	var events []string
	for {
		data, err := reader.next()
		if err != nil {
			return events, src.consumed, err
		}
		events = append(events, string(data))
	}
}

func TestSSEWireLimitCountsCommentsMetadataAndEvents(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "large comments",
			raw:  strings.Repeat(":"+strings.Repeat("c", 40)+"\r\n", 8),
		},
		{
			name: "repeated metadata events",
			raw:  strings.Repeat("event: update\r\nid: 7\r\ndata: {}\r\n\r\n", 8),
		},
		{
			name: "many small events combined",
			raw:  strings.Repeat("data: x\n\n", 12),
		},
		{
			name: "single oversized response event",
			raw:  "data: " + strings.Repeat("x", 300) + "\n\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit := int64(len(tc.raw) - 1)
			_, consumed, err := readSSEWithWireLimit(tc.raw, limit)
			if !errors.Is(err, ErrStreamWireTooLarge) {
				t.Fatalf("parser error = %v, want ErrStreamWireTooLarge", err)
			}
			if consumed != len(tc.raw) {
				t.Fatalf("consumed %d bytes, want exactly %d (limit plus one)", consumed, len(tc.raw))
			}
		})
	}
}

func TestSSEWireLimitPreservesLFAndCRLFParsing(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "LF", raw: "data: first\n\ndata: second\n\n"},
		{name: "CRLF", raw: "data: first\r\n\r\ndata: second\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, consumed, err := readSSEWithWireLimit(tc.raw, int64(len(tc.raw)))
			if !errors.Is(err, io.EOF) {
				t.Fatalf("parser error = %v, want EOF", err)
			}
			if consumed != len(tc.raw) || len(events) != 2 || events[0] != "first" || events[1] != "second" {
				t.Fatalf("events %q, consumed %d", events, consumed)
			}
		})
	}
}

func TestWireLimitReaderReturnsInterruptedReadError(t *testing.T) {
	wantErr := errors.New("test interruption")
	src := &interruptedWireReader{remaining: []byte("data: x\n\n"), err: wantErr}
	limited := &wireLimitReader{r: src, limit: 100}
	_, err := io.ReadAll(limited)
	if !errors.Is(err, wantErr) {
		t.Fatalf("ReadAll error = %v, want interrupted read error", err)
	}
}

type interruptedWireReader struct {
	remaining []byte
	err       error
}

func (r *interruptedWireReader) Read(p []byte) (int, error) {
	if len(r.remaining) > 0 {
		n := copy(p, r.remaining)
		r.remaining = r.remaining[n:]
		return n, nil
	}
	return 0, r.err
}

func runWireLimitedTestStream(t *testing.T, ctx context.Context, raw string, wireLimit int64, state sseState) (*Response, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, raw)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}))
	t.Cleanup(server.Close)
	return runStream(ctx, streamSpec{
		client:    server.Client(),
		endpoint:  server.URL,
		wireLimit: wireLimit,
		header:    func(*http.Request) {},
		timeout:   time.Second,
		total:     2 * time.Second,
	}, state)
}

func TestOpenAIStreamStopsAtDoneWithinWireLimit(t *testing.T) {
	beforeDone := "data: " + ocTool(0, "call-id", "read_file", `{"path":"safe.txt"}`) + "\n\n" +
		"data: " + ocFinish("tool_calls") + "\n\n"
	done := beforeDone + "data: [DONE]\n\n"
	raw := done + strings.Repeat(":x\n", 100)
	response, err := runWireLimitedTestStream(t, context.Background(), raw, int64(len(done)), newOpenAIStream(nil, ""))
	if err != nil || response == nil || len(response.Message.ToolCalls) != 1 {
		t.Fatalf("response=%+v err=%v; want success at [DONE]", response, err)
	}
}

func TestOpenAIStreamRejectsWireOverflowBeforeDone(t *testing.T) {
	complete := "data: " + ocTool(0, "call-id", "read_file", `{"path":"safe.txt"}`) + "\n\n" +
		"data: " + ocFinish("tool_calls") + "\n\n" + "data: [DONE]\n\n"
	prefix := strings.Repeat(":x\n", 100)
	raw := prefix + complete
	response, err := runWireLimitedTestStream(t, context.Background(), raw, int64(len(prefix))+10, newOpenAIStream(nil, ""))
	if response != nil || !errors.Is(err, ErrStreamWireTooLarge) {
		t.Fatalf("response=%+v err=%v; want nil response and wire-limit error", response, err)
	}
}

func TestGeminiStreamRejectsWireOverflowAfterFinishWithoutReturningPartialTool(t *testing.T) {
	beforeFinish := "data: " + gcall("read_file", `{"path":"safe.txt"}`, "") + "\n\n" +
		"data: " + gfinish("STOP", "") + "\n\n"
	raw := beforeFinish + strings.Repeat(":x\n", 100)
	response, err := runWireLimitedTestStream(t, context.Background(), raw, int64(len(beforeFinish)), newGeminiStream(nil, ""))
	if response != nil || !errors.Is(err, ErrStreamWireTooLarge) {
		t.Fatalf("response=%+v err=%v; want nil response and wire-limit error", response, err)
	}
}

func TestGeminiStreamRejectsWireOverflowBeforeFinish(t *testing.T) {
	beforeFinish := "data: " + gcall("read_file", `{"path":"safe.txt"}`, "") + "\n\n"
	prefix := strings.Repeat(":x\n", 100)
	raw := prefix + beforeFinish + "data: " + gfinish("STOP", "") + "\n\n" + "data: [DONE]\n\n"
	response, err := runWireLimitedTestStream(t, context.Background(), raw, int64(len(prefix))+10, newGeminiStream(nil, ""))
	if response != nil || !errors.Is(err, ErrStreamWireTooLarge) {
		t.Fatalf("response=%+v err=%v; want nil response and wire-limit error", response, err)
	}
}

func TestStreamCancellationAtWireLimit(t *testing.T) {
	const wireLimit = 96
	written := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, strings.Repeat(":x\n", wireLimit/3))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		close(written)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := runStream(ctx, streamSpec{
			client:    server.Client(),
			endpoint:  server.URL,
			wireLimit: wireLimit,
			header:    func(*http.Request) {},
			timeout:   time.Second,
			total:     2 * time.Second,
		}, newOpenAIStream(nil, ""))
		result <- err
	}()
	<-written
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stream error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not stop after cancellation at the wire limit")
	}
}

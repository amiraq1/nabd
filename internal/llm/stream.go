package llm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"
)

// Delta is one piece of visible assistant text. Tool-call fragments are never
// surfaced: tools are only reported once the whole reply has been validated.
type Delta struct {
	Text string
}

// StreamClient is an optional capability of a Client. ChatStream runs
// synchronously like Chat. onDelta is called only from the calling goroutine,
// one call at a time, and never after ChatStream returns. The returned
// Response is complete and validated; partial text is never part of it.
type StreamClient interface {
	ChatStream(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error)
}

// StreamError wraps a failed stream and says how far it got, so callers can
// decide how to present it without re-sending the request.
type StreamError struct {
	Err error
	// Delivered reports that at least one non-empty text delta reached onDelta.
	Delivered bool
	// Received reports that at least one SSE event was read from the body.
	Received bool
}

func (e *StreamError) Error() string { return e.Err.Error() }
func (e *StreamError) Unwrap() error { return e.Err }

var (
	ErrStreamWireTooLarge  = errors.New("stream response exceeds the total wire-size limit")
	ErrStreamLineTooLong   = errors.New("stream line exceeds the size limit")
	ErrStreamEventTooLarge = errors.New("stream event exceeds the size limit")
	ErrStreamTooLarge      = errors.New("stream content exceeds the size limit")
	ErrStreamTooManyEvents = errors.New("stream has too many events")
	ErrStreamIncomplete    = errors.New("stream ended before the reply was complete")
	ErrStreamIdle          = errors.New("stream stalled: no data within the timeout")
	ErrStreamDeadline      = errors.New("stream exceeded the maximum duration")
	ErrStreamContentType   = errors.New("unexpected stream content type")
)

const (
	maxStreamWireBytes = 8 << 20
	maxSSELineBytes    = 256 << 10
	maxSSEEventBytes   = 1 << 20
	maxStreamContent   = 4 << 20
	maxStreamEvents    = 200_000
	maxIDNameBytes     = 256
	minStreamTotal     = 10 * time.Minute
)

// streamUsageGrace is how long to wait for more stream data after a finish
// signal that has no explicit end marker, so a late usage event can still
// arrive. The wait is fixed: keep-alive comments do not extend it. OpenAI
// [DONE] ends the stream at once; Gemini has no [DONE] and uses finishReason
// followed by this fixed grace wait.
var streamUsageGrace = 3 * time.Second

// streamTotal is the overall cap for one stream: max(timeout, 10 minutes).
func streamTotal(timeout, override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	return max(timeout, minStreamTotal)
}

// newStreamHTTPClient mirrors newLLMHTTPClient (loopback policy, proxy policy,
// no redirects) but drops http.Client.Timeout, which would cut a healthy stream
// at the request timeout. Time to first byte is bounded by
// ResponseHeaderTimeout; stalls and total length are bounded by streamWatch.
func newStreamHTTPClient(baseURL string, timeout time.Duration, getResolver func() loopbackResolver) *http.Client {
	hc := newLLMHTTPClient(baseURL, 0, getResolver)
	if tr, ok := hc.Transport.(*http.Transport); ok {
		tr.ResponseHeaderTimeout = timeout
	}
	return hc
}

// ---- SSE parsing -----------------------------------------------------------

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// sseReader parses text/event-stream per the WHATWG rules that matter for LLM
// APIs: LF, CRLF and lone CR line ends, comments, multi-line data, a leading
// BOM, and discarding an event that is cut off at EOF. Reads may split lines,
// events and UTF-8 anywhere; nothing here assumes one Read equals one event.
type sseReader struct {
	br         *bufio.Reader
	line       []byte
	data       []byte
	has        bool
	first      bool
	pendingErr error
	maxLine    int
	maxEvent   int
}

func newSSEReader(r io.Reader) *sseReader {
	return &sseReader{
		br:       bufio.NewReaderSize(r, 16<<10),
		first:    true,
		maxLine:  maxSSELineBytes,
		maxEvent: maxSSEEventBytes,
	}
}

func (s *sseReader) readLine() ([]byte, error) {
	s.line = s.line[:0]
	for {
		b, err := s.br.ReadByte()
		if err != nil {
			return nil, err
		}
		switch b {
		case '\n':
			return s.line, nil
		case '\r':
			p, perr := s.br.Peek(1)
			if perr == nil {
				if p[0] == '\n' {
					_, _ = s.br.Discard(1)
				}
			} else if perr != io.EOF {
				s.pendingErr = perr
			}
			return s.line, nil
		}
		if len(s.line) >= s.maxLine {
			return nil, ErrStreamLineTooLong
		}
		s.line = append(s.line, b)
	}
}

// next returns the data of the next dispatched event. The slice is only valid
// until the following call. io.EOF means the stream ended cleanly at a line
// boundary; an unterminated trailing event is discarded.
func (s *sseReader) next() ([]byte, error) {
	for {
		line, err := s.readLine()
		if err != nil {
			return nil, err
		}
		if s.first {
			s.first = false
			line = bytes.TrimPrefix(line, utf8BOM)
		}
		if len(line) == 0 {
			if !s.has {
				if s.pendingErr != nil {
					err := s.pendingErr
					s.pendingErr = nil
					return nil, err
				}
				continue
			}
			out := s.data
			s.data = s.data[:0]
			s.has = false
			return out, nil
		}
		if line[0] == ':' {
			continue
		}
		name, value := line, []byte(nil)
		if i := bytes.IndexByte(line, ':'); i >= 0 {
			name, value = line[:i], line[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		if string(name) != "data" {
			continue
		}
		need := len(value)
		if s.has {
			need += len(s.data) + 1
		}
		if need > s.maxEvent {
			return nil, ErrStreamEventTooLarge
		}
		if s.has {
			s.data = append(s.data, '\n')
		}
		s.data = append(s.data, value...)
		s.has = true
	}
}

// ---- timers and transport --------------------------------------------------

// streamWatch enforces an idle timeout and an overall cap by cancelling the
// stream context with a cause. It is driven from the single reading goroutine.
type streamWatch struct {
	cancel context.CancelCauseFunc
	idle   time.Duration
	timer  *time.Timer
	total  *time.Timer
	frozen bool
}

func newStreamWatch(cancel context.CancelCauseFunc, idle, total time.Duration) *streamWatch {
	w := &streamWatch{cancel: cancel, idle: idle}
	w.total = time.AfterFunc(total, func() { cancel(ErrStreamDeadline) })
	return w
}

func (w *streamWatch) arm() {
	w.timer = time.AfterFunc(w.idle, func() { w.cancel(ErrStreamIdle) })
}

func (w *streamWatch) touch() {
	if w.timer != nil && !w.frozen {
		w.timer.Reset(w.idle)
	}
}

func (w *streamWatch) setIdle(d time.Duration) {
	w.idle = d
	w.touch()
}

// freezeGrace sets a fixed post-finish grace timer. Later reads, including
// keep-alive comments, do not reset it.
func (w *streamWatch) freezeGrace(d time.Duration) {
	w.idle = d
	w.frozen = true
	if w.timer != nil {
		w.timer.Reset(d)
	}
}

func (w *streamWatch) stop() {
	w.total.Stop()
	if w.timer != nil {
		w.timer.Stop()
	}
}

// wireLimitReader caps response-body consumption and probes at most one byte
// past the limit to distinguish exact EOF from overflow.
type wireLimitReader struct {
	r        io.Reader
	limit    int64
	read     int64
	overflow bool
}

func (r *wireLimitReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.overflow {
		return 0, ErrStreamWireTooLarge
	}
	if r.read < r.limit {
		remaining := r.limit - r.read
		if int64(len(p)) > remaining {
			p = p[:int(remaining)]
		}
		n, err := r.r.Read(p)
		r.read += int64(n)
		return n, err
	}
	var probe [1]byte
	n, err := r.r.Read(probe[:])
	if n > 0 {
		r.overflow = true
		return 0, ErrStreamWireTooLarge
	}
	return 0, err
}

type touchReader struct {
	r io.Reader
	w *streamWatch
}

func (t *touchReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		t.w.touch()
	}
	return n, err
}

// streamCause maps a read failure to the most useful error: the caller's own
// cancellation first, then our idle/total timeouts, else the raw error.
func streamCause(parent, sctx context.Context, err error) error {
	if perr := parent.Err(); perr != nil {
		return perr
	}
	if cause := context.Cause(sctx); cause != nil && (errors.Is(cause, ErrStreamIdle) || errors.Is(cause, ErrStreamDeadline)) {
		return cause
	}
	return err
}

func mediaType(h http.Header) string {
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		return ""
	}
	return mt
}

// streamRejected means the provider answered 400/422 to the streaming request
// before any body was read. Nothing was generated, so a different request shape
// (or a plain Chat call) is safe.
type streamRejected struct {
	Status int
	Msg    string
}

func (e *streamRejected) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Msg) }

type streamOpener struct {
	client   *http.Client
	endpoint string
	body     []byte
	secret   string
	header   func(*http.Request)
	timeout  time.Duration
	sleep    func(context.Context, time.Duration) error
	backoff  func(int) time.Duration
	authBody func(status int, raw string) bool
}

// open sends the request, retrying only before any response body exists
// (connection errors, 429, 5xx), with the same policy as Chat.
func (o *streamOpener) open(ctx context.Context) (*http.Response, error) {
	var lastErr error
	var wait time.Duration
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			if wait <= 0 {
				wait = o.backoff(attempt)
			}
			if err := o.sleep(ctx, wait); err != nil {
				return nil, err
			}
			wait = 0
		}
		resp, retryable, retryAfter, err := o.once(ctx)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !retryable {
			return nil, err
		}
		wait = min(retryAfter, maxRetryAfter)
	}
	return nil, fmt.Errorf("after %d attempts: %w", maxAttempts, lastErr)
}

func (o *streamOpener) once(ctx context.Context) (*http.Response, bool, time.Duration, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint, bytes.NewReader(o.body))
	if err != nil {
		return nil, false, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	o.header(httpReq)

	resp, err := o.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, 0, ctx.Err()
		}
		if errors.Is(err, errNonLoopbackAddress) {
			return nil, false, 0, err
		}
		return nil, true, 0, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, false, 0, nil
	}

	raw := readErrorBody(resp, o.timeout)
	if o.secret != "" {
		raw = redactSecret(raw, o.secret)
	}
	clipped := clipText(raw, 300)
	status := resp.StatusCode
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, false, 0, fmt.Errorf("%w (status %d): %s", ErrUnauthorized, status, clipped)
	case o.authBody != nil && o.authBody(status, raw):
		return nil, false, 0, fmt.Errorf("%w (status %d): %s", ErrUnauthorized, status, clipped)
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return nil, false, 0, &streamRejected{Status: status, Msg: clipped}
	}
	retryable := status == http.StatusTooManyRequests || status >= 500
	return nil, retryable, parseRetryAfter(resp.Header.Get("Retry-After")), fmt.Errorf("status %d: %s", status, clipped)
}

func readErrorBody(resp *http.Response, timeout time.Duration) string {
	t := time.AfterFunc(timeout, func() { _ = resp.Body.Close() })
	defer t.Stop()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorScrubBytes))
	_ = resp.Body.Close()
	return string(data)
}

// ---- generic stream driver -------------------------------------------------

// sseState is the provider-specific half of a stream.
type sseState interface {
	// event consumes one SSE event. done=true ends the stream at once and
	// closes the response body.
	event(data []byte) (done bool, err error)
	// finished reports that the provider's completion signal was seen.
	finished() bool
	// delivered reports that a visible text delta was handed to the caller.
	delivered() bool
	// result validates the accumulated reply and builds the final Response.
	result() (*Response, error)
}

type streamSpec struct {
	client       *http.Client
	endpoint     string
	wireLimit    int64
	body         []byte
	secret       string
	header       func(*http.Request)
	timeout      time.Duration
	total        time.Duration
	sleep        func(context.Context, time.Duration) error
	backoff      func(int) time.Duration
	authBody     func(status int, raw string) bool
	jsonFallback func(data []byte) (*Response, error) // nil: JSON replies are an error
}

func runStream(ctx context.Context, sp streamSpec, st sseState) (*Response, error) {
	sctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	w := newStreamWatch(cancel, sp.timeout, sp.total)
	defer w.stop()

	op := &streamOpener{
		client: sp.client, endpoint: sp.endpoint, body: sp.body, secret: sp.secret,
		header: sp.header, timeout: sp.timeout, sleep: sp.sleep, backoff: sp.backoff,
		authBody: sp.authBody,
	}
	resp, err := op.open(sctx)
	if err != nil {
		return nil, &StreamError{Err: streamCause(ctx, sctx, err)}
	}
	defer resp.Body.Close()

	w.arm()
	wireLimit := sp.wireLimit
	if wireLimit <= 0 || wireLimit > maxStreamWireBytes {
		wireLimit = maxStreamWireBytes
	}
	body := &touchReader{r: &wireLimitReader{r: resp.Body, limit: wireLimit}, w: w}

	switch mt := mediaType(resp.Header); mt {
	case "text/event-stream":
	case "application/json":
		if sp.jsonFallback == nil {
			return nil, &StreamError{Err: fmt.Errorf("%w: %s", ErrStreamContentType, mt)}
		}
		data, rerr := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
		if rerr != nil {
			return nil, &StreamError{Err: streamCause(ctx, sctx, fmt.Errorf("read response: %w", rerr))}
		}
		if len(data) > maxResponseBytes {
			return nil, &StreamError{Err: fmt.Errorf("response too large: exceeds %d bytes", maxResponseBytes)}
		}
		r, perr := sp.jsonFallback(data)
		if perr != nil {
			return nil, &StreamError{Err: perr}
		}
		return r, nil
	default:
		return nil, &StreamError{Err: fmt.Errorf("%w: %q", ErrStreamContentType, resp.Header.Get("Content-Type"))}
	}

	received, err := readEvents(body, w, st)
	if err != nil {
		err = streamCause(ctx, sctx, err)
		// A finish signal without an end marker gets one short fixed grace wait
		// for a late usage event. Keep-alive comments do not extend the wait;
		// running out of grace is success, not a stall. An end marker ends the
		// stream at once and closes the body.
		if errors.Is(err, ErrStreamIdle) && st.finished() {
			err = nil
		}
	}
	if err != nil {
		return nil, &StreamError{Err: err, Delivered: st.delivered(), Received: received}
	}
	r, err := st.result()
	if err != nil {
		return nil, &StreamError{Err: err, Delivered: st.delivered(), Received: received}
	}
	return r, nil
}

func readEvents(body io.Reader, w *streamWatch, st sseState) (received bool, err error) {
	sr := newSSEReader(body)
	graceSet := false
	for events := 0; ; {
		data, err := sr.next()
		if err == io.EOF {
			return received, nil
		}
		if err != nil {
			return received, err
		}
		received = true
		events++
		if events > maxStreamEvents {
			return received, ErrStreamTooManyEvents
		}
		done, err := st.event(data)
		if err != nil {
			return received, err
		}
		if done {
			// Stop at the end marker; the caller closes the response body,
			// so trailing bytes are never read and cannot stall completion.
			return received, nil
		}
		if !graceSet && st.finished() {
			graceSet = true
			w.freezeGrace(streamUsageGrace)
		}
	}
}

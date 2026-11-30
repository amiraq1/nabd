package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/amiraq1/nabd/internal/llm"
)

const (
	noStreamEnv  = "NABD_NO_STREAM"
	noStreamFlag = "--no-stream"

	// streamTextCap bounds the sanitized text kept for display and for the
	// "partial reply" notice. The full reply lives in the llm package (4 MiB cap).
	streamTextCap = 64 << 10
	// streamAltWindow and streamInlineWindow bound how much of the live text is
	// re-rendered on each tick, which keeps Arabic shaping cheap on phones.
	streamAltWindow    = 16 << 10
	streamInlineWindow = 4 << 10
	// maxEscCarry bounds the bytes held back for an unfinished escape sequence.
	maxEscCarry = 4 << 10
)

// streamTickInterval throttles UI refreshes while a reply streams in.
var streamTickInterval = 90 * time.Millisecond

// streamingEnabled decides whether replies stream. --no-stream wins over the
// environment, but an invalid NABD_NO_STREAM is always a configuration error so
// typos are never silently ignored.
func streamingEnabled(args []string, getenv func(string) string) (bool, error) {
	enabled := true
	if getenv != nil {
		switch v := strings.TrimSpace(getenv(noStreamEnv)); v {
		case "", "0":
		case "1":
			enabled = false
		default:
			return true, fmt.Errorf("invalid %s %q: must be 1, 0, or empty", noStreamEnv, v)
		}
	}
	for _, a := range args {
		if a == noStreamFlag {
			enabled = false
		}
	}
	return enabled, nil
}

// ---- streaming sanitizer ---------------------------------------------------

type escMode uint8

const (
	escNone escMode = iota
	escCSI
	escOSC
)

// streamSanitizer applies sanitizeForDisplay to text that arrives in pieces.
// sanitizeForDisplay is stateless, so a multi-byte rune or an escape sequence
// split between two chunks would be corrupted or half-leaked. The sanitizer
// holds back an incomplete tail (at most maxEscCarry bytes) and only passes
// complete units to the existing function, which stays the single source of
// truth for what is allowed. Feeding any split of a string and calling flush
// yields exactly sanitizeForDisplay(whole string).
type streamSanitizer struct {
	carry  []byte
	mode   escMode
	sawEsc bool
}

func (s *streamSanitizer) write(chunk string) string {
	in := chunk
	if s.mode != escNone {
		rest, done := s.skipSwallowed(chunk)
		if !done {
			return ""
		}
		in = rest
	}
	buf := make([]byte, 0, len(s.carry)+len(in))
	buf = append(buf, s.carry...)
	buf = append(buf, in...)
	cut := completePrefix(buf)
	out := sanitizeForDisplay(string(buf[:cut]))
	tail := buf[cut:]
	if len(tail) > maxEscCarry {
		// An escape sequence that never ends: stop buffering and drop bytes
		// until its terminator shows up.
		switch tail[1] {
		case '[':
			s.mode = escCSI
		case ']':
			s.mode = escOSC
			s.sawEsc = tail[len(tail)-1] == 0x1b
		}
		tail = nil
	}
	s.carry = append(s.carry[:0], tail...)
	return out
}

// flush emits whatever is held back, as sanitizeForDisplay would at end of text.
func (s *streamSanitizer) flush() string {
	out := ""
	if s.mode == escNone {
		out = sanitizeForDisplay(string(s.carry))
	}
	s.carry = s.carry[:0]
	s.mode = escNone
	s.sawEsc = false
	return out
}

func (s *streamSanitizer) skipSwallowed(chunk string) (string, bool) {
	for i := 0; i < len(chunk); i++ {
		c := chunk[i]
		switch s.mode {
		case escCSI:
			if c >= 0x40 && c <= 0x7e {
				s.mode = escNone
				return chunk[i+1:], true
			}
		case escOSC:
			if c == 0x07 || (s.sawEsc && c == '\\') {
				s.mode = escNone
				s.sawEsc = false
				return chunk[i+1:], true
			}
			s.sawEsc = c == 0x1b
		}
	}
	return "", false
}

// completePrefix returns the length of the longest prefix of b that ends on a
// complete rune and outside any unterminated escape sequence. The escape rules
// mirror skipEscape in approval.go.
func completePrefix(b []byte) int {
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == 0x1b:
			end, ok := escapeEnd(b, i)
			if !ok {
				return i
			}
			i = end
		case c >= utf8.RuneSelf:
			if !utf8.FullRune(b[i:]) {
				return i
			}
			_, size := utf8.DecodeRune(b[i:])
			i += size
		default:
			i++
		}
	}
	return len(b)
}

func escapeEnd(b []byte, i int) (int, bool) {
	if i+1 >= len(b) {
		return 0, false
	}
	switch b[i+1] {
	case '[':
		for j := i + 2; j < len(b); j++ {
			if b[j] >= 0x40 && b[j] <= 0x7e {
				return j + 1, true
			}
		}
		return 0, false
	case ']':
		for j := i + 2; j < len(b); j++ {
			if b[j] == 0x07 {
				return j + 1, true
			}
			if b[j] == 0x1b {
				if j+1 >= len(b) {
					return 0, false
				}
				if b[j+1] == '\\' {
					return j + 2, true
				}
			}
		}
		return 0, false
	default:
		if !utf8.FullRune(b[i+1:]) {
			return 0, false
		}
		_, size := utf8.DecodeRune(b[i+1:])
		return i + 1 + size, true
	}
}

// ---- mailbox ---------------------------------------------------------------

// streamMailbox hands a streaming reply from the producer goroutine to the UI.
// The producer never blocks: text is appended under a lock and the UI reads the
// latest snapshot on its own schedule, so a slow UI merges updates instead of
// stalling the network or dropping anything. The final result is stored state,
// not a queued event, so it cannot be lost.
type streamMailbox struct {
	mu      sync.Mutex
	san     streamSanitizer
	text    []byte
	clipped bool
	chars   int
	seq     uint64
	done    bool
	resp    *llm.Response
	err     error

	notify  chan struct{}
	doneCh  chan struct{}
	ctxDone <-chan struct{}
}

func newStreamMailbox(ctx context.Context) *streamMailbox {
	return &streamMailbox{
		notify:  make(chan struct{}, 1),
		doneCh:  make(chan struct{}),
		ctxDone: ctx.Done(),
	}
}

func (b *streamMailbox) signal() {
	select {
	case b.notify <- struct{}{}:
	default:
	}
}

func (b *streamMailbox) appendLocked(clean string) {
	if clean == "" {
		return
	}
	b.text = append(b.text, clean...)
	if len(b.text) > 2*streamTextCap {
		drop := len(b.text) - streamTextCap
		for drop < len(b.text) && !utf8.RuneStart(b.text[drop]) {
			drop++
		}
		b.text = append(b.text[:0], b.text[drop:]...)
		b.clipped = true
	}
}

func (b *streamMailbox) push(text string) {
	if text == "" {
		return
	}
	b.mu.Lock()
	b.appendLocked(b.san.write(text))
	b.chars += utf8.RuneCountInString(text)
	b.seq++
	b.mu.Unlock()
	b.signal()
}

func (b *streamMailbox) finish(resp *llm.Response, err error) {
	b.mu.Lock()
	if err != nil {
		b.appendLocked(b.san.flush())
	}
	b.done = true
	b.resp = resp
	b.err = err
	close(b.doneCh)
	b.mu.Unlock()
	b.signal()
}

type streamSnapshot struct {
	text    string
	clipped bool // text does not start at the beginning of the reply
	chars   int
	done    bool
	resp    *llm.Response
	err     error
}

// snapshot returns the last window bytes of sanitized text (window <= 0 means
// everything kept).
func (b *streamMailbox) snapshot(window int) streamSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := b.text
	clipped := b.clipped
	if window > 0 && len(text) > window {
		start := len(text) - window
		for start < len(text) && !utf8.RuneStart(text[start]) {
			start++
		}
		text = text[start:]
		clipped = true
	}
	return streamSnapshot{text: string(text), clipped: clipped, chars: b.chars, done: b.done, resp: b.resp, err: b.err}
}

// ---- tea plumbing ----------------------------------------------------------

type streamTickMsg struct {
	gen   uint64
	reqID uint64
}

// waitStreamCmd blocks until the mailbox has news, waits one throttle interval
// so bursts collapse into a single UI update, then reports either a tick or the
// final result as the same llmResponseMsg/errorMsg the non-streaming path uses.
func waitStreamCmd(box *streamMailbox, gen, reqID uint64) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-box.notify:
		case <-box.doneCh:
		case <-box.ctxDone:
		}
		select {
		case <-box.doneCh:
		default:
			t := time.NewTimer(streamTickInterval)
			select {
			case <-t.C:
			case <-box.doneCh:
				t.Stop()
			case <-box.ctxDone:
				t.Stop()
			}
		}
		select {
		case <-box.doneCh:
			return streamFinalMsg(box, gen, reqID)
		default:
		}
		select {
		case <-box.ctxDone:
			// Cancelled or shutting down; the owner has already moved on.
			return errorMsg{gen: gen, reqID: reqID, err: context.Canceled}
		default:
		}
		return streamTickMsg{gen: gen, reqID: reqID}
	}
}

func streamFinalMsg(box *streamMailbox, gen, reqID uint64) tea.Msg {
	snap := box.snapshot(0)
	if snap.err != nil {
		msg := errorMsg{gen: gen, reqID: reqID, err: snap.err}
		var se *llm.StreamError
		if errors.As(snap.err, &se) && se.Delivered && snap.text != "" {
			msg.partial = snap.text
			msg.partialClipped = snap.clipped
		}
		return msg
	}
	if snap.resp == nil {
		return errorMsg{gen: gen, reqID: reqID, err: errors.New("stream finished without a reply")}
	}
	m := snap.resp.Message
	if m.Role == "" {
		m.Role = "assistant"
	}
	return llmResponseMsg{gen: gen, reqID: reqID, assistantMsg: m, usage: snap.resp.Usage, downgraded: snap.resp.StreamDowngraded}
}

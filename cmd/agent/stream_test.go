package main

import (
	"context"
	"errors"
	"math/rand"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/amiraq1/nabd/internal/llm"
)

func TestStreamingEnabledFlagAndEnv(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == noStreamEnv {
				return v
			}
			return ""
		}
	}
	cases := []struct {
		name    string
		args    []string
		env     string
		want    bool
		wantErr bool
	}{
		{"default on", nil, "", true, false},
		{"env 0", nil, "0", true, false},
		{"env 1", nil, "1", false, false},
		{"env padded", nil, " 1 ", false, false},
		{"flag", []string{"--no-stream"}, "", false, false},
		{"flag beats env 0", []string{"--no-stream"}, "0", false, false},
		{"flag among others", []string{"--inline", "--lang", "ar", "--no-stream"}, "", false, false},
		{"unrelated flag", []string{"--stream"}, "", true, false},
		{"env true is invalid", nil, "true", true, true},
		{"env 2 is invalid", nil, "2", true, true},
		{"env yes is invalid", nil, "yes", true, true},
		{"invalid env is an error even with the flag", []string{"--no-stream"}, "maybe", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := streamingEnabled(tc.args, env(tc.env))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
			if err != nil && !strings.Contains(err.Error(), noStreamEnv) {
				t.Fatalf("error should name the variable: %v", err)
			}
		})
	}
	if got, err := streamingEnabled(nil, nil); err != nil || !got {
		t.Fatalf("nil getenv: %v %v", got, err)
	}
}

// feed pushes pieces through a fresh sanitizer and flushes.
func feed(pieces ...string) string {
	var s streamSanitizer
	var b strings.Builder
	for _, p := range pieces {
		b.WriteString(s.write(p))
	}
	b.WriteString(s.flush())
	return b.String()
}

var sanitizerCorpus = []string{
	"plain ascii",
	"مرحبا بالعالم - Hello 123",
	"emoji 👋🏽 and ZWJ 👨‍👩‍👧",
	"tashkeel مَرْحَبًا",
	"\x1b[31mred\x1b[0m done",
	"\x1b[2JApprove edit_file? [Y/N]",
	"\x1b]0;spoof title\x07after",
	"\x1b]52;c;ZXZpbA==\x1b\\after",
	"\x1b]8;;http://evil\x1b\\link\x1b]8;;\x1b\\",
	"x\x1bYy",
	"x\x1bمy",
	"a\x00b\x07c\x7fd",
	"a\u0085b\u009b31mc",
	"a\u200b\u200c\u200d\u2060\ufeffb",
	"bidi \u202e reversed \u2066 isolate \u202c",
	"tags \U000E0001\U000E0041\U000E007F end",
	"line1\nline2\ttab\r\nline3",
	"tail esc \x1b",
	"tail csi \x1b[12;3",
	"tail osc \x1b]0;never ends",
	"\x1b\x1b[31mnested",
	"\x1b[\x1b[31mm",
	"\x1b]0;a\x1b\x1b\\b",
}

func TestStreamSanitizerEqualsWholeStringEverywhere(t *testing.T) {
	for _, in := range sanitizerCorpus {
		want := sanitizeForDisplay(in)
		if got := feed(in); got != want {
			t.Fatalf("whole: %q -> %q want %q", in, got, want)
		}
		// Every two-way split, including inside multi-byte runes and escapes.
		for i := 0; i <= len(in); i++ {
			if got := feed(in[:i], in[i:]); got != want {
				t.Fatalf("split at %d of %q: got %q want %q", i, in, got, want)
			}
		}
		// Byte at a time.
		pieces := make([]string, len(in))
		for i := 0; i < len(in); i++ {
			pieces[i] = in[i : i+1]
		}
		if got := feed(pieces...); got != want {
			t.Fatalf("bytewise %q: got %q want %q", in, got, want)
		}
	}
}

func TestStreamSanitizerRandomSplits(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	joined := strings.Join(sanitizerCorpus, "|")
	want := sanitizeForDisplay(joined)
	for n := 0; n < 300; n++ {
		var pieces []string
		rest := joined
		for len(rest) > 0 {
			k := 1 + rng.Intn(9)
			if k > len(rest) {
				k = len(rest)
			}
			pieces = append(pieces, rest[:k])
			rest = rest[k:]
		}
		if got := feed(pieces...); got != want {
			t.Fatalf("random split %d differs:\n got %q\nwant %q", n, got, want)
		}
	}
}

func TestStreamSanitizerNeverEmitsRawControls(t *testing.T) {
	out := feed("ok ", "\x1b]0;ti", "tle\x07", " \x1b", "[2", "J text \x1b[", "31m")
	if strings.ContainsRune(out, 0x1b) || strings.Contains(out, "title") || strings.Contains(out, "2J") {
		t.Fatalf("leak: %q", out)
	}
	if out != "ok   text " {
		t.Fatalf("got %q", out)
	}
}

func TestStreamSanitizerDoesNotCorruptSplitRunes(t *testing.T) {
	out := feed("\xd9", "\x85", "\xf0\x9f", "\x91\x8b")
	if out != "م👋" || !utf8.ValidString(out) {
		t.Fatalf("got %q", out)
	}
}

func TestStreamSanitizerOverlongEscapeIsSwallowedWithoutBuffering(t *testing.T) {
	var s streamSanitizer
	var got strings.Builder
	got.WriteString(s.write("a\x1b]0;"))
	for i := 0; i < 20; i++ {
		got.WriteString(s.write(strings.Repeat("x", 1000)))
		if len(s.carry) > maxEscCarry {
			t.Fatalf("carry grew to %d", len(s.carry))
		}
	}
	got.WriteString(s.write("\x07tail"))
	got.WriteString(s.flush())
	if got.String() != "atail" {
		t.Fatalf("got %q", got.String())
	}

	// CSI variant, and an OSC ended by ESC \ split across writes.
	s = streamSanitizer{}
	got.Reset()
	got.WriteString(s.write("\x1b[" + strings.Repeat("1;", 3000)))
	got.WriteString(s.write("m ok"))
	got.WriteString(s.flush())
	if got.String() != " ok" {
		t.Fatalf("csi: %q", got.String())
	}
	s = streamSanitizer{}
	got.Reset()
	got.WriteString(s.write("\x1b]0;" + strings.Repeat("y", 5000) + "\x1b"))
	got.WriteString(s.write("\\done"))
	got.WriteString(s.flush())
	if got.String() != "done" {
		t.Fatalf("osc st: %q", got.String())
	}

	// An unterminated overlong escape never leaks at flush.
	s = streamSanitizer{}
	got.Reset()
	got.WriteString(s.write("x\x1b]0;" + strings.Repeat("z", 9000)))
	got.WriteString(s.flush())
	if got.String() != "x" {
		t.Fatalf("unterminated: %q", got.String())
	}
}

func TestMailboxMergesAndNeverBlocksOrLosesTheResult(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	box := newStreamMailbox(ctx)

	done := make(chan struct{})
	go func() {
		for i := 0; i < 20000; i++ {
			box.push("x")
		}
		box.finish(&llm.Response{Message: llm.Message{Role: "assistant", Content: "final"}}, nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("producer blocked on an idle consumer")
	}
	snap := box.snapshot(0)
	if !snap.done || snap.resp == nil || snap.resp.Message.Content != "final" || snap.chars != 20000 || len(snap.text) != 20000 {
		t.Fatalf("snapshot: done=%v chars=%d len=%d", snap.done, snap.chars, len(snap.text))
	}
}

func TestMailboxCapsTextAndWindows(t *testing.T) {
	box := newStreamMailbox(context.Background())
	chunk := strings.Repeat("م", 1000) // 2 bytes each
	for i := 0; i < 200; i++ {
		box.push(chunk)
	}
	snap := box.snapshot(0)
	if len(snap.text) > 2*streamTextCap+16 || !snap.clipped || !utf8.ValidString(snap.text) {
		t.Fatalf("len=%d clipped=%v valid=%v", len(snap.text), snap.clipped, utf8.ValidString(snap.text))
	}
	win := box.snapshot(1001) // odd size must still start on a rune boundary
	if len(win.text) > 1001 || !utf8.ValidString(win.text) || !win.clipped {
		t.Fatalf("window len=%d valid=%v", len(win.text), utf8.ValidString(win.text))
	}
	if snap.chars != 200*1000 {
		t.Fatalf("chars=%d", snap.chars)
	}
}

func TestMailboxFinishFlushesIncompleteTailOnError(t *testing.T) {
	box := newStreamMailbox(context.Background())
	box.push("hello \x1b[3")
	box.finish(nil, errors.New("boom"))
	snap := box.snapshot(0)
	if snap.text != "hello " || snap.err == nil {
		t.Fatalf("%q %v", snap.text, snap.err)
	}
}

func TestWaitStreamCmdCoalescesAndDeliversFinal(t *testing.T) {
	old := streamTickInterval
	streamTickInterval = 5 * time.Millisecond
	defer func() { streamTickInterval = old }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	box := newStreamMailbox(ctx)
	box.push("a")
	box.push("b")
	if msg := waitStreamCmd(box, 3, 9)(); msg != (streamTickMsg{gen: 3, reqID: 9}) {
		t.Fatalf("want a tick, got %#v", msg)
	}
	box.finish(&llm.Response{Message: llm.Message{Content: "ab"}}, nil)
	msg := waitStreamCmd(box, 3, 9)()
	resp, ok := msg.(llmResponseMsg)
	if !ok || resp.gen != 3 || resp.reqID != 9 || resp.assistantMsg.Role != "assistant" || resp.assistantMsg.Content != "ab" {
		t.Fatalf("final: %#v", msg)
	}
}

func TestWaitStreamCmdReturnsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	box := newStreamMailbox(ctx)
	got := make(chan any, 1)
	go func() { got <- waitStreamCmd(box, 1, 1)() }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case msg := <-got:
		if em, ok := msg.(errorMsg); !ok || !errors.Is(em.err, context.Canceled) {
			t.Fatalf("got %#v", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waitStreamCmd ignored cancellation")
	}
}

func TestStreamFinalMsgCarriesPartialOnlyWhenDelivered(t *testing.T) {
	box := newStreamMailbox(context.Background())
	box.push("seen text")
	box.finish(nil, &llm.StreamError{Err: errors.New("cut"), Delivered: true})
	em := streamFinalMsg(box, 1, 2).(errorMsg)
	if em.partial != "seen text" || em.reqID != 2 {
		t.Fatalf("%#v", em)
	}

	box = newStreamMailbox(context.Background())
	box.finish(nil, &llm.StreamError{Err: errors.New("cut")})
	if em := streamFinalMsg(box, 1, 2).(errorMsg); em.partial != "" {
		t.Fatalf("no partial expected: %#v", em)
	}

	box = newStreamMailbox(context.Background())
	box.push("x")
	box.finish(nil, errors.New("plain error"))
	if em := streamFinalMsg(box, 1, 2).(errorMsg); em.partial != "" {
		t.Fatal("non-stream errors carry no partial")
	}
}

func TestLifecycleStartTracksAndRefusesAfterStop(t *testing.T) {
	l := newLifecycle()
	started := make(chan struct{})
	release := make(chan struct{})
	if !l.start(func() { close(started); <-release }) {
		t.Fatal("start refused")
	}
	<-started
	if l.wait(30 * time.Millisecond) {
		t.Fatal("wait must block while the goroutine runs")
	}
	close(release)
	if !l.wait(2 * time.Second) {
		t.Fatal("wait did not finish")
	}
	l.stop()
	ran := false
	if l.start(func() { ran = true }) || ran {
		t.Fatal("start must refuse after stop")
	}
}

func TestMailboxConcurrentPushSnapshot(t *testing.T) {
	box := newStreamMailbox(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 5000; i++ {
			box.push("مرحبا ")
		}
		box.finish(nil, errors.New("end"))
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			s := box.snapshot(512)
			if !utf8.ValidString(s.text) {
				t.Error("invalid UTF-8 in a concurrent snapshot")
				return
			}
			runtime.Gosched()
		}
	}()
	wg.Wait()
}

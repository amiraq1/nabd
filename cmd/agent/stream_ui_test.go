package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/amiraq1/nabd/internal/llm"
	"github.com/amiraq1/nabd/internal/tools"
)

// scriptedStream is a StreamClient whose deltas are released by the test.
type scriptedStream struct {
	mu          sync.Mutex
	chatCalls   int
	streamCalls int
	gate        chan string // each value is emitted as a delta; close to finish
	final       *llm.Response
	finalErr    error
	chatResp    *llm.Response
	lastCtx     context.Context
	exited      chan struct{}
}

func newScripted(final *llm.Response) *scriptedStream {
	return &scriptedStream{gate: make(chan string), final: final, exited: make(chan struct{}, 8)}
}

func (s *scriptedStream) Chat(ctx context.Context, req llm.Request) (*llm.Response, error) {
	s.mu.Lock()
	s.chatCalls++
	resp := s.chatResp
	s.mu.Unlock()
	if resp == nil {
		return nil, errors.New("unexpected Chat call")
	}
	cp := *resp
	return &cp, nil
}

func (s *scriptedStream) ChatStream(ctx context.Context, req llm.Request, onDelta func(llm.Delta)) (*llm.Response, error) {
	s.mu.Lock()
	s.streamCalls++
	s.lastCtx = ctx
	final, ferr := s.final, s.finalErr
	s.mu.Unlock()
	defer func() { s.exited <- struct{}{} }()
	for {
		select {
		case text, ok := <-s.gate:
			if !ok {
				if ferr != nil {
					return nil, ferr
				}
				cp := *final
				return &cp, nil
			}
			onDelta(llm.Delta{Text: text})
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *scriptedStream) calls() (chat, stream int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatCalls, s.streamCalls
}

func fastTicks(t *testing.T) {
	t.Helper()
	old := streamTickInterval
	streamTickInterval = time.Millisecond
	t.Cleanup(func() { streamTickInterval = old })
}

// leaves runs cmd and flattens batches/sequences into leaf messages.
func leaves(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("command did not return")
	}
	v := reflect.ValueOf(msg)
	if msg != nil && v.Kind() == reflect.Slice && v.Type().Elem() == reflect.TypeOf((tea.Cmd)(nil)) {
		var out []tea.Msg
		for i := 0; i < v.Len(); i++ {
			c, _ := v.Index(i).Interface().(tea.Cmd)
			out = append(out, leaves(t, c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

type uiDriver struct {
	t       *testing.T
	m       uiModel
	pending []tea.Cmd
}

func (d *uiDriver) send(msg tea.Msg) {
	d.t.Helper()
	next, cmd := d.m.Update(msg)
	d.m = next.(uiModel)
	if cmd != nil {
		d.pending = append(d.pending, cmd)
	}
}

func (d *uiDriver) submit(input string) {
	d.t.Helper()
	next, cmd := d.m.executeLocalCommand(input)
	d.m = next.(uiModel)
	if cmd != nil {
		d.pending = append(d.pending, cmd)
	}
}

// pump runs pending commands and feeds the interesting messages to Update until
// stop() reports true. It returns the messages it fed.
func (d *uiDriver) pump(stop func() bool) []tea.Msg {
	d.t.Helper()
	var fed []tea.Msg
	for i := 0; i < 500 && len(d.pending) > 0 && !stop(); i++ {
		cmd := d.pending[0]
		d.pending = d.pending[1:]
		for _, msg := range leaves(d.t, cmd) {
			switch msg.(type) {
			case streamTickMsg, llmResponseMsg, errorMsg, toolExecutedMsg:
				fed = append(fed, msg)
				d.send(msg)
			}
		}
	}
	return fed
}

func newStreamDriver(t *testing.T, client llm.Client, inline bool) *uiDriver {
	t.Helper()
	fastTicks(t)
	setUnicodeDisplayEnv(t)
	dir := t.TempDir()
	reg, err := tools.NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	m := initialModel(reg, client)
	if inline {
		m.setInlineMode(true)
	}
	d := &uiDriver{t: t, m: m}
	d.send(tea.WindowSizeMsg{Width: 80, Height: 30})
	d.pending = nil
	t.Cleanup(func() { d.m.lifecycle.stop(); d.m.lifecycle.wait(3 * time.Second) })
	return d
}

func countRole(m uiModel, role string) int {
	n := 0
	for _, msg := range m.messages {
		if msg.Role == role {
			n++
		}
	}
	return n
}

func lastOfRole(m uiModel, role string) (Message, bool) {
	for i := len(m.messages) - 1; i >= 0; i-- {
		if m.messages[i].Role == role {
			return m.messages[i], true
		}
	}
	return Message{}, false
}

func assistantReply(text string) *llm.Response {
	return &llm.Response{Message: llm.Message{Role: "assistant", Content: text}}
}

func TestStreamTurnPreviewThenSingleCommit(t *testing.T) {
	client := newScripted(assistantReply("Hello world"))
	d := newStreamDriver(t, client, false)
	d.submit("hi")
	client.gate <- "Hello "
	d.pump(func() bool { return d.m.streamText != "" })
	if d.m.streamText != "Hello " || d.m.streamBox == nil || !d.m.busy {
		t.Fatalf("preview state: text=%q box=%v busy=%v", d.m.streamText, d.m.streamBox != nil, d.m.busy)
	}
	if countRole(d.m, "assistant") != 0 {
		t.Fatal("partial text entered the history")
	}
	if !strings.Contains(stripTestANSI(d.m.viewport.View()), "Hello") {
		t.Fatalf("alt-screen viewport lacks the live text:\n%s", d.m.viewport.View())
	}
	if !strings.Contains(d.m.status, "6") {
		t.Fatalf("status should show the char count: %q", d.m.status)
	}

	client.gate <- "world"
	close(client.gate)
	d.pump(func() bool { return !d.m.busy })
	if d.m.busy || d.m.streamBox != nil || d.m.streamText != "" {
		t.Fatalf("stream state not cleared: busy=%v", d.m.busy)
	}
	if countRole(d.m, "assistant") != 1 {
		t.Fatalf("want exactly one assistant message, got %d", countRole(d.m, "assistant"))
	}
	if a, _ := lastOfRole(d.m, "assistant"); a.Content != "Hello world" {
		t.Fatalf("committed %q", a.Content)
	}
	if strings.Contains(stripTestANSI(d.m.viewport.View()), "…") {
		t.Fatal("live block left in the viewport")
	}
}

func TestStreamToolCallsRunOnlyAfterCompleteReply(t *testing.T) {
	tc := testToolCall("create_file", `{"path":"a.txt","content":"x"}`)
	client := newScripted(&llm.Response{Message: llm.Message{Role: "assistant", Content: "creating", ToolCalls: []ToolCall{tc}}})
	d := newStreamDriver(t, client, false)
	d.submit("make a file")
	client.gate <- "creating"
	d.pump(func() bool { return d.m.streamText != "" })
	if d.m.awaitingApproval || len(d.m.pendingTools) != 0 || countRole(d.m, "tool") != 0 {
		t.Fatal("tool machinery started before the reply completed")
	}
	close(client.gate)
	d.pump(func() bool { return d.m.awaitingApproval })
	if !d.m.awaitingApproval || len(d.m.pendingTools) != 1 || d.m.streamBox != nil || d.m.streamText != "" {
		t.Fatalf("approval flow: awaiting=%v pending=%d box=%v", d.m.awaitingApproval, len(d.m.pendingTools), d.m.streamBox != nil)
	}
	// The approval prompt, not a live block, owns the screen.
	if !strings.Contains(stripTestANSI(d.m.View()), "create_file") {
		t.Fatalf("approval prompt missing:\n%s", d.m.View())
	}
}

func TestStreamEscCancelsAndLateMessagesAreDropped(t *testing.T) {
	client := newScripted(assistantReply("never"))
	d := newStreamDriver(t, client, false)
	d.submit("hi")
	client.gate <- "partial"
	d.pump(func() bool { return d.m.streamText != "" })
	if len(d.pending) != 1 {
		t.Fatalf("expected the next wait command to be pending, have %d", len(d.pending))
	}
	waiting := d.pending[0]
	d.pending = nil

	d.send(tea.KeyMsg{Type: tea.KeyEsc})
	if d.m.busy || d.m.streamBox != nil || d.m.streamText != "" {
		t.Fatalf("Esc did not clear the stream: busy=%v", d.m.busy)
	}
	select {
	case <-client.exited:
	case <-time.After(3 * time.Second):
		t.Fatal("producer goroutine still running after Esc")
	}
	before := len(d.m.messages)
	for _, msg := range leaves(t, waiting) {
		d.send(msg)
	}
	if len(d.m.messages) != before || d.m.busy || countRole(d.m, "assistant") != 0 || countRole(d.m, "error") != 0 {
		t.Fatalf("late message changed state: %d -> %d messages", before, len(d.m.messages))
	}
}

func TestStreamClearCancelsAndNewTurnIsNotPolluted(t *testing.T) {
	client := newScripted(assistantReply("second"))
	d := newStreamDriver(t, client, false)
	d.submit("one")
	client.gate <- "stale text"
	d.pump(func() bool { return d.m.streamText != "" })
	stale := d.pending
	d.pending = nil

	d.submit("/clear")
	if d.m.busy || d.m.streamBox != nil || d.m.streamText != "" {
		t.Fatal("/clear left stream state behind")
	}
	<-client.exited
	for _, c := range stale {
		for _, msg := range leaves(t, c) {
			d.send(msg)
		}
	}
	if countRole(d.m, "assistant")+countRole(d.m, "error") != 0 {
		t.Fatal("late result of a cleared turn leaked in")
	}

	// A fresh turn works and shows only its own text.
	client2 := newScripted(assistantReply("second"))
	d.m.client = client2
	d.submit("two")
	client2.gate <- "second"
	close(client2.gate)
	d.pump(func() bool { return !d.m.busy })
	if a, ok := lastOfRole(d.m, "assistant"); !ok || a.Content != "second" || strings.Contains(a.Content, "stale") {
		t.Fatalf("new turn polluted: %+v", a)
	}
}

func TestStreamStaleRequestIDIsIgnored(t *testing.T) {
	client := newScripted(assistantReply("ok"))
	d := newStreamDriver(t, client, false)
	d.submit("hi")
	client.gate <- "live"
	d.pump(func() bool { return d.m.streamText != "" })
	gen, req := d.m.taskGen, d.m.streamReqID

	// New text sits in the mailbox; only a tick for this request may show it.
	d.m.streamBox.push(" extra")
	d.send(streamTickMsg{gen: gen, reqID: req + 7})
	if strings.Contains(d.m.streamText, "extra") {
		t.Fatal("tick with a foreign request id was applied")
	}
	d.send(streamTickMsg{gen: gen + 1, reqID: req})
	if strings.Contains(d.m.streamText, "extra") {
		t.Fatal("tick from an old generation was applied")
	}
	d.send(streamTickMsg{gen: gen, reqID: req})
	if !strings.Contains(d.m.streamText, "extra") {
		t.Fatal("a matching tick must be applied")
	}
	n := len(d.m.messages)
	d.send(llmResponseMsg{gen: gen, reqID: req + 7, assistantMsg: Message{Role: "assistant", Content: "impostor"}})
	d.send(errorMsg{gen: gen, reqID: req + 7, err: errors.New("impostor")})
	if len(d.m.messages) != n || !d.m.busy || d.m.streamBox == nil {
		t.Fatal("foreign final messages changed state")
	}
	close(client.gate)
	d.pump(func() bool { return !d.m.busy })
	if a, _ := lastOfRole(d.m, "assistant"); a.Content != "ok" {
		t.Fatalf("got %q", a.Content)
	}
}

func TestStreamInterruptionKeepsSanitizedPartialAsLocalOnly(t *testing.T) {
	for _, lang := range []uiLang{langEN, langAR} {
		t.Run(string(lang), func(t *testing.T) {
			client := newScripted(nil)
			client.finalErr = &llm.StreamError{Err: errors.New("connection reset"), Delivered: true, Received: true}
			d := newStreamDriver(t, client, false)
			d.m.lang = lang
			d.submit("hi")
			client.gate <- "half an answ\x1b[31mer"
			d.pump(func() bool { return d.m.streamText != "" })
			close(client.gate)
			d.pump(func() bool { return !d.m.busy })

			if countRole(d.m, "assistant") != 0 {
				t.Fatal("partial text became an assistant message")
			}
			local, ok := lastOfRole(d.m, "local")
			if !ok || !strings.Contains(local.Content, "half an answer") || strings.Contains(local.Content, "\x1b") {
				t.Fatalf("partial notice: %+v", local)
			}
			wantNotice := strings.SplitN(tr(lang, msgStreamPartial), "\n", 2)[0]
			if !strings.HasPrefix(local.Content, wantNotice) {
				t.Fatalf("notice not localised for %s: %q", lang, local.Content)
			}
			errMsg, ok := lastOfRole(d.m, "error")
			if !ok || !strings.Contains(errMsg.Content, "connection reset") {
				t.Fatalf("error message missing: %+v", errMsg)
			}
			// Neither the partial notice nor the error is ever sent to the model.
			for _, msg := range historyForLLM(d.m.messages, 0) {
				if strings.Contains(msg.Content, "half an answer") {
					t.Fatal("partial text reached the model context")
				}
			}
			if d.m.busy || d.m.streamBox != nil {
				t.Fatal("stream state not cleared after the error")
			}
		})
	}
}

func TestStreamErrorBeforeAnyTextHasNoPartialNotice(t *testing.T) {
	client := newScripted(nil)
	client.finalErr = &llm.StreamError{Err: errors.New("status 503")}
	d := newStreamDriver(t, client, false)
	d.submit("hi")
	close(client.gate)
	d.pump(func() bool { return !d.m.busy })
	if countRole(d.m, "local") != 0 && func() bool { l, _ := lastOfRole(d.m, "local"); return strings.Contains(l.Content, "Partial") }() {
		t.Fatal("unexpected partial notice")
	}
	if e, ok := lastOfRole(d.m, "error"); !ok || !strings.Contains(e.Content, "503") {
		t.Fatalf("error: %+v", e)
	}
}

func TestStreamDowngradeNoticeAndSessionFallback(t *testing.T) {
	for _, lang := range []uiLang{langEN, langAR} {
		t.Run(string(lang), func(t *testing.T) {
			client := newScripted(&llm.Response{Message: llm.Message{Role: "assistant", Content: "plain reply"}, StreamDowngraded: true})
			client.chatResp = assistantReply("second via chat")
			d := newStreamDriver(t, client, false)
			d.m.lang = lang
			d.submit("hi")
			close(client.gate)
			d.pump(func() bool { return !d.m.busy })

			if d.m.streamEnabled {
				t.Fatal("streaming must be off after a downgrade")
			}
			var notice, reply = -1, -1
			for i, msg := range d.m.messages {
				if msg.Role == "local" && msg.Content == tr(lang, msgStreamFallbackNotice) {
					notice = i
				}
				if msg.Role == "assistant" {
					reply = i
				}
			}
			if notice < 0 || reply < 0 || notice > reply {
				t.Fatalf("notice=%d reply=%d", notice, reply)
			}
			d.submit("again")
			d.pump(func() bool { return !d.m.busy })
			chat, stream := client.calls()
			if chat != 1 || stream != 1 {
				t.Fatalf("after a downgrade the next turn must use Chat: chat=%d stream=%d", chat, stream)
			}
		})
	}
}

func TestStreamDisabledAndNonStreamClientsUseChat(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		client := newScripted(nil)
		client.chatResp = assistantReply("via chat")
		d := newStreamDriver(t, client, false)
		d.m.streamEnabled = false
		d.submit("hi")
		d.pump(func() bool { return !d.m.busy })
		chat, stream := client.calls()
		if chat != 1 || stream != 0 || d.m.streamBox != nil {
			t.Fatalf("chat=%d stream=%d", chat, stream)
		}
		if a, _ := lastOfRole(d.m, "assistant"); a.Content != "via chat" {
			t.Fatalf("got %q", a.Content)
		}
	})
	t.Run("client without ChatStream", func(t *testing.T) {
		mc := &mockClient{responses: []llm.Response{*assistantReply("mock reply")}}
		d := newStreamDriver(t, mc, false)
		d.submit("hi")
		d.pump(func() bool { return !d.m.busy })
		if a, _ := lastOfRole(d.m, "assistant"); a.Content != "mock reply" || d.m.streamBox != nil {
			t.Fatalf("got %+v", a)
		}
	})
}

func TestStreamLiveTextIsSanitizedAcrossChunks(t *testing.T) {
	client := newScripted(assistantReply("ok"))
	d := newStreamDriver(t, client, false)
	d.submit("hi")
	for _, piece := range []string{"ok \x1b]0;ev", "il\x07 more \x1b", "[2", "J end"} {
		client.gate <- piece
		d.pump(func() bool { return strings.Contains(d.m.streamText, "ok") })
		// Let the mailbox catch up before reading.
		time.Sleep(5 * time.Millisecond)
		d.m.streamBox.mu.Lock()
		raw := string(d.m.streamBox.text)
		d.m.streamBox.mu.Unlock()
		if strings.ContainsRune(raw, 0x1b) || strings.Contains(raw, "evil") {
			t.Fatalf("raw control data in the live text: %q", raw)
		}
	}
	d.m.streamBox.mu.Lock()
	got := string(d.m.streamBox.text)
	d.m.streamBox.mu.Unlock()
	if got != "ok  more  end" {
		t.Fatalf("live text %q", got)
	}
	close(client.gate)
	d.pump(func() bool { return !d.m.busy })
}

func TestStreamAltScreenKeepsUserScrollPosition(t *testing.T) {
	client := newScripted(assistantReply("done"))
	d := newStreamDriver(t, client, false)
	for i := 0; i < 80; i++ {
		d.m.messages = append(d.m.messages, Message{Role: "local", Content: fmt.Sprintf("history line %d", i)})
	}
	d.m.refresh()
	d.submit("hi")
	client.gate <- "first"
	d.pump(func() bool { return d.m.streamText != "" })
	if !d.m.viewport.AtBottom() {
		t.Fatal("a viewport at the bottom must keep following the stream")
	}

	d.m.viewport.SetYOffset(3)
	offset := d.m.viewport.YOffset
	client.gate <- " second"
	d.pump(func() bool { return strings.Contains(d.m.streamText, "second") })
	if d.m.viewport.YOffset != offset || d.m.viewport.AtBottom() {
		t.Fatalf("user scroll position lost: %d -> %d", offset, d.m.viewport.YOffset)
	}
	close(client.gate)
	d.pump(func() bool { return !d.m.busy })
}

func TestStreamTickNeverPaintsOverPrompts(t *testing.T) {
	client := newScripted(assistantReply("ok"))
	d := newStreamDriver(t, client, false)
	d.submit("hi")
	client.gate <- "text"
	d.pump(func() bool { return d.m.streamText != "" })
	d.m.pendingDisclosure = &Message{Role: "tool", Content: "secret-output"}
	d.m.status = "disclosure review"
	content := d.m.viewport.View()
	d.send(streamTickMsg{gen: d.m.taskGen, reqID: d.m.streamReqID})
	if d.m.status != "disclosure review" || d.m.viewport.View() != content {
		t.Fatal("a tick repainted over a pending disclosure prompt")
	}
	d.m.pendingDisclosure = nil
	d.m.cancelActiveTask()
	close(client.gate)
}

func TestStreamArabicLivePreviewMatchesFinalRendering(t *testing.T) {
	text := "مرحباً بالعالم، هذا اختبار للبث الحي مع English words و 123"
	client := newScripted(assistantReply(text))
	d := newStreamDriver(t, client, false)
	d.submit("hi")
	for _, r := range []string{"مرحباً بال", "عالم، هذا اختبار ", "للبث الحي مع English words و 123"} {
		client.gate <- r
	}
	d.pump(func() bool { return strings.Contains(d.m.streamText, "123") })
	live := stripTestANSI(d.m.altStreamBlock())
	want := stripTestANSI(renderAssistantMessage(Message{Role: "assistant", Content: text}, nil, d.m.renderWidth()))
	if live != want {
		t.Fatalf("live render differs from the final render:\n%q\n%q", live, want)
	}
	close(client.gate)
	d.pump(func() bool { return !d.m.busy })
	if a, _ := lastOfRole(d.m, "assistant"); a.Content != text {
		t.Fatalf("committed text altered: %q", a.Content)
	}
}

func TestStreamShutdownStopsProducer(t *testing.T) {
	before := runtime.NumGoroutine()
	client := newScripted(assistantReply("x"))
	d := newStreamDriver(t, client, false)
	d.submit("hi")
	client.gate <- "text"
	d.pump(func() bool { return d.m.streamText != "" })
	d.m.lifecycle.stop()
	select {
	case <-client.exited:
	case <-time.After(3 * time.Second):
		t.Fatal("producer survived lifecycle.stop")
	}
	if !d.m.lifecycle.wait(3 * time.Second) {
		t.Fatal("lifecycle.wait timed out")
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before+3 {
		t.Fatalf("goroutines: before=%d after=%d", before, n)
	}
}

// ---- Inline ----------------------------------------------------------------

func TestStreamInlinePreviewFixedHeightAndPrintsOnce(t *testing.T) {
	client := newScripted(assistantReply("line one\nline two\nline three\nline four\nline five\nline six\nline seven\nline eight\nline nine"))
	d := newStreamDriver(t, client, true)
	d.send(tea.WindowSizeMsg{Width: 80, Height: 30})
	d.pending = nil
	d.submit("hi")
	// Flush the user message print the way a real run would.
	printed := d.m.printedMsgCount
	rows := d.m.inlinePreviewRows()
	if rows != 6 {
		t.Fatalf("rows=%d want 6 for a 30-line terminal", rows)
	}

	idle := strings.Count(d.m.View(), "\n")
	var heights []int
	lines := []string{"line one\n", "line two\n", "line three\n", "line four\n", "line five\n", "line six\n", "line seven\n", "line eight\n"}
	for i, ln := range lines {
		client.gate <- ln
		want := strings.TrimSuffix(ln, "\n")
		d.pump(func() bool { return strings.Contains(d.m.streamText, want) })
		view := stripTestANSI(d.m.View())
		if !strings.Contains(view, want) {
			t.Fatalf("tick %d: live text %q missing from the view:\n%s", i, want, view)
		}
		heights = append(heights, strings.Count(view, "\n"))
		if len(d.m.pendingInlinePrints) != 0 || d.m.printedMsgCount != len(d.m.messages) {
			t.Fatalf("tick %d: streaming text was queued for scrollback", i)
		}
	}
	for _, h := range heights[1:] {
		if h != heights[0] {
			t.Fatalf("view height changed while streaming: %v", heights)
		}
	}
	if heights[0] != idle+rows {
		t.Fatalf("live block should add exactly %d rows: idle=%d live=%d", rows, idle, heights[0])
	}
	if strings.Contains(stripTestANSI(d.m.View()), "line one") {
		t.Fatal("preview must show only the tail of the reply")
	}
	if d.m.printedMsgCount != printed {
		t.Fatal("print counter moved during streaming")
	}

	client.gate <- "line nine"
	close(client.gate)
	d.pump(func() bool { return !d.m.busy })
	if countRole(d.m, "assistant") != 1 || d.m.printedMsgCount != len(d.m.messages) || len(d.m.pendingInlinePrints) != 0 {
		t.Fatalf("final reply not committed and printed exactly once: assistants=%d printed=%d total=%d",
			countRole(d.m, "assistant"), d.m.printedMsgCount, len(d.m.messages))
	}
	if after := strings.Count(d.m.View(), "\n"); after != idle {
		t.Fatalf("live block not removed after the reply: %d vs %d", after, idle)
	}
}

func TestStreamInlineFinalReplyIsPrintedByTeaPrintlnOnce(t *testing.T) {
	client := newScripted(assistantReply("answer-body"))
	d := newStreamDriver(t, client, true)
	d.submit("hi")
	client.gate <- "answer-body"
	d.pump(func() bool { return d.m.streamText != "" })
	close(client.gate)

	// Drive the final message by hand to inspect the returned print command.
	var final tea.Msg
	for _, c := range d.pending {
		for _, msg := range leaves(t, c) {
			if _, ok := msg.(llmResponseMsg); ok {
				final = msg
			}
		}
	}
	if final == nil {
		t.Fatal("no final message")
	}
	next, cmd := d.m.Update(final)
	d.m = next.(uiModel)
	if cmd == nil {
		t.Fatal("expected a print command for the final reply")
	}
	if d.m.printedMsgCount != len(d.m.messages) {
		t.Fatal("reply was not marked as printed")
	}
	// A further update must not print it again.
	next, cmd = d.m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	d.m = next.(uiModel)
	if cmd != nil && len(leaves(t, cmd)) > 0 {
		for _, msg := range leaves(t, cmd) {
			if fmt.Sprintf("%T", msg) == "tea.printLineMessage" {
				t.Fatal("reply printed twice")
			}
		}
	}
}

func TestStreamInlineSmallTerminalShowsStatusOnly(t *testing.T) {
	client := newScripted(assistantReply("done"))
	d := newStreamDriver(t, client, true)
	d.send(tea.WindowSizeMsg{Width: 80, Height: 12})
	d.pending = nil
	if d.m.inlinePreviewRows() != 0 {
		t.Fatal("small terminals must not get a live block")
	}
	d.submit("hi")
	client.gate <- "secret preview text"
	d.pump(func() bool { return d.m.streamText != "" })
	view := stripTestANSI(d.m.View())
	if strings.Contains(view, "secret preview text") {
		t.Fatalf("live text shown on a small terminal:\n%s", view)
	}
	if !strings.Contains(view, "19") {
		t.Fatalf("status line should report progress:\n%s", view)
	}
	close(client.gate)
	d.pump(func() bool { return !d.m.busy })
}

func TestStreamInlineApprovalOwnsTheScreen(t *testing.T) {
	tc := testToolCall("create_file", `{"path":"a.txt","content":"x"}`)
	client := newScripted(&llm.Response{Message: llm.Message{Role: "assistant", Content: "creating", ToolCalls: []ToolCall{tc}}})
	d := newStreamDriver(t, client, true)
	d.submit("hi")
	client.gate <- "creating"
	d.pump(func() bool { return d.m.streamText != "" })
	close(client.gate)
	d.pump(func() bool { return d.m.awaitingApproval })
	view := stripTestANSI(d.m.View())
	if !d.m.awaitingApproval || !strings.Contains(view, "create_file") || strings.Contains(view, "Receiving") {
		t.Fatalf("approval must replace the live block:\n%s", view)
	}
}

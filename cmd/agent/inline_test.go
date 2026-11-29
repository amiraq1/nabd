package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amiraq1/nabd/internal/llm"
	"github.com/amiraq1/nabd/internal/tools"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type syncBytesBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBytesBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBytesBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// inlineAwaitTimeout bounds how long an end-to-end inline test waits for the
// print it is about to assert. The conditions below are event based; the
// deadline only decides when a stalled program counts as a failure. Three
// seconds was tight enough that a loaded 2-vCPU CI runner missed it while no
// assertion changed, so the budget is generous and still bounded.
const inlineAwaitTimeout = 20 * time.Second

func waitUntil(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

func TestInlineModeActivationAndProgramOptions(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		env        map[string]string
		wantInline bool
	}{
		{
			name:       "desktop_default_uses_alt_screen",
			args:       nil,
			env:        map[string]string{},
			wantInline: false,
		},
		{
			name:       "termux_version_auto_enables_inline",
			args:       nil,
			env:        map[string]string{"TERMUX_VERSION": "0.118.0"},
			wantInline: true,
		},
		{
			name:       "termux_prefix_auto_enables_inline",
			args:       nil,
			env:        map[string]string{"PREFIX": "/data/data/com.termux/files/usr"},
			wantInline: true,
		},
		{
			name:       "termux_opt_out_env_zero_uses_alt_screen",
			args:       nil,
			env:        map[string]string{"TERMUX_VERSION": "0.118.0", "NABD_INLINE": "0"},
			wantInline: false,
		},
		{
			name:       "termux_opt_out_alt_screen_flag",
			args:       []string{"--alt-screen"},
			env:        map[string]string{"TERMUX_VERSION": "0.118.0"},
			wantInline: false,
		},
		{
			name:       "termux_opt_out_no_inline_flag",
			args:       []string{"--no-inline"},
			env:        map[string]string{"PREFIX": "/data/data/com.termux/files/usr"},
			wantInline: false,
		},
		{
			name:       "desktop_flag_inline_overrides_env_zero",
			args:       []string{"--inline"},
			env:        map[string]string{"NABD_INLINE": "0"},
			wantInline: true,
		},
		{
			name:       "desktop_env_inline_one_enables_inline",
			args:       nil,
			env:        map[string]string{"NABD_INLINE": "1"},
			wantInline: true,
		},
		{
			name:       "flag_alt_screen_overrides_env_inline_one",
			args:       []string{"--alt-screen"},
			env:        map[string]string{"NABD_INLINE": "1"},
			wantInline: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			if got := inlineModeEnabled(tc.args, getenv); got != tc.wantInline {
				t.Fatalf("inlineModeEnabled(%v, %v) = %v, want %v", tc.args, tc.env, got, tc.wantInline)
			}

			opts := programOptionsWithArgs(tc.args, io.Discard, getenv)
			stdinOpts := programInputOptionsWithArgs(tc.args, os.Stdin, io.Discard, getenv)
			customInOpts := programInputOptionsWithArgs(tc.args, strings.NewReader("hi"), io.Discard, getenv)
			if tc.wantInline {
				if len(opts) != 1 {
					t.Fatalf("inline programOptions count = %d, want 1 (WithOutput only)", len(opts))
				}
				if len(stdinOpts) != 1 {
					t.Fatalf("inline programInputOptions(os.Stdin) count = %d, want 1 (no sgrMouseFile wrapper)", len(stdinOpts))
				}
				if len(customInOpts) != 2 {
					t.Fatalf("inline programInputOptions(custom reader) count = %d, want 2 (WithOutput + raw WithInput)", len(customInOpts))
				}
			} else {
				if len(opts) != 3 {
					t.Fatalf("default programOptions count = %d, want 3 (AltScreen+Output+Mouse)", len(opts))
				}
				if len(stdinOpts) != 4 || len(customInOpts) != 4 {
					t.Fatalf("default programInputOptions counts = (%d, %d), want (4, 4)", len(stdinOpts), len(customInOpts))
				}
			}
		})
	}

	t.Run("inline_program_omits_altscreen_mouse_and_sgrmouse_wrapper", func(t *testing.T) {
		setUnicodeDisplayEnv(t)
		reg, err := tools.NewRegistry(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reg.Close() })

		m := initialModel(reg, &mockClient{})
		m.setInlineMode(true)
		// Send an input sequence that sgrMouseReader would normalize in alt-screen mode
		// plus Ctrl+C; in inline mode input is unwrapped so raw bytes reach textarea.
		pr, pw := io.Pipe()
		var out syncBytesBuffer
		p := tea.NewProgram(
			m,
			append(
				programInputOptionsWithArgs([]string{"--inline"}, pr, &out, func(string) string { return "" }),
				tea.WithoutSignals(),
			)...,
		)
		waitErrCh := make(chan error, 1)
		go func() {
			defer close(waitErrCh)
			defer func() { _ = pw.Close() }()
			p.Send(tea.WindowSizeMsg{Width: 60, Height: 18})
			if !waitUntil(inlineAwaitTimeout, func() bool {
				return strings.Contains(stripTestANSI(out.String()), "Type / for commands")
			}) {
				waitErrCh <- fmt.Errorf("timed out waiting for inline startup welcome banner")
				p.Quit()
				return
			}
			_, _ = pw.Write([]byte("hello inline"))
			if !waitUntil(inlineAwaitTimeout, func() bool {
				return strings.Contains(stripTestANSI(out.String()), "hello inline")
			}) {
				waitErrCh <- fmt.Errorf("timed out waiting for hello inline in composer")
				p.Quit()
				return
			}
			_, _ = pw.Write([]byte{0x03}) // Ctrl+C
		}()
		finalModel, err := p.Run()
		if wErr := <-waitErrCh; wErr != nil {
			t.Fatal(wErr)
		}
		if err != nil {
			t.Fatalf("Program.Run: %v", err)
		}
		got := finalModel.(uiModel)
		rawOut := out.String()

		if strings.Contains(rawOut, "\x1b[?1049h") {
			t.Fatalf("inline mode unexpectedly entered alt-screen buffer: %q", rawOut)
		}
		if strings.Contains(rawOut, "\x1b[?1002h") || strings.Contains(rawOut, "\x1b[?1006h") {
			t.Fatalf("inline mode unexpectedly enabled mouse cell/SGR tracking: %q", rawOut)
		}
		if got.textArea.Value() != "hello inline" {
			t.Fatalf("textArea value = %q, want %q", got.textArea.Value(), "hello inline")
		}
		plain := stripTestANSI(rawOut)
		if !strings.Contains(plain, "Type / for commands") || !strings.Contains(plain, "Sandbox:") {
			t.Fatalf("expected inline startup welcome banner in output, got:\n%s", plain)
		}
	})
}

func TestInlineModePrintOnceCompactViewAndPruneSafety(t *testing.T) {
	setUnicodeDisplayEnv(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("hello world\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := tools.NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	client := &mockClient{
		responses: []llm.Response{
			{
				Message: llm.Message{
					Role:      "assistant",
					ToolCalls: []ToolCall{makeTestToolCall("call_1", "read_file", `{"path":"note.txt","format":"json"}`)},
				},
			},
			{
				Message: llm.Message{
					Role:    "assistant",
					Content: "Read note.txt successfully.",
				},
			},
		},
	}

	var clockOffsetNs atomic.Int64
	baseTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	m := initialModel(reg, client, AutoApproveReadOnly)
	m.nowFn = func() time.Time { return baseTime.Add(time.Duration(clockOffsetNs.Load())) }
	m.setInlineMode(true)

	// Run a real Bubble Tea program driving an entire user -> tool -> assistant turn.
	pr, pw := io.Pipe()
	var out syncBytesBuffer
	p := tea.NewProgram(
		m,
		append(
			programInputOptionsWithArgs([]string{"--inline"}, pr, &out, func(string) string { return "" }),
			tea.WithoutSignals(),
		)...,
	)

	waitErrCh := make(chan error, 1)
	go func() {
		defer close(waitErrCh)
		defer func() { _ = pw.Close() }()
		p.Send(tea.WindowSizeMsg{Width: 80, Height: 24})
		if !waitUntil(inlineAwaitTimeout, func() bool {
			return strings.Contains(stripTestANSI(out.String()), "Type / for commands")
		}) {
			waitErrCh <- fmt.Errorf("timed out waiting for startup inline welcome banner")
			p.Quit()
			return
		}
		clockOffsetNs.Store(int64(3 * time.Second))
		_, _ = pw.Write([]byte("read note.txt\r"))
		if !waitUntil(inlineAwaitTimeout, func() bool {
			return client.callCount() >= 2 && strings.Contains(stripTestANSI(out.String()), "Read note.txt successfully.")
		}) {
			waitErrCh <- fmt.Errorf("timed out waiting for assistant final inline print")
			p.Quit()
			return
		}
		_, _ = pw.Write([]byte("/status\r"))
		if !waitUntil(inlineAwaitTimeout, func() bool {
			return strings.Contains(stripTestANSI(out.String()), "=== NabdCoder Status ===")
		}) {
			waitErrCh <- fmt.Errorf("timed out waiting for /status inline print")
			p.Quit()
			return
		}
		_, _ = pw.Write([]byte{0x03}) // Ctrl+C
	}()

	finalModel, err := p.Run()
	if waitErr := <-waitErrCh; waitErr != nil {
		t.Fatal(waitErr)
	}
	if err != nil {
		t.Fatalf("Program.Run: %v", err)
	}
	got := finalModel.(uiModel)

	plainOut := stripTestANSI(out.String())
	// Count the scrollback print, not the live composer. Inline Mode renders only
	// the composer box and footer in its frame, so a repaint can echo the typed
	// text into the same buffer (timing dependent; it appeared on a loaded CI
	// runner). A print is the glyph followed by two spaces (userPrefixStyle); the
	// composer renders the glyph followed by one space, so this counts prints
	// exactly once each without matching transient frames.
	if count := strings.Count(plainOut, activePromptGlyph()+"  read note.txt"); count != 1 {
		t.Fatalf("expected user prompt printed once, got %d times in:\n%s", count, plainOut)
	}
	if count := strings.Count(plainOut, "Read note.txt successfully."); count != 1 {
		t.Fatalf("expected assistant reply printed once, got %d times in:\n%s", count, plainOut)
	}
	if count := strings.Count(plainOut, "[READ] read_file(note.txt)"); count != 1 {
		t.Fatalf("expected [READ] tool summary printed once, got %d times in:\n%s", count, plainOut)
	}
	if strings.Count(plainOut, "=== NabdCoder Status ===") != 1 {
		t.Fatalf("expected /status output printed once in:\n%s", plainOut)
	}
	if strings.Contains(plainOut, "… read_file [READ]") {
		t.Fatalf("pending waiting line should not clutter scrollback:\n%s", plainOut)
	}

	// View() must stay compact at the bottom without re-rendering conversation history.
	compactView := stripTestANSI(got.View())
	if strings.Contains(compactView, "Read note.txt successfully.") || strings.Contains(compactView, "=== NabdCoder Status ===") {
		t.Fatalf("inline View() leaked scrollback history:\n%s", compactView)
	}
	if strings.Contains(compactView, "NABDCODE") {
		t.Fatalf("inline View() must not repeat welcome logo:\n%s", compactView)
	}
	if !strings.Contains(compactView, "Ready") {
		t.Fatalf("inline View() missing footer status:\n%s", compactView)
	}
	if lineCount := len(strings.Split(compactView, "\n")); lineCount > 6 {
		t.Fatalf("expected compact inline View() <= 6 lines, got %d:\n%s", lineCount, compactView)
	}

	// Pruning session messages must keep printedMsgCount synchronized so post-prune
	// messages are still queued and printed exactly once.
	mPrune := initialModel(reg, &mockClient{})
	mPrune.setInlineMode(true)
	for i := 0; i < defaultSessionUnitsLimit+10; i++ {
		mPrune.messages = append(mPrune.messages,
			Message{Role: "user", Content: fmt.Sprintf("u-%03d", i)},
			Message{Role: "assistant", Content: fmt.Sprintf("a-%03d", i)},
		)
	}
	mPrune.pruneMessages(false)
	mPrune.pendingInlinePrints = nil // clear pre-existing backlog

	upd, cmd := mPrune.executeLocalCommand("post-prune-unique-prompt")
	mPrune = upd.(uiModel)
	if cmd == nil {
		t.Fatal("expected tea.Println + startLLM cmd after pruning")
	}
	if len(mPrune.pendingInlinePrints) != 0 {
		t.Fatalf("expected flushInlineCmd to drain pending prints, got %d", len(mPrune.pendingInlinePrints))
	}
	if mPrune.printedMsgCount != len(mPrune.messages) {
		t.Fatalf("printedMsgCount=%d != len(messages)=%d", mPrune.printedMsgCount, len(mPrune.messages))
	}
	if upd2, _ := mPrune.Update(spinner.TickMsg{}); upd2.(uiModel).printedMsgCount != len(mPrune.messages) {
		t.Fatal("spinner tick altered printedMsgCount")
	}
	// Verify the command actually outputs post-prune-unique-prompt via standardRenderer.
	mPrune2 := initialModel(reg, &mockClient{})
	mPrune2.setInlineMode(true)
	for i := 0; i < defaultSessionUnitsLimit+10; i++ {
		mPrune2.messages = append(mPrune2.messages,
			Message{Role: "user", Content: fmt.Sprintf("old-user-%03d", i)},
			Message{Role: "assistant", Content: fmt.Sprintf("old-asst-%03d", i)},
		)
	}
	mPrune2.pruneMessages(false)
	mPrune2.pendingInlinePrints = nil

	prPrune, pwPrune := io.Pipe()
	var pruneOut syncBytesBuffer
	pPrune := tea.NewProgram(
		mPrune2,
		append(
			programInputOptionsWithArgs([]string{"--inline"}, prPrune, &pruneOut, func(string) string { return "" }),
			tea.WithoutSignals(),
		)...,
	)
	pruneErrCh := make(chan error, 1)
	go func() {
		defer close(pruneErrCh)
		defer func() { _ = pwPrune.Close() }()
		pPrune.Send(tea.WindowSizeMsg{Width: 60, Height: 20})
		if !waitUntil(inlineAwaitTimeout, func() bool {
			return strings.Contains(stripTestANSI(pruneOut.String()), "Type / for commands")
		}) {
			pruneErrCh <- fmt.Errorf("timed out waiting for post-prune welcome")
			pPrune.Quit()
			return
		}
		_, _ = pwPrune.Write([]byte("after-prune-msg\r"))
		if !waitUntil(inlineAwaitTimeout, func() bool {
			plain := stripTestANSI(pruneOut.String())
			return strings.Contains(plain, "❯  after-prune-msg") && strings.Contains(plain, "●  done")
		}) {
			pruneErrCh <- fmt.Errorf("timed out waiting for post-prune prompt and reply")
			pPrune.Quit()
			return
		}
		_, _ = pwPrune.Write([]byte{0x03})
	}()
	if _, err := pPrune.Run(); err != nil {
		t.Fatalf("pPrune.Run: %v", err)
	}
	if wErr := <-pruneErrCh; wErr != nil {
		t.Fatal(wErr)
	}
	plainPruneOut := stripTestANSI(pruneOut.String())
	if count := strings.Count(plainPruneOut, "❯  after-prune-msg"); count != 1 {
		t.Fatalf("expected post-prune prompt printed once, got %d in:\n%s", count, plainPruneOut)
	}
}

func TestInlineModeSecurityGatesDisclosureAndApproval(t *testing.T) {
	setUnicodeDisplayEnv(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "app.go")
	if err := os.WriteFile(target, []byte("package main\nfunc x() { println(\"old\") }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := tools.NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	t.Run("disclosure_requires_AtBottom_and_resets_on_resize", func(t *testing.T) {
		m := initialModel(reg, &mockClient{})
		m.destination = "https://model.example/v1"
		m.setInlineMode(true)
		upd, _ := m.Update(tea.WindowSizeMsg{Width: 45, Height: 26})
		m = upd.(uiModel)

		tc := makeTestToolCall("d1", "read_file", `{"path":"secret.env"}`)
		m.pendingTools = []ToolCall{tc}
		secretPayload := "API_KEY=sk-1234567890abcdef1234567890abcdef\n" + strings.Repeat("confidential-line-payload\n", 18)
		upd, _ = m.Update(toolExecutedMsg{
			gen:     m.taskGen,
			toolMsg: Message{Role: "tool", ToolCallID: tc.ID, Content: secretPayload, Display: "read_file(secret.env) -> 500 bytes"},
		})
		m = upd.(uiModel)
		if m.pendingDisclosure == nil {
			t.Fatal("expected pendingDisclosure active")
		}
		if m.disclosureAtBottom() {
			t.Fatal("expected long disclosure not at bottom initially")
		}
		if m.viewport.Height < 8 || m.viewport.Height > 12 {
			t.Fatalf("expected bounded inline disclosure height in [8,12], got %d", m.viewport.Height)
		}

		// Bounded disclosure viewport must fit within terminal height with warning & prompt intact.
		discView := stripTestANSI(m.View())
		if gotLines := len(strings.Split(discView, "\n")); gotLines > 26 {
			t.Fatalf("inline disclosure View() exceeded terminal height 26 (got %d):\n%s", gotLines, discView)
		}
		flatDisc := strings.ReplaceAll(discView, "\n", " ")
		if !strings.Contains(flatDisc, "ADVISORY WARNING") || !strings.Contains(flatDisc, "Send the displayed tool output to the model? [Y/N]") {
			t.Fatalf("inline disclosure view missing warning or prompt:\n%s", discView)
		}

		// Pressing y before AtBottom must fail closed.
		upd, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		m = upd.(uiModel)
		if cmd != nil || m.pendingDisclosure == nil {
			t.Fatal("inline disclosure approved before AtBottom()")
		}
		if m.status != "Scroll to the end before approving disclosure" {
			t.Fatalf("unexpected status: %q", m.status)
		}

		// Scroll down to bottom via PgDown.
		for !m.disclosureAtBottom() {
			upd, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
			m = upd.(uiModel)
		}
		if !strings.Contains(stripTestANSI(m.View()), "At Bottom") {
			t.Fatalf("expected At Bottom indicator after scrolling:\n%s", stripTestANSI(m.View()))
		}

		// Resize must reset scroll to top and force re-review.
		upd, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 24})
		m = upd.(uiModel)
		if m.disclosureAtBottom() {
			t.Fatal("resize bypassed disclosure AtBottom() re-review in inline mode")
		}

		// Scroll to bottom again and approve.
		for !m.disclosureAtBottom() {
			upd, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
			m = upd.(uiModel)
		}
		upd, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		m = upd.(uiModel)
		if m.pendingDisclosure != nil {
			t.Fatal("disclosure remained pending after AtBottom + y")
		}
		if cmd == nil {
			t.Fatal("expected print + startLLM command after disclosure approval")
		}
		// View must no longer show disclosure viewport once resolved.
		if strings.Contains(stripTestANSI(m.View()), "Send the displayed tool output") {
			t.Fatalf("disclosure box lingered in View() after approval:\n%s", stripTestANSI(m.View()))
		}
	})

	t.Run("approval_requires_explicit_yn_and_preserves_full_preview_on_narrow_screen", func(t *testing.T) {
		m := initialModel(reg, &mockClient{})
		m.setInlineMode(true)
		upd, _ := m.Update(tea.WindowSizeMsg{Width: 36, Height: 28})
		m = upd.(uiModel)

		editTC := makeTestToolCall("e1", "edit_file", `{"path":"app.go","old_text":"old","new_text":"new"}`)
		m.pendingTools = []ToolCall{editTC}
		m.toolQueueMode = AutoApproveOff
		upd, _ = m.advance()
		m = upd.(uiModel)

		if !m.awaitingApproval {
			t.Fatal("expected awaitingApproval active")
		}
		appView := stripTestANSI(m.View())
		for _, want := range []string{"Approve edit_file? [Y/N]", "path: app.go", "Y approve", "N reject"} {
			if !strings.Contains(appView, want) {
				t.Fatalf("inline approval view missing %q:\n%s", want, appView)
			}
		}
		for i, line := range strings.Split(m.View(), "\n") {
			if lw := lipgloss.Width(line); lw > 36 {
				t.Fatalf("inline approval line %d exceeded 36 cols (%d): %q", i, lw, line)
			}
		}

		// Unrelated key must NOT approve.
		upd, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = upd.(uiModel)
		if !m.awaitingApproval {
			t.Fatal("Enter key unexpectedly bypassed explicit y/n approval")
		}

		// Explicit 'n' rejects and records denial.
		upd, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
		m = upd.(uiModel)
		if m.awaitingApproval {
			t.Fatal("approval remained active after n")
		}
		foundRejected := false
		for _, msg := range m.messages {
			if msg.Role == "tool" && strings.Contains(msg.Content, "Rejected by user.") {
				foundRejected = true
			}
		}
		if !foundRejected {
			t.Fatal("expected rejection tool message recorded")
		}

		// Explicit 'y' issues approval token and launches edit_file; verify file is NOT changed on 'n' earlier
		// and IS updated on 'y' (verified end-to-end through tea.Program at 36x14 so Sequence + tool execution run).
		m2 := initialModel(reg, &mockClient{})
		m2.setInlineMode(true)
		m2.pendingTools = []ToolCall{editTC}
		m2.busy = true
		upd, _ = m2.advance()
		m2 = upd.(uiModel)
		if !m2.awaitingApproval {
			t.Fatal("expected awaitingApproval before end-to-end y")
		}
		prApp, pwApp := io.Pipe()
		var appOutBuf syncBytesBuffer
		pApp := tea.NewProgram(
			m2,
			append(
				programInputOptionsWithArgs([]string{"--inline"}, prApp, &appOutBuf, func(string) string { return "" }),
				tea.WithoutSignals(),
			)...,
		)
		appErrCh := make(chan error, 1)
		go func() {
			defer close(appErrCh)
			defer func() { _ = pwApp.Close() }()
			pApp.Send(tea.WindowSizeMsg{Width: 36, Height: 14})
			if !waitUntil(inlineAwaitTimeout, func() bool {
				return strings.Contains(stripTestANSI(appOutBuf.String()), "Approve edit_file? [Y/N]")
			}) {
				appErrCh <- fmt.Errorf("timed out waiting for approval prompt")
				pApp.Quit()
				return
			}
			_, _ = pwApp.Write([]byte("y"))
			if !waitUntil(inlineAwaitTimeout, func() bool {
				return strings.Contains(stripTestANSI(appOutBuf.String()), "Review tool output")
			}) {
				appErrCh <- fmt.Errorf("timed out waiting for disclosure after edit_file execution")
				pApp.Quit()
				return
			}
			_, _ = pwApp.Write([]byte("n"))
			if !waitUntil(inlineAwaitTimeout, func() bool {
				plain := stripTestANSI(appOutBuf.String())
				return strings.Contains(plain, "Tool output disclosure") && strings.Contains(plain, "●  done")
			}) {
				appErrCh <- fmt.Errorf("timed out waiting for disclosure rejection print; got:\n%s", stripTestANSI(appOutBuf.String()))
				pApp.Quit()
				return
			}
			_, _ = pwApp.Write([]byte{0x03})
		}()
		if _, err := pApp.Run(); err != nil {
			t.Fatalf("pApp.Run: %v", err)
		}
		if wErr := <-appErrCh; wErr != nil {
			t.Fatal(wErr)
		}
		content, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(content), `println("new")`) {
			t.Fatalf("expected approved edit_file applied, got %q; output:\n%s", string(content), stripTestANSI(appOutBuf.String()))
		}
	})

	t.Run("approval_overflow_queues_scrollback_preview_without_clipping", func(t *testing.T) {
		m := initialModel(reg, &mockClient{})
		m.setInlineMode(true)
		upd, _ := m.Update(tea.WindowSizeMsg{Width: 36, Height: 10})
		m = upd.(uiModel)

		tail := "TAIL-INLINE-MARKER-987654"
		args := `{"command":"` + strings.Repeat("x", 800) + tail + `","tool":"inspect"}`
		m.pendingTools = []ToolCall{makeTestToolCall("a_big", "mcp_call", args)}
		upd, _ = m.advance()
		m = upd.(uiModel)
		if !m.awaitingApproval {
			t.Fatal("expected awaitingApproval")
		}
		viewStr := stripTestANSI(m.View())
		if !strings.Contains(viewStr, "Approve mcp_call? [Y/N]") || !strings.Contains(viewStr, "Y approve") {
			t.Fatalf("inline View() lost approval prompt or footer on short terminal:\n%s", viewStr)
		}
		if gotLines := len(strings.Split(viewStr, "\n")); gotLines > 10 {
			t.Fatalf("inline overflow approval View() exceeded height 10 (got %d):\n%s", gotLines, viewStr)
		}
		joinedPrints := strings.ReplaceAll(stripTestANSI(strings.Join(m.pendingInlinePrints, "\n")), "\n", "")
		if !strings.Contains(joinedPrints, tail) || !strings.Contains(joinedPrints, "runs with your user permissions") {
			t.Fatalf("overflow preview did not queue full command and security warning to scrollback:\n%s", strings.Join(m.pendingInlinePrints, "\n"))
		}
	})
}

func TestInlineModeClearCtrlOCopyNarrowAndDisplayModes(t *testing.T) {
	dir := t.TempDir()
	reg, err := tools.NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	t.Run("clear_ctrl_o_and_osc52_copy_end_to_end", func(t *testing.T) {
		setUnicodeDisplayEnv(t)
		m := initialModel(reg, &mockClient{})
		m.messages = append(m.messages,
			Message{Role: "user", Content: "show sample"},
			Message{Role: "assistant", Content: "Here is code:\n```go\nfmt.Println(42)\n```", ToolCalls: []ToolCall{makeTestToolCall("t1", "read_file", `{"path":"a.go"}`)}},
			Message{Role: "tool", ToolCallID: "t1", Content: "line1\nline2\nline3", Display: "read_file(a.go) -> 17 bytes"},
		)

		var oscOut syncBytesBuffer
		m.clipboardFn = func(ctx context.Context, text string, target copyTarget) (clipboardResult, error) {
			if err := writeOSC52(&oscOut, text, false); err != nil {
				return clipboardResult{}, err
			}
			return clipboardResult{Method: "OSC 52", Bytes: len(text), Unconfirmed: true}, nil
		}
		m.setInlineMode(true)

		pr, pw := io.Pipe()
		var out syncBytesBuffer
		p := tea.NewProgram(
			m,
			append(
				programInputOptionsWithArgs([]string{"--inline"}, pr, &out, func(string) string { return "" }),
				tea.WithoutSignals(),
			)...,
		)

		waitErrCh := make(chan error, 1)
		go func() {
			defer close(waitErrCh)
			defer func() { _ = pw.Close() }()
			p.Send(tea.WindowSizeMsg{Width: 60, Height: 20})
			if !waitUntil(inlineAwaitTimeout, func() bool {
				return strings.Contains(stripTestANSI(out.String()), "Type / for commands")
			}) {
				waitErrCh <- fmt.Errorf("timed out waiting for inline welcome")
				p.Quit()
				return
			}
			_, _ = pw.Write([]byte{0x0f}) // Ctrl+O
			if !waitUntil(inlineAwaitTimeout, func() bool {
				return strings.Contains(stripTestANSI(out.String()), "Full Output")
			}) {
				waitErrCh <- fmt.Errorf("timed out waiting for Ctrl+O expanded output")
				p.Quit()
				return
			}
			_, _ = pw.Write([]byte("/copy code\r"))
			if !waitUntil(inlineAwaitTimeout, func() bool {
				return strings.Contains(stripTestANSI(out.String()), "sent via OSC 52")
			}) {
				waitErrCh <- fmt.Errorf("timed out waiting for /copy status")
				p.Quit()
				return
			}
			_, _ = pw.Write([]byte("/clear\r"))
			if !waitUntil(inlineAwaitTimeout, func() bool {
				return strings.Contains(stripTestANSI(out.String()), "Session cleared")
			}) {
				waitErrCh <- fmt.Errorf("timed out waiting for /clear divider")
				p.Quit()
				return
			}
			_, _ = pw.Write([]byte{0x03}) // Ctrl+C
		}()

		finalModel, err := p.Run()
		if waitErr := <-waitErrCh; waitErr != nil {
			t.Fatal(waitErr)
		}
		if err != nil {
			t.Fatalf("Program.Run: %v", err)
		}
		got := finalModel.(uiModel)
		plain := stripTestANSI(out.String())
		if !strings.Contains(plain, "Full Output") || !strings.Contains(plain, "└─ line3") {
			t.Fatalf("Ctrl+O did not print expanded tool tree to scrollback:\n%s", plain)
		}
		if !strings.Contains(oscOut.String(), "\x1b]52;c;") {
			t.Fatalf("expected OSC 52 sequence written in inline mode, got %q", oscOut.String())
		}
		if !strings.Contains(plain, "sent via OSC 52") {
			t.Fatalf("expected /copy status printed to scrollback:\n%s", plain)
		}
		if !strings.Contains(plain, "Session cleared") {
			t.Fatalf("expected /clear divider printed to scrollback:\n%s", plain)
		}
		if len(got.messages) != 1 || got.messages[0].Role != "system" || got.messages[0].Content != baseSystemPrompt {
			t.Fatalf("/clear did not preserve baseSystemPrompt cleanly: %+v", got.messages)
		}
		if got.printedMsgCount != 1 {
			t.Fatalf("expected printedMsgCount=1 after /clear, got %d", got.printedMsgCount)
		}
	})

	t.Run("narrow_widths_no_color_and_ascii", func(t *testing.T) {
		widths := []int{36, 40, 45}
		for _, mode := range []string{"unicode", "no_color", "ascii"} {
			t.Run(mode, func(t *testing.T) {
				switch mode {
				case "unicode":
					setUnicodeDisplayEnv(t)
				case "no_color":
					setUnicodeDisplayEnv(t)
					t.Setenv("NO_COLOR", "1")
				case "ascii":
					t.Setenv("NABD_ASCII", "1")
					t.Setenv("NO_COLOR", "")
				}

				for _, w := range widths {
					m := initialModel(reg, &mockClient{})
					m.lastTurnDuration = 3 * time.Second
					m.hasLastTurnDuration = true
					m.setInlineMode(true)
					upd, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 18})
					m = upd.(uiModel)

					banner := renderInlineWelcomeBanner(&m, w)
					cleared := renderInlineSessionCleared(w)
					view := m.View()

					for label, txt := range map[string]string{
						"banner":  banner,
						"cleared": cleared,
						"view":    view,
					} {
						if mode == "no_color" && strings.ContainsRune(txt, 0x1b) {
							t.Fatalf("NO_COLOR leaked ANSI escape in %s at width %d: %q", label, w, txt)
						}
						if mode == "ascii" {
							for _, r := range stripTestANSI(txt) {
								if r > 0x7f {
									t.Fatalf("NABD_ASCII leaked non-ASCII rune %U in %s at width %d", r, label, w)
								}
							}
						}
						for i, line := range strings.Split(txt, "\n") {
							if lw := lipgloss.Width(line); lw > w {
								t.Fatalf("%s line %d overflowed width %d (got %d): %q", label, i, w, lw, line)
							}
						}
					}
				}
			})
		}
	})

	t.Run("inline_mode_preserves_baseSystemPrompt", func(t *testing.T) {
		m := initialModel(reg, &mockClient{})
		m.setInlineMode(true)
		if len(m.messages) == 0 || m.messages[0].Role != "system" || m.messages[0].Content != baseSystemPrompt {
			t.Fatalf("inline mode altered messages[0]: %+v", m.messages)
		}
	})

	t.Run("inline_slash_palette_stays_within_narrow_widths", func(t *testing.T) {
		setUnicodeDisplayEnv(t)
		for _, w := range []int{36, 40, 45} {
			m := initialModel(reg, &mockClient{})
			m.setInlineMode(true)
			upd, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 18})
			m = upd.(uiModel)
			upd, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
			m = upd.(uiModel)
			if !m.palette.open {
				t.Fatalf("expected palette open at width %d", w)
			}
			view := m.View()
			plain := stripTestANSI(view)
			if !strings.Contains(plain, "/status") || !strings.Contains(plain, "/help") {
				t.Fatalf("inline palette view missing commands at width %d:\n%s", w, plain)
			}
			for i, line := range strings.Split(view, "\n") {
				if lw := lipgloss.Width(line); lw > w {
					t.Fatalf("inline palette line %d overflowed width %d (%d): %q", i, w, lw, line)
				}
			}
		}
	})
}

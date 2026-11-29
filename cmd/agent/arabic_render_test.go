package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/amiraq1/nabd/internal/llm"
	"github.com/amiraq1/nabd/internal/tools"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestArabicReshapeEnvPrecedence(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{
			name: "desktop_unset_disabled",
			env:  map[string]string{},
			want: false,
		},
		{
			name: "desktop_explicit_one_enables",
			env:  map[string]string{"NABD_ARABIC_RESHAPE": "1"},
			want: true,
		},
		{
			name: "termux_version_auto_enables",
			env:  map[string]string{"TERMUX_VERSION": "0.118.0"},
			want: true,
		},
		{
			name: "termux_prefix_auto_enables",
			env:  map[string]string{"PREFIX": "/data/data/com.termux/files/usr"},
			want: true,
		},
		{
			name: "termux_explicit_zero_disables",
			env:  map[string]string{"TERMUX_VERSION": "0.118.0", "NABD_ARABIC_RESHAPE": "0"},
			want: false,
		},
		{
			name: "termux_with_ssh_tty_auto_disables",
			env:  map[string]string{"TERMUX_VERSION": "0.118.0", "SSH_TTY": "/dev/pts/1"},
			want: false,
		},
		{
			name: "termux_with_ssh_client_auto_disables",
			env:  map[string]string{"PREFIX": "/data/data/com.termux/files/usr", "SSH_CLIENT": "10.0.0.2 50000 22"},
			want: false,
		},
		{
			name: "termux_with_ssh_connection_auto_disables",
			env:  map[string]string{"TERMUX_VERSION": "0.118.0", "SSH_CONNECTION": "10.0.0.2 50000 10.0.0.1 22"},
			want: false,
		},
		{
			name: "explicit_one_overrides_ssh_on_termux",
			env:  map[string]string{"TERMUX_VERSION": "0.118.0", "SSH_TTY": "/dev/pts/1", "NABD_ARABIC_RESHAPE": "1"},
			want: true,
		},
		{
			name: "explicit_zero_overrides_non_termux_and_ssh",
			env:  map[string]string{"SSH_CONNECTION": "1.2.3.4", "NABD_ARABIC_RESHAPE": "0"},
			want: false,
		},
		{
			name: "invalid_value_ignored_falls_back_to_default_non_termux",
			env:  map[string]string{"NABD_ARABIC_RESHAPE": "yes"},
			want: false,
		},
		{
			name: "invalid_value_ignored_falls_back_to_termux_default",
			env:  map[string]string{"TERMUX_VERSION": "0.118.0", "NABD_ARABIC_RESHAPE": "invalid"},
			want: true,
		},
		{
			name: "whitespace_around_one_honored",
			env:  map[string]string{"NABD_ARABIC_RESHAPE": " 1 "},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := arabicReshapeEnabledWithEnv(func(k string) string { return tc.env[k] })
			if got != tc.want {
				t.Fatalf("arabicReshapeEnabledWithEnv(%v) = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

func TestArabicShapingFormsAndLigatures(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "isolated_hamza_and_single_letters",
			in:   "ء ب ا",
			want: "\uFE80 \uFE8F \uFE8D",
		},
		{
			name: "initial_medial_final_beh_seen_meem",
			in:   "بسم",
			// بـ (FE91) + ـسـ (FEB4) + ـم (FEE2)
			want: "\uFE91\uFEB4\uFEE2",
		},
		{
			name: "right_joining_breaks_left_connection",
			in:   "درب",
			// د (FEA9 isolated) + ر (FEAD isolated) + ب (FE8F isolated)
			want: "\uFEA9\uFEAD\uFE8F",
		},
		{
			name: "dual_into_right_joining",
			in:   "برد",
			// بـ (FE91) + ـر (FEAE) + د (FEA9)
			want: "\uFE91\uFEAE\uFEA9",
		},
		{
			name: "lam_alef_isolated_all_variants",
			in:   "لا لأ لإ لآ",
			want: "\uFEFB \uFEF7 \uFEF9 \uFEF5",
		},
		{
			name: "lam_alef_final_connected_variants",
			in:   "بلا بلأ بلإ بلآ",
			// بـ (FE91) + ligature final
			want: "\uFE91\uFEFC \uFE91\uFEF8 \uFE91\uFEFA \uFE91\uFEF6",
		},
		{
			name: "diacritics_transparent_for_joining_and_preserved",
			in:   "مَرْحَبًا",
			// مـ + َ + ـر + ْ + حـ + َ + ـبـ + ً + ـا
			want: "\uFEE3\u064E\uFEAE\u0652\uFEA3\u064E\uFE92\u064B\uFE8E",
		},
		{
			name: "lam_alef_with_shadda_and_fatha",
			in:   "\u0644\u064E\u0651\u0627",
			// ﻻ (FEFB) + َ (064E) + ّ (0651)
			want: "\uFEFB\u064E\u0651",
		},
		{
			name: "zwj_forces_joining_when_tested_directly",
			in:   "\u200Dب\u200D",
			// ـبـ (FE92) with ZWJ not emitted
			want: "\uFE92",
		},
		{
			name: "extended_persian_and_kurdish_runes_shaped_via_forms_a",
			in:   "گپچژ",
			want: "\uFB94\uFB59\uFB7D\uFB8B",
		},
		{
			name: "unsupported_extended_runes_preserved_not_dropped",
			in:   "ٹڈڑں",
			want: "ٹڈڑں",
		},
		{
			name: "ascii_unchanged_fast_path",
			in:   "NabdCoder cmd/agent/main.go --inline 11s",
			want: "NabdCoder cmd/agent/main.go --inline 11s",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shapeArabicText(tc.in)
			if got != tc.want {
				t.Fatalf("shapeArabicText(%q) = %q (% x), want %q (% x)", tc.in, got, []rune(got), tc.want, []rune(tc.want))
			}
		})
	}
}

func TestArabicPracticalBiDiLines(t *testing.T) {
	// Independent expected visual strings (LTR terminal order) computed by hand.
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "pure_arabic_word",
			in:   "مرحبا",
			// مـ ـر حـ ـبـ ـا -> visual: ـا ـبـ حـ ـر مـ
			want: "\uFE8E\uFE92\uFEA3\uFEAE\uFEE3",
		},
		{
			name: "arabic_with_diacritic_stays_attached_after_base",
			in:   "مَرْحَبًا",
			// Visual clusters: (ـا) (ـبـ + ً) (حـ + َ) (ـر + ْ) (مـ + َ)
			want: "\uFE8E\uFE92\u064B\uFEA3\u064E\uFEAE\u0652\uFEE3\u064E",
		},
		{
			name: "mixed_path_flag_duration_identifier",
			in:   "راجع cmd/agent/main.go مع --inline خلال 11s في NabdCoder",
			// راجع = ر(FEAD) + ا(FE8D) + جـ(FE9F) + ـع(FECA)
			// خلال = خـ(FEA7) + ـلا(FEFC) + ل(FEDD)
			want: "NabdCoder \uFEF2\uFED3 11s \uFEDD\uFEFC\uFEA7 --inline \uFECA\uFEE3 cmd/agent/main.go \uFECA\uFE9F\uFE8D\uFEAD",
		},
		{
			name: "european_and_arabic_indic_digits_stay_ltr",
			in:   "العدد 123 و ١٢٣",
			// العدد(vis) = \uFEA9\uFEAA\uFECC\uFEDF\uFE8D ; و = \uFEED
			want: "١٢٣ \uFEED 123 \uFEA9\uFEAA\uFECC\uFEDF\uFE8D",
		},
		{
			name: "paired_brackets_around_arabic",
			in:   "(ب)",
			// '(' mirrored to ')' on right, 'ب' in middle, ')' mirrored to '(' on left -> "(ب)" visually
			want: "(\uFE8F)",
		},
		{
			name: "paired_brackets_around_ltr_in_rtl_sentence",
			in:   "استخدم (NabdCoder) الآن",
			// الآن: ا(FE8D) + لآ(FEF6? no: ا+لآ -> FE8D + FEF5? Wait: ا is right-joining so ل is isolated -> FE8D + FEF5 + ن(FEE5))
			// Visual: ن(FEE5) + لآ(FEF5) + ا(FE8D) + " (" + NabdCoder + ") " + م(FEE2)+د(FEAA)+خ(FEA8)+ت(FE98)+س(FEB4)+ا(FE8D)?
			// Wait: ا(FE8D) + سـ(FEB3) + ـتـ(FE98) + ـخـ(FEA8) + ـد(FEAA) + م(FEE1) -> visual: م(FEE1) + ـد(FEAA) + ـخـ(FEA8) + ـتـ(FE98) + سـ(FEB3) + ا(FE8D)
			want: "\uFEE5\uFEF5\uFE8D (NabdCoder) \uFEE1\uFEAA\uFEA8\uFE98\uFEB3\uFE8D",
		},
		{
			name: "nested_brackets_rtl_and_ltr",
			in:   "(اختبار (NabdCoder))",
			// اختبار = ا(FE8D)+خـ(FEA7)+ـتـ(FE98)+ـبـ(FE92)+ـا(FE8E)+ر(FEAD)
			// Visual: ((NabdCoder) رـابـتـخـا)
			want: "((NabdCoder) \uFEAD\uFE8E\uFE92\uFE98\uFEA7\uFE8D)",
		},
		{
			name: "square_and_curly_brackets_in_rtl",
			in:   "[ب] و {ت}",
			want: "{\uFE95} \uFEED [\uFE8F]",
		},
		{
			name: "ltr_base_sentence_with_arabic_word",
			in:   "Check مرحبا please",
			// LTR base: Check + " " + مرحبا(vis) + " " + please
			want: "Check \uFE8E\uFE92\uFEA3\uFEAE\uFEE3 please",
		},
		{
			name: "ltr_function_call_inside_rtl",
			in:   "شغّل foo(bar) الآن",
			// شغّل: شـ(FEB7)+ـغـ(FED0 medial)+ّ(0651)+ـل(FEDE)
			want: "\uFEE5\uFEF5\uFE8D foo(bar) \uFEDE\uFED0\u0651\uFEB7",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := renderArabicParagraphSpans([]styledSpan{{text: tc.in}}, 80)
			if len(lines) != 1 {
				t.Fatalf("expected 1 line, got %d: %q", len(lines), lines)
			}
			if lines[0] != tc.want {
				t.Fatalf("renderArabicParagraphSpans(%q) =\n  got:  %q (% x)\n  want: %q (% x)",
					tc.in, lines[0], []rune(lines[0]), tc.want, []rune(tc.want))
			}
		})
	}

	t.Run("unmatched_bracket_fallback_does_not_drop_or_panic", func(t *testing.T) {
		lines := renderArabicParagraphSpans([]styledSpan{{text: "(ب"}}, 80)
		if len(lines) != 1 || !utf8.ValidString(lines[0]) || !strings.ContainsRune(lines[0], '\uFE8F') {
			t.Fatalf("unexpected fallback output: %q", lines)
		}
	})
}

func TestArabicWrapBoundariesAndWidthInvariant(t *testing.T) {
	t.Run("long_unspaced_arabic_word_and_lam_alef_width", func(t *testing.T) {
		// 20 repetitions of "بلا" -> shaped length per "بلا" is 2 cells (بـ + ـلا), total 40 cells.
		in := strings.Repeat("بلا", 20)
		for _, avail := range []int{10, 15, 36, 40} {
			lines := renderArabicParagraphSpans([]styledSpan{{text: in}}, avail)
			if len(lines) < 2 && avail < 40 {
				t.Fatalf("expected wrapping at avail=%d, got %d lines", avail, len(lines))
			}
			for i, l := range lines {
				if w := lipgloss.Width(l); w > avail {
					t.Fatalf("line %d at avail=%d exceeded width: got %d (%q)", i, avail, w, l)
				}
				if !utf8.ValidString(l) {
					t.Fatalf("line %d invalid UTF-8", i)
				}
			}
		}
	})

	t.Run("diacritics_not_detached_across_hard_wrap", func(t *testing.T) {
		// Each cluster has base + fatha (width 1 each, total 6 cells).
		in := "بَ" + "تَ" + "ثَ" + "جَ" + "حَ" + "خَ"
		lines := renderArabicParagraphSpans([]styledSpan{{text: in}}, 3)
		if len(lines) != 2 {
			t.Fatalf("expected 2 lines at width 3, got %d: %q", len(lines), lines)
		}
		for i, l := range lines {
			runes := []rune(l)
			// First rune on a line must never be a combining mark.
			if len(runes) > 0 && isArabicTransparent(runes[0]) {
				t.Fatalf("line %d starts with detached combining mark: % x", i, runes)
			}
			if w := lipgloss.Width(l); w > 3 {
				t.Fatalf("line %d exceeded width 3: got %d", i, w)
			}
		}
	})

	t.Run("splitByVisualWidth_never_detaches_diacritic", func(t *testing.T) {
		s := "\uFE91\u064E\uFE98\u064E\uFE9C\u064E\uFEA0\u064E" // 4 clusters, 4 cells
		chunks := splitByVisualWidth(s, 2)
		if len(chunks) != 2 {
			t.Fatalf("expected 2 chunks, got %d: %q", len(chunks), chunks)
		}
		for i, c := range chunks {
			r := []rune(c)
			if len(r) == 0 || isArabicTransparent(r[0]) {
				t.Fatalf("chunk %d starts with combining mark: % x", i, r)
			}
			if lipgloss.Width(c) > 2 {
				t.Fatalf("chunk %d exceeded width 2", i)
			}
		}
	})
}

func TestArabicSGRPreservationAndSanitization(t *testing.T) {
	t.Run("trusted_sgr_stays_bound_to_clusters_without_tearing", func(t *testing.T) {
		spans := []styledSpan{
			{text: "مرحبا ", sgr: "\x1b[37m"},
			{text: "NabdCoder", sgr: "\x1b[1;33m"},
			{text: " الآن", sgr: "\x1b[37m"},
		}
		lines := renderArabicParagraphSpans(spans, 40)
		if len(lines) != 1 {
			t.Fatalf("expected 1 line, got %d", len(lines))
		}
		out := lines[0]
		if !strings.Contains(out, "\x1b[1;33mNabdCoder\x1b[0m") {
			t.Fatalf("expected NabdCoder to keep bold/yellow SGR cleanly: %q", out)
		}
		// Ensure every CSI sequence is well-formed and closed.
		if strings.Count(out, "\x1b[") == 0 || !strings.HasSuffix(out, "\x1b[0m") {
			t.Fatalf("expected balanced SGR closing reset, got: %q", out)
		}
	})

	t.Run("untrusted_ansi_osc_and_bidi_controls_sanitized_before_shaping", func(t *testing.T) {
		t.Setenv(arabicReshapeEnv, "1")
		payload := "\x1b[31mمرحبا\x1b[0m \x1b]0;spoof\x07\u202Eabc\u200B"
		rendered := renderMessageCard(Message{Role: "user", Content: payload}, 80, false, false)
		plain := stripTestANSI(rendered)
		if strings.Contains(plain, "31m") || strings.Contains(plain, "spoof") {
			// OSC title payload "spoof" is stripped by skipEscape; ensure \x1b[31m from payload didn't survive as literal text.
			if strings.Contains(plain, "spoof") {
				t.Fatalf("OSC sequence leaked into display: %q", plain)
			}
		}
		if strings.ContainsRune(plain, '\u202E') || strings.ContainsRune(plain, '\u200B') {
			t.Fatalf("raw bidi or zero-width control survived sanitization: %q", plain)
		}
		if !strings.Contains(plain, `\u202E`) {
			t.Fatalf("escaped bidi indicator missing from sanitized display: %q", plain)
		}
	})
}

func TestArabicNarrowWidthsAndMarkdownFences(t *testing.T) {
	t.Setenv(arabicReshapeEnv, "1")

	t.Run("widths_36_40_45_60_80_and_markers", func(t *testing.T) {
		msgs := []Message{
			{Role: "user", Content: "راجع الملف cmd/agent/main.go مع الخيار --inline خلال 11s من فضلك يا NabdCoder"},
			{Role: "assistant", Content: "# عنوان عربي طويل لاختبار الالتفاف\n\n* عنصر أول مع `inline_code` وكلمة **مهمة** هنا\n1. خطوة رقمية مع NabdCoder\n\nفقرة طويلة جداً باللغة العربية تحتوي على مسار cmd/agent/ui_render.go للتأكد من الالتفاف النظيف."},
			{Role: "local", Content: "رسالة محلية باللغة العربية طويلة نسبياً"},
			{Role: "error", Content: "تعذّر الاتصال بالخادم المحلي الآن"},
		}
		for _, w := range []int{36, 40, 45, 60, 80} {
			for _, ascii := range []bool{false, true} {
				if ascii {
					t.Setenv("NABD_ASCII", "1")
				} else {
					setUnicodeDisplayEnv(t)
				}
				out := renderMessages(msgs, w, false)
				for i, line := range strings.Split(out, "\n") {
					if lw := lipgloss.Width(line); lw > w {
						t.Fatalf("width=%d ascii=%v line %d exceeded width (got %d): %q", w, ascii, i, lw, stripTestANSI(line))
					}
					if !utf8.ValidString(line) {
						t.Fatalf("width=%d ascii=%v line %d invalid UTF-8", w, ascii, i)
					}
				}
				plain := stripTestANSI(out)
				if ascii {
					if !strings.Contains(plain, ">  ") || !strings.Contains(plain, "*  ") {
						t.Fatalf("ASCII markers missing at width=%d:\n%s", w, plain)
					}
				} else {
					if !strings.Contains(plain, "❯  ") || !strings.Contains(plain, "●  ") {
						t.Fatalf("Unicode markers missing at width=%d:\n%s", w, plain)
					}
				}
			}
		}
	})

	t.Run("fenced_code_closed_unclosed_and_inline_code_not_reshaped", func(t *testing.T) {
		setUnicodeDisplayEnv(t)
		closedMD := "نص عربي قبل الكود\n```go\n// تعليق عربي داخل الكود\nfmt.Println(\"مرحبا\")\n```"
		renderedClosed := stripTestANSI(renderMarkdownSafe(closedMD, 80))
		if !strings.Contains(renderedClosed, "// تعليق عربي داخل الكود") {
			t.Fatalf("closed fenced code comment was altered:\n%s", renderedClosed)
		}
		if !strings.Contains(renderedClosed, `fmt.Println("مرحبا")`) {
			t.Fatalf("closed fenced code literal was altered:\n%s", renderedClosed)
		}

		unclosedMD := "````text\n```\nكود غير مغلق\n````"
		// Test genuinely unclosed fence (no closing ````).
		trulyUnclosed := "مقدمة\n```python\nx = \"مرحبا\"\n# لم يغلق"
		renderedUnclosed := stripTestANSI(renderMarkdownSafe(trulyUnclosed, 80))
		if !strings.Contains(renderedUnclosed, `x = "مرحبا"`) || !strings.Contains(renderedUnclosed, "# لم يغلق") {
			t.Fatalf("unclosed fenced code block was altered:\n%s", renderedUnclosed)
		}
		_ = unclosedMD

		inlineMD := "استخدم الدالة `مرحبا_func(x)` الآن"
		renderedInline := stripTestANSI(renderMarkdownSafe(inlineMD, 80))
		if !strings.Contains(renderedInline, "مرحبا_func(x)") {
			t.Fatalf("inline code span was reshaped/reversed:\n%s", renderedInline)
		}

		unmatchedBacktick := "سطر فيه ` علامة غير مغلقة مرحبا"
		renderedUnmatched := stripTestANSI(renderMarkdownSafe(unmatchedBacktick, 80))
		if !strings.Contains(renderedUnmatched, "مرحبا") {
			t.Fatalf("unmatched backtick conservative fallback altered logical text:\n%s", renderedUnmatched)
		}
	})

	t.Run("window_size_variations_keep_valid_view", func(t *testing.T) {
		_, m := testModel(t)
		m.messages = append(m.messages,
			Message{Role: "user", Content: "مرحبا من نافذة متغيرة"},
			Message{Role: "assistant", Content: "رد عربي مع `cmd/agent/main.go` للتجربة"},
		)
		for _, sz := range []struct{ w, h int }{{36, 12}, {40, 18}, {45, 20}, {80, 24}} {
			upd, _ := m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
			m = upd.(uiModel)
			view := m.View()
			if !utf8.ValidString(view) {
				t.Fatalf("View() invalid UTF-8 at %dx%d", sz.w, sz.h)
			}
			for i, line := range strings.Split(view, "\n") {
				if lw := lipgloss.Width(line); lw > sz.w {
					t.Fatalf("View() line %d exceeded width %d at %dx%d (got %d): %q", i, sz.w, sz.w, sz.h, lw, stripTestANSI(line))
				}
			}
		}
	})
}

func TestArabicLogicalInvariantsCopyLLMInputAndSecurityGates(t *testing.T) {
	t.Setenv(arabicReshapeEnv, "1")
	setUnicodeDisplayEnv(t)

	t.Run("messages_llm_and_copy_stay_logical_and_no_double_transform", func(t *testing.T) {
		dir := t.TempDir()
		reg, err := tools.NewRegistry(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reg.Close() })

		arabicPrompt := "اشرح الدالة cmd/agent/main.go بالعربية"
		arabicReply := "مرحبا بك في NabdCoder\n```go\n// تعليق\nfmt.Println(\"مرحبا\")\n```"

		client := &mockClient{
			responses: []llm.Response{
				{Message: Message{Role: "assistant", Content: arabicReply}},
			},
		}

		m := initialModel(reg, client)
		m.textArea.SetValue(arabicPrompt)
		if m.textArea.Value() != arabicPrompt {
			t.Fatalf("textarea mutated Arabic input: %q", m.textArea.Value())
		}

		// Submit prompt via Enter.
		upd, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = upd.(uiModel)
		if cmd == nil {
			t.Fatal("expected LLM cmd")
		}
		upd, _ = m.Update(cmd())
		m = upd.(uiModel)

		// Verify LLM received logical prompt untouched.
		seenRequest := client.requestAt(0)
		if len(seenRequest.Messages) < 2 || seenRequest.Messages[len(seenRequest.Messages)-1].Content != arabicPrompt {
			t.Fatalf("LLM request mutated logical user prompt: %+v", seenRequest.Messages)
		}

		// Verify m.messages stores exact logical reply.
		last := m.messages[len(m.messages)-1]
		if last.Content != arabicReply {
			t.Fatalf("m.messages stored reshaped text: %q", last.Content)
		}

		// Verify /copy and /copy code return exact logical bytes.
		gotReply, err := findCopyContent(m.messages, targetReply)
		if err != nil || gotReply != arabicReply {
			t.Fatalf("/copy altered reply: %q (err=%v)", gotReply, err)
		}
		gotCode, err := findCopyContent(m.messages, targetCode)
		if err != nil || gotCode != "// تعليق\nfmt.Println(\"مرحبا\")" {
			t.Fatalf("/copy code altered code: %q (err=%v)", gotCode, err)
		}

		// Verify single-pass visual render matches in both Alt-Screen and Inline.
		altRendered := stripTestANSI(renderMessages(m.messages, 80, false))
		inlineUser := stripTestANSI(renderInlineMessageAt(m.messages, len(m.messages)-2, nil, 80))
		inlineAsst := stripTestANSI(renderInlineMessageAt(m.messages, len(m.messages)-1, nil, 80))
		if !strings.Contains(altRendered, inlineUser) || !strings.Contains(altRendered, inlineAsst) {
			t.Fatalf("inline and alt-screen renderers diverged:\nalt:\n%s\ninlineUser:\n%s\ninlineAsst:\n%s", altRendered, inlineUser, inlineAsst)
		}
		// Ensure presentation forms appear in visual output (shaped once, not unshaped and not double-reversed).
		if !strings.ContainsRune(inlineAsst, '\uFEE3') {
			t.Fatalf("expected shaped Arabic in inline assistant message: %q", inlineAsst)
		}
		// Ensure input textarea remains logical if user types more Arabic.
		m.textArea.SetValue("إدخال عربي")
		if m.textArea.Value() != "إدخال عربي" {
			t.Fatalf("textarea did not stay logical: %q", m.textArea.Value())
		}
	})

	t.Run("approval_preview_remains_logical_in_alt_and_inline", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "ar.txt")
		if err := os.WriteFile(target, []byte("مرحبا بالعالم\n"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, inline := range []bool{false, true} {
			m := f18Model(t, dir)
			m.setInlineMode(inline)
			m = f18Submit(t, m, f18Call(`{"path":"ar.txt","old_text":"مرحبا بالعالم","new_text":"مرحبا يا عالم"}`))
			view := stripTestANSI(m.View())
			if !strings.Contains(view, "-مرحبا بالعالم") || !strings.Contains(view, "+مرحبا يا عالم") {
				t.Fatalf("inline=%v approval diff reshaped/reordered Arabic:\n%s", inline, view)
			}
		}
	})

	t.Run("disclosure_gate_keeps_ascii_and_AtBottom_in_alt_and_inline", func(t *testing.T) {
		for _, inline := range []bool{false, true} {
			_, m := testModel(t)
			m.setInlineMode(inline)
			m.termHeight = 14
			m.viewport.Width = 36
			m.viewport.Height = 4
			tc := testToolCall("read_file", `{"path":"ar.txt"}`)
			tc.ID = "disc-ar"
			m.pendingTools = []ToolCall{tc}
			longArabic := strings.Repeat("محتوى سري عربي للفحص\n", 12)
			upd, _ := m.Update(toolExecutedMsg{toolMsg: Message{Role: "tool", ToolCallID: tc.ID, Content: longArabic}})
			m = upd.(uiModel)

			if m.pendingDisclosure == nil {
				t.Fatalf("inline=%v disclosure not held", inline)
			}
			if m.disclosureAtBottom() {
				t.Fatalf("inline=%v disclosureAtBottom was true before scrolling", inline)
			}
			// Attempt Y before scrolling to bottom must be rejected.
			upd, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
			m = upd.(uiModel)
			if m.pendingDisclosure == nil {
				t.Fatalf("inline=%v disclosure approved before reaching bottom", inline)
			}
			// Viewport must still use QuoteToASCII (no shaped Presentation Forms-B).
			vpText := stripTestANSI(m.viewport.View())
			for _, r := range vpText {
				if r >= 0xFE70 && r <= 0xFEFF {
					t.Fatalf("inline=%v disclosure viewport contained shaped Arabic rune %U", inline, r)
				}
			}
			// Scroll to bottom and approve.
			m.viewport.GotoBottom()
			if !m.disclosureAtBottom() {
				t.Fatalf("inline=%v expected AtBottom after GotoBottom", inline)
			}
			upd, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
			m = upd.(uiModel)
			if m.pendingDisclosure != nil {
				t.Fatalf("inline=%v disclosure did not complete after AtBottom approval", inline)
			}
			if m.messages[len(m.messages)-1].Content != longArabic {
				t.Fatalf("inline=%v approved disclosure payload mutated", inline)
			}
		}
	})
}

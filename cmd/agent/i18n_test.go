package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/amiraq1/nabd/internal/llm"
	"github.com/amiraq1/nabd/internal/memory"
	"github.com/amiraq1/nabd/internal/tools"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func hasArabicPresentationForms(s string) bool {
	for _, r := range s {
		if (r >= 0xFB50 && r <= 0xFDFF) || (r >= 0xFE70 && r <= 0xFEFF) {
			return true
		}
	}
	return false
}

var fmtVerbRegex = regexp.MustCompile(`%(?:\.\d+)?[sdvfq%]`)

func extractFmtVerbs(s string) []string {
	raw := fmtVerbRegex.FindAllString(s, -1)
	var out []string
	for _, v := range raw {
		if v == "%%" {
			continue
		}
		out = append(out, v)
	}
	return out
}

func assertLinesWithinWidth(t *testing.T, label string, s string, width int) {
	t.Helper()
	if !utf8.ValidString(s) {
		t.Fatalf("%s returned invalid UTF-8", label)
	}
	for i, line := range strings.Split(s, "\n") {
		if lw := lipgloss.Width(line); lw > width {
			t.Fatalf("%s line %d exceeded width %d (got %d): %q", label, i, width, lw, stripTestANSI(line))
		}
	}
}

func TestResolveUILangPrecedenceAndFallback(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
		want uiLang
	}{
		{
			name: "unset_defaults_to_en",
			args: nil,
			env:  map[string]string{},
			want: langEN,
		},
		{
			name: "termux_env_without_lang_still_defaults_to_en",
			args: nil,
			env: map[string]string{
				"TERMUX_VERSION": "0.118.0",
				"PREFIX":         "/data/data/com.termux/files/usr",
			},
			want: langEN,
		},
		{
			name: "env_ar_enables_arabic",
			args: nil,
			env:  map[string]string{uiLangEnv: "ar"},
			want: langAR,
		},
		{
			name: "env_ar_case_and_whitespace_normalized",
			args: nil,
			env:  map[string]string{uiLangEnv: "  AR  "},
			want: langAR,
		},
		{
			name: "env_en_selects_english",
			args: nil,
			env:  map[string]string{uiLangEnv: "EN"},
			want: langEN,
		},
		{
			name: "flag_space_ar_overrides_env_en",
			args: []string{"--inline", "--lang", "ar"},
			env:  map[string]string{uiLangEnv: "en"},
			want: langAR,
		},
		{
			name: "flag_equals_ar_overrides_env_en",
			args: []string{"--lang=ar"},
			env:  map[string]string{uiLangEnv: "en"},
			want: langAR,
		},
		{
			name: "flag_en_overrides_env_ar",
			args: []string{"--lang", "en"},
			env:  map[string]string{uiLangEnv: "ar"},
			want: langEN,
		},
		{
			name: "flag_equals_en_overrides_env_ar",
			args: []string{"--lang=en"},
			env:  map[string]string{uiLangEnv: "ar"},
			want: langEN,
		},
		{
			name: "last_valid_flag_wins",
			args: []string{"--lang", "ar", "--lang=en"},
			env:  map[string]string{},
			want: langEN,
		},
		{
			name: "double_dash_stops_flag_scanning",
			args: []string{"--lang=ar", "--", "--lang=en"},
			env:  map[string]string{},
			want: langAR,
		},
		{
			name: "invalid_env_falls_back_to_en",
			args: nil,
			env:  map[string]string{uiLangEnv: "fr"},
			want: langEN,
		},
		{
			name: "empty_env_falls_back_to_en",
			args: nil,
			env:  map[string]string{uiLangEnv: "   "},
			want: langEN,
		},
		{
			name: "invalid_flag_space_safely_falls_back_to_en",
			args: []string{"--lang", "arabic"},
			env:  map[string]string{uiLangEnv: "ar"},
			want: langEN,
		},
		{
			name: "invalid_flag_equals_safely_falls_back_to_en",
			args: []string{"--lang=de"},
			env:  map[string]string{uiLangEnv: "ar"},
			want: langEN,
		},
		{
			name: "trailing_flag_without_value_does_not_panic_and_falls_back_to_en",
			args: []string{"--inline", "--lang"},
			env:  map[string]string{uiLangEnv: "ar"},
			want: langEN,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveUILang(tc.args, func(k string) string { return tc.env[k] })
			if got != tc.want {
				t.Fatalf("resolveUILang(%v, %v) = %q, want %q", tc.args, tc.env, got, tc.want)
			}
		})
	}

	if got := resolveUILang(nil, nil); got != langEN {
		t.Fatalf("resolveUILang(nil, nil) = %q, want %q", got, langEN)
	}

	// Ensure existing CLI flags/options keep working alongside --lang ar.
	opts := programOptionsWithArgs([]string{"--inline", "--lang=ar"}, os.Stdout, func(string) string { return "" })
	if len(opts) != 1 {
		t.Fatalf("expected inline programOptions count 1 when --lang=ar passed, got %d", len(opts))
	}
}

func TestI18nCatalogCompleteness(t *testing.T) {
	enMap := uiCatalog[langEN]
	arMap := uiCatalog[langAR]
	if len(enMap) == 0 || len(arMap) == 0 {
		t.Fatal("uiCatalog must contain non-empty en and ar tables")
	}

	for key, enVal := range enMap {
		arVal, ok := arMap[key]
		if !ok {
			t.Fatalf("missing Arabic translation for key %q", key)
		}
		if strings.TrimSpace(enVal) == "" {
			t.Fatalf("empty English value for key %q", key)
		}
		if strings.TrimSpace(arVal) == "" {
			t.Fatalf("empty Arabic value for key %q", key)
		}
		if !utf8.ValidString(enVal) || !utf8.ValidString(arVal) {
			t.Fatalf("invalid UTF-8 for key %q", key)
		}
		if hasArabicPresentationForms(arVal) {
			t.Fatalf("Arabic catalog value for %q must remain logical (no pre-shaped Forms-A/B): %q", key, arVal)
		}
		enVerbs := extractFmtVerbs(enVal)
		arVerbs := extractFmtVerbs(arVal)
		if !reflect.DeepEqual(enVerbs, arVerbs) {
			t.Fatalf("format verb mismatch for key %q: en=%v ar=%v", key, enVerbs, arVerbs)
		}
	}
	for key := range arMap {
		if _, ok := enMap[key]; !ok {
			t.Fatalf("Arabic catalog has extra key %q missing from English catalog", key)
		}
	}

	// Verify every built-in slash command has an Arabic description while keeping command Name English.
	for _, cmd := range slashCommands {
		if cmd.Name == "" || needsArabicDisplay(cmd.Name) {
			t.Fatalf("slash command name must remain ASCII English: %q", cmd.Name)
		}
		arDesc := slashCommandDescription(cmd, langAR)
		if strings.TrimSpace(arDesc) == "" || arDesc == cmd.Description {
			t.Fatalf("expected localized Arabic description for /%s, got %q", cmd.Name, arDesc)
		}
		if hasArabicPresentationForms(arDesc) {
			t.Fatalf("slash description for /%s must remain logical UTF-8: %q", cmd.Name, arDesc)
		}
	}
}

func TestArabicComposerPlaceholderAndInputIntegrity(t *testing.T) {
	dir := t.TempDir()
	reg, err := tools.NewRegistry(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	widths := []int{36, 40, 45, 60, 80}
	for _, reshape := range []string{"1", "0"} {
		for _, inline := range []bool{false, true} {
			for _, mode := range []string{"unicode", "no_color", "ascii"} {
				name := fmt.Sprintf("reshape=%s/inline=%v/mode=%s", reshape, inline, mode)
				t.Run(name, func(t *testing.T) {
					t.Setenv(arabicReshapeEnv, reshape)
					switch mode {
					case "unicode":
						setUnicodeDisplayEnv(t)
						t.Setenv("NO_COLOR", "")
					case "no_color":
						setUnicodeDisplayEnv(t)
						t.Setenv("NO_COLOR", "1")
					case "ascii":
						t.Setenv("NABD_ASCII", "1")
						t.Setenv("NO_COLOR", "")
					}

					m := initialModelWithLang(reg, &mockClient{}, langAR)
					m.setInlineMode(inline)

					if m.textArea.Placeholder != "" || m.textInput.Placeholder != "" {
						t.Fatalf("bubbles placeholders must stay empty in langAR to avoid byte slicing bug, got ta=%q ti=%q",
							m.textArea.Placeholder, m.textInput.Placeholder)
					}

					for _, w := range widths {
						upd, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 18})
						m = upd.(uiModel)
						view := m.View()
						assertLinesWithinWidth(t, fmt.Sprintf("empty_placeholder_w%d", w), view, w)
						if mode == "no_color" && strings.ContainsRune(view, 0x1b) {
							t.Fatalf("NO_COLOR leaked ANSI escape in placeholder view at width %d: %q", w, view)
						}
						plain := stripTestANSI(view)
						if strings.ContainsRune(plain, utf8.RuneError) {
							t.Fatalf("placeholder view contained RuneError at width %d: %q", w, plain)
						}
						if !strings.Contains(plain, "NabdCoder") {
							t.Fatalf("expected Arabic placeholder mentioning NabdCoder at width %d:\n%s", w, plain)
						}
						if reshape == "1" {
							if !hasArabicPresentationForms(plain) {
								t.Fatalf("expected shaped Arabic placeholder when reshape=1 at width %d:\n%s", w, plain)
							}
						} else {
							if hasArabicPresentationForms(plain) {
								t.Fatalf("unexpected Presentation Forms when reshape=0 at width %d:\n%s", w, plain)
							}
							if !strings.Contains(plain, "اكتب") {
								t.Fatalf("expected logical Arabic placeholder when reshape=0 at width %d:\n%s", w, plain)
							}
						}
						if m.textArea.Value() != "" {
							t.Fatalf("placeholder leaked into textArea.Value(): %q", m.textArea.Value())
						}
					}

					// User typing real Arabic text overrides placeholder and preserves exact logical input & cursor.
					userText := "مرحباً ١٢٣\nسطر ثاني"
					m.textArea.SetValue(userText)
					m.textArea.CursorEnd()
					upd, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 18})
					m = upd.(uiModel)
					typedView := m.View()
					assertLinesWithinWidth(t, "typed_input_w40", typedView, 40)
					if m.textArea.Value() != userText {
						t.Fatalf("user input mutated: got %q, want %q", m.textArea.Value(), userText)
					}
					if m.textArea.Line() != 1 {
						t.Fatalf("expected cursor on line 1, got %d", m.textArea.Line())
					}
					if strings.Contains(stripTestANSI(typedView), "اكتب رسالة") {
						t.Fatalf("placeholder stayed visible while user text was entered:\n%s", stripTestANSI(typedView))
					}

					// Clearing input cleanly restores the Arabic placeholder without errors.
					m.clearInput()
					clearedView := stripTestANSI(m.View())
					if m.textArea.Value() != "" || !strings.Contains(clearedView, "NabdCoder") {
						t.Fatalf("clearing input did not restore Arabic placeholder:\n%s", clearedView)
					}

					// Backward compatibility: textInput fallback still works if populated.
					m.textInput.SetValue("status")
					tiView := stripTestANSI(m.View())
					if !strings.Contains(tiView, "status") {
						t.Fatalf("expected textInput fallback to show typed value, got:\n%s", tiView)
					}
				})
			}
		}
	}
}

func TestArabicUIRenderingModesWidthsAndReshape(t *testing.T) {
	widths := []int{36, 40, 45, 60, 80}

	for _, reshape := range []string{"1", "0"} {
		for _, inline := range []bool{false, true} {
			for _, mode := range []string{"unicode", "no_color", "ascii"} {
				name := fmt.Sprintf("reshape=%s/inline=%v/mode=%s", reshape, inline, mode)
				t.Run(name, func(t *testing.T) {
					t.Setenv(arabicReshapeEnv, reshape)
					switch mode {
					case "unicode":
						setUnicodeDisplayEnv(t)
						t.Setenv("NO_COLOR", "")
					case "no_color":
						setUnicodeDisplayEnv(t)
						t.Setenv("NO_COLOR", "1")
					case "ascii":
						t.Setenv("NABD_ASCII", "1")
						t.Setenv("NO_COLOR", "")
					}

					dir := t.TempDir()
					reg, err := tools.NewRegistry(dir, nil)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = reg.Close() })

					for _, proven := range []bool{false, true} {
						m := initialModelWithLang(reg, &mockClient{}, langAR)
						m.sandboxProven = proven
						m.modelName = "نموذج-عربي"
						m.workspace = "/home/مجلد_نبض"
						m.lastTurnDuration = 4 * time.Second
						m.hasLastTurnDuration = true
						m.setInlineMode(inline)

						for _, w := range widths {
							upd, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 18})
							m = upd.(uiModel)

							// 1. Welcome / Inline compact banner preserves logical modelName & workspace.
							var welcome string
							if inline {
								welcome = renderInlineWelcomeBanner(&m, w)
							} else {
								welcome = renderWelcomeScreen(&m, w, 18)
							}
							assertLinesWithinWidth(t, fmt.Sprintf("welcome_proven=%v_w%d", proven, w), welcome, w)
							if mode == "no_color" && strings.ContainsRune(welcome, 0x1b) {
								t.Fatalf("NO_COLOR leaked ANSI in welcome at width %d", w)
							}
							plainWelcome := stripTestANSI(welcome)
							if !strings.Contains(plainWelcome, "نموذج-عربي") {
								t.Fatalf("welcome altered logical modelName at width %d:\n%s", w, plainWelcome)
							}
							if w >= 60 && !strings.Contains(plainWelcome, "مجلد_نبض") {
								t.Fatalf("welcome altered logical workspace at width %d:\n%s", w, plainWelcome)
							}
							if m.modelName != "نموذج-عربي" || m.workspace != "/home/مجلد_نبض" {
								t.Fatal("modelName or workspace mutated during render")
							}
							if reshape == "1" {
								if !hasArabicPresentationForms(plainWelcome) {
									t.Fatalf("expected shaped Arabic sandbox/hint in welcome when reshape=1:\n%s", plainWelcome)
								}
							} else {
								if hasArabicPresentationForms(plainWelcome) {
									t.Fatalf("unexpected Presentation Forms in welcome when reshape=0:\n%s", plainWelcome)
								}
								wantSB := "العزل: معطّل"
								if proven {
									wantSB = "العزل: مفعّل"
								}
								if !strings.Contains(plainWelcome, wantSB) {
									t.Fatalf("expected logical %q in welcome at width %d:\n%s", wantSB, w, plainWelcome)
								}
							}

							// 2. Header (Alt-Screen) & Footer (both modes).
							if !inline {
								hdr := renderHeader(&m, w)
								assertLinesWithinWidth(t, fmt.Sprintf("header_w%d", w), hdr, w)
								if mode == "no_color" && strings.ContainsRune(hdr, 0x1b) {
									t.Fatalf("NO_COLOR leaked ANSI in header at width %d", w)
								}
							}

							footer := renderFooter(&m, w)
							assertLinesWithinWidth(t, fmt.Sprintf("footer_idle_w%d", w), footer, w)
							if mode == "no_color" && strings.ContainsRune(footer, 0x1b) {
								t.Fatalf("NO_COLOR leaked ANSI in footer at width %d", w)
							}
							plainFooter := stripTestANSI(footer)
							if !strings.Contains(plainFooter, "4") || !strings.Contains(plainFooter, "/help") {
								t.Fatalf("footer missing timer or /help at width %d: %q", w, plainFooter)
							}
							if reshape == "1" {
								if !hasArabicPresentationForms(plainFooter) {
									t.Fatalf("expected shaped Arabic footer at width %d: %q", w, plainFooter)
								}
							} else {
								if hasArabicPresentationForms(plainFooter) {
									t.Fatalf("unexpected Presentation Forms in footer when reshape=0: %q", plainFooter)
								}
								if !strings.Contains(plainFooter, "جاهز") || !strings.Contains(plainFooter, "عمل لمدة 4ث") {
									t.Fatalf("expected logical Arabic idle+duration in footer at width %d: %q", w, plainFooter)
								}
							}

							// Busy & Error footer states.
							mBusy := m
							mBusy.busy = true
							mBusy.status = mBusy.t(msgStatusThinking)
							busyFooter := renderFooter(&mBusy, w)
							assertLinesWithinWidth(t, fmt.Sprintf("footer_busy_w%d", w), busyFooter, w)

							mErr := m
							mErr.status = mErr.t(msgStatusError)
							errFooter := renderFooter(&mErr, w)
							assertLinesWithinWidth(t, fmt.Sprintf("footer_err_w%d", w), errFooter, w)

							// 3. Slash palette at widths 36/40/45/60/80.
							mPal := m
							mPal.palette.updatePalette("/", false, false, false)
							pal := renderSlashPalette(&mPal.palette, w, mPal.maxPaletteRows())
							assertLinesWithinWidth(t, fmt.Sprintf("palette_w%d", w), pal, w)
							if mode == "no_color" && strings.ContainsRune(pal, 0x1b) {
								t.Fatalf("NO_COLOR leaked ANSI in slash palette at width %d: %q", w, pal)
							}
							plainPal := stripTestANSI(pal)
							if !strings.Contains(plainPal, "/status") || !strings.Contains(plainPal, "/tools") {
								t.Fatalf("slash palette missing English command names at width %d:\n%s", w, plainPal)
							}
							mPalH := m
							mPalH.palette.updatePalette("/h", false, false, false)
							plainPalH := stripTestANSI(renderSlashPalette(&mPalH.palette, w, mPalH.maxPaletteRows()))
							if !strings.Contains(plainPalH, "/help") {
								t.Fatalf("filtered slash palette missing /help at width %d:\n%s", w, plainPalH)
							}
							if w < 45 {
								if strings.Contains(plainPal, "عرض النموذج") || strings.Contains(plainPal, "\uFEE8\uFED4") {
									t.Fatalf("slash palette width %d (<45) should hide descriptions:\n%s", w, plainPal)
								}
							} else {
								if reshape == "0" && !strings.Contains(plainPal, "عرض") {
									t.Fatalf("slash palette width %d should include logical Arabic description:\n%s", w, plainPal)
								}
								if reshape == "1" && !hasArabicPresentationForms(plainPal) {
									t.Fatalf("slash palette width %d should shape Arabic descriptions:\n%s", w, plainPal)
								}
							}
							if mode == "ascii" {
								if strings.ContainsRune(plainPal, '─') || strings.ContainsRune(plainPal, '╭') || strings.ContainsRune(plainPal, '❯') || strings.ContainsRune(plainPal, '↑') {
									t.Fatalf("NABD_ASCII leaked non-ASCII chrome in slash palette:\n%s", plainPal)
								}
							}
						}
					}

					// 4. Local commands (/help, /status, /clear, /copy, /memory, /skills) keep logical m.messages and render cleanly.
					mCmd := initialModelWithLang(reg, &mockClient{}, langAR)
					mCmd.setInlineMode(inline)
					upd, _ := mCmd.Update(tea.WindowSizeMsg{Width: 40, Height: 18})
					mCmd = upd.(uiModel)

					for _, cmd := range []string{"/help", "/status", "/skills", "/memory", "/remember note: تذكر الاختبار", "/copy"} {
						next, _ := mCmd.executeLocalCommand(cmd)
						mCmd = next.(uiModel)
					}
					for idx, msg := range mCmd.messages {
						if hasArabicPresentationForms(msg.Content) {
							t.Fatalf("m.messages[%d] stored pre-shaped Presentation Forms (double-reshape risk): %q", idx, msg.Content)
						}
					}
					renderedStream := renderMessages(mCmd.messages, 40, false)
					assertLinesWithinWidth(t, "local_cmds_w40", renderedStream, 40)
					if mode == "no_color" && strings.ContainsRune(renderedStream, 0x1b) {
						t.Fatalf("NO_COLOR leaked ANSI in rendered local messages: %q", renderedStream)
					}
					plainStream := stripTestANSI(renderedStream)
					if reshape == "1" {
						if !hasArabicPresentationForms(plainStream) {
							t.Fatalf("expected shaped Arabic in rendered local command stream:\n%s", plainStream)
						}
					} else if hasArabicPresentationForms(plainStream) {
						t.Fatalf("unexpected Presentation Forms when reshape=0:\n%s", plainStream)
					}
					for _, cmdName := range []string{"/help", "/status", "/clear", "/remember"} {
						if !strings.Contains(plainStream, cmdName) {
							t.Fatalf("expected English command name %s in /help stream:\n%s", cmdName, plainStream)
						}
					}

					// /clear in inline mode queues shaped/logical inline divider without exceeding width.
					if inline {
						next, _ := mCmd.executeLocalCommand("/clear")
						mCmd = next.(uiModel)
						clearedDiv := renderInlineSessionClearedLang(40, langAR)
						assertLinesWithinWidth(t, "inline_clear_w40", clearedDiv, 40)
						plainCleared := stripTestANSI(clearedDiv)
						if reshape == "1" && !hasArabicPresentationForms(plainCleared) {
							t.Fatalf("expected shaped Arabic inline clear divider: %q", plainCleared)
						}
						if reshape == "0" && !strings.Contains(plainCleared, "تم مسح الجلسة") {
							t.Fatalf("expected logical Arabic inline clear divider: %q", plainCleared)
						}
						if mode == "ascii" && !strings.Contains(plainCleared, "---") {
							t.Fatalf("expected ASCII dashes in inline clear divider: %q", plainCleared)
						}
					}
				})
			}
		}
	}

	// Verify memory entry formatting & /copy logical preservation explicitly under langAR + reshape=1.
	t.Run("copy_and_memory_preserve_logical_bytes", func(t *testing.T) {
		t.Setenv(arabicReshapeEnv, "1")
		setUnicodeDisplayEnv(t)
		dir := t.TempDir()
		reg, err := tools.NewRegistry(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reg.Close() })

		m := initialModelWithLang(reg, &mockClient{}, langAR)
		logicalReply := "مرحبا بك في NabdCoder\n```go\nfmt.Println(\"مرحبا\")\n```"
		m.messages = append(m.messages, Message{Role: "assistant", Content: logicalReply})
		gotCopy, err := findCopyContent(m.messages, targetReply)
		if err != nil || gotCopy != logicalReply {
			t.Fatalf("findCopyContent altered logical bytes: %q (err=%v)", gotCopy, err)
		}

		// Populate one memory entry and verify /memory output is localized & logical in m.messages.
		if _, err := reg.RememberMemory(t.Context(), memory.SaveInput{Kind: "note", Title: "عنوان الذاكرة", Body: "محتوى منطقي"}); err != nil {
			t.Fatal(err)
		}
		next, _ := m.executeLocalCommand("/memory")
		m = next.(uiModel)
		last := m.messages[len(m.messages)-1]
		if hasArabicPresentationForms(last.Content) {
			t.Fatalf("/memory stored pre-shaped Presentation Forms: %q", last.Content)
		}
		if !strings.Contains(last.Content, "ذكريات مساحة العمل") {
			t.Fatalf("expected localized /memory header, got: %q", last.Content)
		}
	})
}

func TestArabicUISecurityInvariantsUnchanged(t *testing.T) {
	for _, reshape := range []string{"1", "0"} {
		for _, inline := range []bool{false, true} {
			t.Run(fmt.Sprintf("reshape=%s/inline=%v", reshape, inline), func(t *testing.T) {
				t.Setenv(arabicReshapeEnv, reshape)
				setUnicodeDisplayEnv(t)
				t.Setenv("NO_COLOR", "")

				dir := t.TempDir()
				target := filepath.Join(dir, "ar.txt")
				if err := os.WriteFile(target, []byte("مرحبا بالعالم\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				reg, err := tools.NewRegistry(dir, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = reg.Close() })

				client := &mockClient{
					responses: []llm.Response{
						{Message: Message{Role: "assistant", Content: "رد منطقي"}},
					},
				}

				m := initialModelWithLang(reg, client, langAR)
				m.setInlineMode(inline)

				// 1. baseSystemPrompt untouched at init, across LLM request, and after /clear.
				if len(m.messages) == 0 || m.messages[0].Role != "system" || m.messages[0].Content != baseSystemPrompt {
					t.Fatalf("langAR altered baseSystemPrompt at init: %+v", m.messages)
				}
				arabicPrompt := "اشرح هذا الملف بالعربية"
				m.textArea.SetValue(arabicPrompt)
				upd, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
				m = upd.(uiModel)
				if cmd == nil {
					t.Fatal("expected LLM cmd")
				}
				// Execute only non-inline command or run Batch/Sequence leaf via client directly if inline printed.
				if !inline {
					upd, _ = m.Update(cmd())
					m = upd.(uiModel)
					req := client.requestAt(0)
					if len(req.Messages) < 2 || req.Messages[0].Content != baseSystemPrompt || req.Messages[len(req.Messages)-1].Content != arabicPrompt {
						t.Fatalf("LLM request mutated baseSystemPrompt or logical prompt: %+v", req.Messages)
					}
				}
				nextCleared, _ := m.executeLocalCommand("/clear")
				m = nextCleared.(uiModel)
				if len(m.messages) == 0 || m.messages[0].Role != "system" || m.messages[0].Content != baseSystemPrompt {
					t.Fatalf("/clear in langAR altered baseSystemPrompt: %+v", m.messages)
				}

				// 2. pendingDisclosure security gate: QuoteToASCII, [END], AtBottom(), scroll, resize, language switch, and advisory warning.
				mDisc := initialModelWithLang(reg, &mockClient{}, langAR)
				mDisc.setInlineMode(inline)
				upd, _ = mDisc.Update(tea.WindowSizeMsg{Width: 36, Height: 14})
				mDisc = upd.(uiModel)

				tc := testToolCall("read_file", `{"path":"ar.txt"}`)
				tc.ID = "disc-ar-1"
				mDisc.pendingTools = []ToolCall{tc}
				secretPayload := "API_KEY=sk-1234567890abcdef1234567890abcdef\n" + strings.Repeat("محتوى طويل للفحص الأمني\n", 14)
				upd, _ = mDisc.Update(toolExecutedMsg{toolMsg: Message{Role: "tool", ToolCallID: tc.ID, Content: secretPayload}})
				mDisc = upd.(uiModel)

				if mDisc.pendingDisclosure == nil {
					t.Fatal("expected pendingDisclosure to be held")
				}
				if mDisc.disclosureAtBottom() {
					t.Fatal("long disclosure must not start AtBottom")
				}
				// Attempting Y before scrolling to bottom must be rejected.
				upd, _ = mDisc.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
				mDisc = upd.(uiModel)
				if mDisc.pendingDisclosure == nil {
					t.Fatal("disclosure approved before reaching bottom")
				}
				if mDisc.status != tr(langAR, msgStatusScrollToEndBeforeY) {
					t.Fatalf("expected Arabic scroll reminder status, got %q", mDisc.status)
				}

				// Viewport must keep QuoteToASCII and [END] without Arabic Presentation Forms.
				vpPlain := stripTestANSI(mDisc.viewport.View())
				if hasArabicPresentationForms(vpPlain) {
					t.Fatalf("disclosure viewport contained shaped Arabic Presentation Forms: %q", vpPlain)
				}

				// A second toolExecutedMsg while pendingDisclosure != nil must be ignored.
				upd, _ = mDisc.Update(toolExecutedMsg{toolMsg: Message{Role: "tool", ToolCallID: "other", Content: "short"}})
				mDisc = upd.(uiModel)
				if mDisc.pendingDisclosure.Content != secretPayload {
					t.Fatal("pendingDisclosure payload replaced while gate active")
				}

				// Scroll to bottom and verify syncDisclosureAfterScroll clears reminder WITHOUT approving.
				for !mDisc.disclosureAtBottom() {
					upd, _ = mDisc.Update(tea.KeyMsg{Type: tea.KeyPgDown})
					mDisc = upd.(uiModel)
				}
				if mDisc.pendingDisclosure == nil {
					t.Fatal("scrolling to bottom must never auto-approve disclosure")
				}
				if mDisc.status != tr(langAR, msgStatusReviewDisclosure) {
					t.Fatalf("syncDisclosureAfterScroll did not clear reminder after AtBottom: %q", mDisc.status)
				}
				// Check full disclosure view at width 36 keeps advisory warning, [Y/N], and AtBottom footer.
				discView := mDisc.View()
				assertLinesWithinWidth(t, "disclosure_w36", discView, 36)
				flatDisc := strings.ReplaceAll(stripTestANSI(discView), "\n", " ")
				if !strings.Contains(flatDisc, "[Y/N]") || !strings.Contains(flatDisc, "✓") {
					t.Fatalf("disclosure view at width 36 lost [Y/N] or checkmark:\n%s", stripTestANSI(discView))
				}

				// Resize resets disclosure back to top (stale AtBottom cannot authorize!).
				upd, _ = mDisc.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
				mDisc = upd.(uiModel)
				if mDisc.disclosureAtBottom() {
					t.Fatal("resize must reset disclosure review to top")
				}
				upd, _ = mDisc.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
				mDisc = upd.(uiModel)
				if mDisc.pendingDisclosure == nil {
					t.Fatal("disclosure approved after resize reset without re-scrolling")
				}
				// Switching language while gated also resets to top and never approves.
				for !mDisc.disclosureAtBottom() {
					upd, _ = mDisc.Update(tea.KeyMsg{Type: tea.KeyPgDown})
					mDisc = upd.(uiModel)
				}
				mDisc.setLang(langEN)
				if mDisc.pendingDisclosure == nil || mDisc.disclosureAtBottom() {
					t.Fatal("language switch during disclosure must reset review to top and never approve")
				}
				mDisc.setLang(langAR)

				// Now scroll to bottom and approve with Y -> exact bytes enter m.messages.
				for !mDisc.disclosureAtBottom() {
					upd, _ = mDisc.Update(tea.KeyMsg{Type: tea.KeyPgDown})
					mDisc = upd.(uiModel)
				}
				upd, _ = mDisc.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
				mDisc = upd.(uiModel)
				if mDisc.pendingDisclosure != nil {
					t.Fatal("disclosure did not complete after AtBottom approval")
				}
				if got := mDisc.messages[len(mDisc.messages)-1].Content; got != secretPayload {
					t.Fatalf("approved disclosure payload mutated: got %q", got)
				}

				// Short disclosure (fits without scrolling) renders [END] and requires explicit Y/N.
				mShort := initialModelWithLang(reg, &mockClient{}, langAR)
				mShort.setInlineMode(inline)
				upd, _ = mShort.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
				mShort = upd.(uiModel)
				mShort.pendingTools = []ToolCall{testToolCall("read_file", `{"path":"ar.txt"}`)}
				upd, _ = mShort.Update(toolExecutedMsg{toolMsg: Message{Role: "tool", ToolCallID: "s1", Content: "ok"}})
				mShort = upd.(uiModel)
				if mShort.pendingDisclosure == nil || !strings.Contains(stripTestANSI(mShort.viewport.View()), "[END]") {
					t.Fatal("short disclosure missing gate or [END]")
				}

				// 3. awaitingApproval gate: keeps tool name, paths, diff, sha256, and [Y/N] untouched.
				mApp := initialModelWithLang(reg, &mockClient{}, langAR)
				mApp.setInlineMode(inline)
				upd, _ = mApp.Update(tea.WindowSizeMsg{Width: 45, Height: 28})
				mApp = upd.(uiModel)
				editCall := testToolCall("edit_file", `{"path":"ar.txt","old_text":"مرحبا بالعالم","new_text":"مرحبا يا عالم"}`)
				editCall.ID = "app-ar-1"
				preview, pErr := prepareApprovalPreview(reg, editCall)
				if pErr != nil {
					t.Fatalf("prepareApprovalPreview: %v", pErr)
				}
				mApp.pendingTools = []ToolCall{editCall}
				mApp.awaitingApproval = true
				mApp.approval = preview
				mApp.status = mApp.t(msgStatusApprovalRequired)

				assertLinesWithinWidth(t, "approval_prompt_w45", mApp.renderApprovalPrompt(editCall.Function.Name, 45), 45)
				assertLinesWithinWidth(t, "approval_footer_w45", renderFooter(&mApp, 45), 45)
				appView := mApp.View()
				if inline {
					assertLinesWithinWidth(t, "approval_inline_w45", appView, 45)
				}
				plainApp := stripTestANSI(appView)
				for _, mustKeep := range []string{
					"edit_file",
					"[Y/N]",
					"path: ar.txt",
					"base sha256:",
					"- مرحبا بالعالم",
					"+ مرحبا يا عالم",
				} {
					if !strings.Contains(plainApp, mustKeep) {
						t.Fatalf("approval view lost required security element %q:\n%s", mustKeep, plainApp)
					}
				}
				// Inline overflow prints full preview into scrollback and shows Arabic overflow notice within width.
				if inline {
					mOver := mApp
					mOver.termHeight = 12
					mOver.queueInlineApprovalOverflowPreview(editCall)
					overView := mOver.View()
					assertLinesWithinWidth(t, "approval_overflow_w45", overView, 45)
					if len(mOver.pendingInlinePrints) == 0 || !strings.Contains(stripTestANSI(mOver.pendingInlinePrints[0]), "base sha256:") {
						t.Fatalf("expected full preview queued in pendingInlinePrints on overflow, got: %v", mOver.pendingInlinePrints)
					}
				}
				// N rejects safely.
				upd, _ = mApp.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
				mApp = upd.(uiModel)
				if mApp.awaitingApproval {
					t.Fatal("expected awaitingApproval cleared after N")
				}
				lastTool := mApp.messages[len(mApp.messages)-1]
				if lastTool.Role != "tool" || !strings.Contains(lastTool.Content, "Rejected by user.") {
					t.Fatalf("expected standard tool rejection record, got %+v", lastTool)
				}
			})
		}
	}
}

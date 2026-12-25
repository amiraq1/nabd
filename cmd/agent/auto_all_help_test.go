package main

import (
	"strings"
	"testing"
)

func TestAutoAllHelpMentionsBrowserStartAndProtectedTools(t *testing.T) {
	// These are the manual-approval tools that bypass neither /auto all nor the
	// other auto-approval modes (see manuallyApprovedTools in internal/tools).
	wantTools := []string{"go_verify", "mcp_call", "web_search", "web_fetch", "memory_save", "browser_start"}
	for _, lang := range []uiLang{langEN, langAR} {
		text := tr(lang, msgHelpAutoAllDesc)
		for _, name := range wantTools {
			if !strings.Contains(text, name) {
				t.Errorf("msgHelpAutoAllDesc for lang %q missing manual-approval tool %q: %s", lang, name, text)
			}
		}
	}
}

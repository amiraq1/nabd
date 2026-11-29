package tools

import (
	"bytes"
	"encoding/json"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupSafePathFuzzWorkspace(tb testing.TB) (string, *Registry, string) {
	tb.Helper()
	dir := tb.TempDir()
	outside := tb.TempDir()

	mustCreate := func(rel, content string) {
		tb.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			tb.Fatal(err)
		}
	}

	mustCreate("main.go", "package main\nfunc main() {}\n")
	mustCreate("sub/file.txt", "hello\n")
	mustCreate(".env.example", "KEY=example\n")
	mustCreate("id_rsa.pub", "ssh-ed25519 AAAA\n")
	mustCreate(".git/config", "[core]\n")
	mustCreate(".nabd/secret.txt", "SECRET\n")
	mustCreate(".env", "SECRET=1\n")
	mustCreate(".env.local", "SECRET=2\n")
	mustCreate("id_ed25519", "PRIVATE\n")
	mustCreate("server.pem", "CERT\n")
	if err := os.MkdirAll(filepath.Join(dir, "sub", ".env.example"), 0o755); err != nil {
		tb.Fatal(err)
	}

	outsideSecret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("OUTSIDE-SECRET"), 0o600); err != nil {
		tb.Fatal(err)
	}
	_ = os.Symlink(outsideSecret, filepath.Join(dir, "escape_link"))
	_ = os.Symlink(outside, filepath.Join(dir, "dir_escape_link"))
	_ = os.Symlink(filepath.Join(dir, ".env"), filepath.Join(dir, "sens_link"))
	_ = os.Symlink(filepath.Join(outside, "missing_target.txt"), filepath.Join(dir, "dangling_link"))

	reg, err := NewRegistry(dir)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = reg.Close() })
	return dir, reg, outsideSecret
}

func independentlySensitiveRel(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i, part := range parts {
		lower := strings.ToLower(part)
		if lower == ".nabd" || lower == ".git" {
			return true
		}
		if strings.HasPrefix(lower, ".env") {
			isTemplate := lower == ".env.example" || lower == ".env.sample" ||
				lower == ".env.template" || lower == ".env.dist"
			if i != len(parts)-1 || !isTemplate {
				return true
			}
		}
	}
	base := strings.ToLower(parts[len(parts)-1])
	if strings.HasPrefix(base, ".nabd-tmp-") {
		return true
	}
	if strings.HasPrefix(base, "id_") && !strings.HasSuffix(base, ".pub") {
		return true
	}
	switch strings.ToLower(filepath.Ext(base)) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore":
		return true
	}
	return false
}

func FuzzResolveSafePath(f *testing.F) {
	dir, reg, _ := setupSafePathFuzzWorkspace(f)

	seeds := []string{
		"",
		"   ",
		".",
		"main.go",
		"./main.go",
		"sub/file.txt",
		"sub/../main.go",
		"..",
		"../secret.txt",
		"sub/../../secret.txt",
		"/etc/passwd",
		`C:\Windows\System32\drivers\etc\hosts`,
		`\\server\share\file.txt`,
		"C:relative.txt",
		".git",
		".git/config",
		".GIT/HEAD",
		".nabd",
		".nabd/audit.log",
		".nabd-tmp-deadbeef",
		".env",
		".env.local",
		".env.example",
		".env.sample",
		".env.template",
		".env.dist",
		"sub/.env.example",
		"id_ed25519",
		"id_",
		"id_rsa.pub",
		"cert.pem",
		"priv.KEY",
		"bundle.p12",
		"bundle.pfx",
		"app.jks",
		"app.keystore",
		"a\x00b.txt",
		"\x00",
		"a/b/",
		"a//b",
		`foo\bar`,
		"ملف/تجربة.txt",
		"sub/\u202Etxt",
		"escape_link",
		"dir_escape_link/secret.txt",
		"sens_link",
		"dangling_link",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	// Compare against a canonical workspace root. On Windows the workspace can
	// sit under an 8.3 short path (%TEMP% reported as C:\Users\RUNNER~1\...)
	// while EvalSymlinks returns the long form, and Rel would then report every
	// resolved path as outside the workspace.
	canonicalDir := dir
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		canonicalDir = resolved
	}

	f.Fuzz(func(t *testing.T, relPath string) {
		if len(relPath) > 4096 {
			return
		}
		got, err := reg.resolveSafePath(relPath)
		if err != nil {
			return
		}
		if got == "" {
			t.Fatalf("resolveSafePath(%q) returned empty path without error", relPath)
		}
		if strings.ContainsRune(got, 0) {
			t.Fatalf("resolveSafePath(%q) returned NUL byte in %q", relPath, got)
		}
		if got != filepath.Clean(got) {
			t.Fatalf("resolveSafePath(%q) = %q is not filepath.Clean", relPath, got)
		}
		if filepath.IsAbs(got) || filepath.VolumeName(got) != "" {
			t.Fatalf("resolveSafePath(%q) = %q is absolute or has volume", relPath, got)
		}
		if got == ".." || strings.HasPrefix(got, ".."+string(filepath.Separator)) {
			t.Fatalf("resolveSafePath(%q) = %q escapes workspace", relPath, got)
		}
		if independentlySensitiveRel(got) {
			t.Fatalf("resolveSafePath(%q) = %q violated sensitive-path policy", relPath, got)
		}
		abs := filepath.Join(dir, got)
		if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
			relResolved, relErr := filepath.Rel(canonicalDir, resolved)
			if relErr != nil || relResolved == ".." || strings.HasPrefix(relResolved, ".."+string(filepath.Separator)) {
				t.Fatalf("resolveSafePath(%q) resolved symlink outside workspace: %q", relPath, resolved)
			}
			if independentlySensitiveRel(relResolved) {
				t.Fatalf("resolveSafePath(%q) resolved symlink to sensitive path: %q", relPath, relResolved)
			}
		}
	})
}

// TestResolveSafePathVsOpenTimeContainment verifies open-time enforcement on the
// workspace root, including dangling symlinks that resolveSafePath alone passes
// because EvalSymlinks fails on missing targets.
func TestResolveSafePathVsOpenTimeContainment(t *testing.T) {
	dir, reg, outsideSecret := setupSafePathFuzzWorkspace(t)
	if _, err := os.Lstat(filepath.Join(dir, "dangling_link")); err != nil {
		t.Skipf("symlinks unsupported in workspace: %v", err)
	}

	// 1. Dangling symlink passes lexical resolveSafePath when EvalSymlinks fails,
	//    but open-time containment must reject read/edit/create.
	if safe, err := reg.resolveSafePath("dangling_link"); err != nil || safe != "dangling_link" {
		t.Fatalf("expected lexical pass on dangling_link, got (%q, %v)", safe, err)
	}
	if _, err := readBounded(reg.root, "dangling_link", maxEditBytes); err == nil {
		t.Fatal("readBounded opened dangling_link")
	}
	if _, err := openRegularSingleLink(reg.root, "dangling_link"); err == nil {
		t.Fatal("openRegularSingleLink opened dangling_link")
	}
	if out := runTool(t, reg, "read_file", map[string]any{"path": "dangling_link"}); !strings.HasPrefix(out, "Error") {
		t.Fatalf("read_file accepted dangling_link: %q", out)
	}
	if _, err := reg.PreviewApproval("edit_file", json.RawMessage(`{"path":"dangling_link","old_text":"a","new_text":"b"}`)); err == nil {
		t.Fatal("PreviewApproval accepted dangling_link")
	}
	if _, err := reg.PreviewApproval("create_file", json.RawMessage(`{"path":"dangling_link","content":"x"}`)); err == nil {
		t.Fatal("PreviewApproval(create_file) accepted dangling_link")
	}
	if out := runToolApproved(t, reg, "create_file", map[string]any{"path": "dangling_link", "content": "x"}); !strings.HasPrefix(out, "Error") {
		t.Fatalf("create_file overwrote dangling_link: %q", out)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(outsideSecret), "missing_target.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("dangling_link target outside workspace was created: err=%v", statErr)
	}

	// 2. Existing symlinks (escaping or sensitive) fail both resolveSafePath and open-time checks.
	for _, sym := range []string{"escape_link", "dir_escape_link/secret.txt", "sens_link"} {
		if _, err := reg.resolveSafePath(sym); err == nil {
			t.Fatalf("resolveSafePath accepted symlink %q", sym)
		}
		if _, err := openRegularSingleLink(reg.root, sym); err == nil {
			t.Fatalf("openRegularSingleLink accepted symlink %q", sym)
		}
	}

	// 3. Directory named ".env.example" inside "sub" is denied as a non-final path or dir.
	if _, err := reg.resolveSafePath("sub/.env.example/x"); err == nil {
		t.Fatal("resolveSafePath accepted nested .env.example directory segment")
	}
	if out := runTool(t, reg, "read_file", map[string]any{"path": "sub/.env.example"}); !strings.HasPrefix(out, "Error") {
		t.Fatalf("read_file accepted directory sub/.env.example: %q", out)
	}
}

func FuzzApplyEdit(f *testing.F) {
	f.Add([]byte("alpha\nbeta\ngamma\n"), "file.txt", "beta", "BETA")
	f.Add([]byte("alpha\r\nbeta\r\ngamma\r\n"), "file.txt", "beta", "BETA\nDELTA")
	f.Add([]byte("alpha\r\nbeta\ngamma\r\n"), "file.txt", "beta\n", "BETA\n")
	f.Add([]byte("a\rb\rc"), "file.txt", "b", "X")
	f.Add([]byte("aaa"), "file.txt", "aa", "x")
	f.Add([]byte("aaaa"), "file.txt", "aa", "x")
	f.Add([]byte("alpha\nbeta\n"), "file.txt", "beta\n", "")
	f.Add([]byte("alpha\nbeta\n"), "file.txt", "", "x")
	f.Add([]byte("alpha\nbeta\n"), "file.txt", "alpha\r\n", "alpha\n")
	f.Add([]byte("alpha\nbeta\n"), "file.txt", "missing", "x")
	f.Add([]byte(""), "file.txt", "a", "b")
	f.Add([]byte("مرحبا بالعالم\nسطر ثاني\n"), "ar.txt", "بالعالم", "بالمستقبل")
	f.Add([]byte("مرحبا\r\nسطر ثاني\r\n"), "ar.txt", "مرحبا", "أهلاً\nوسهلاً")
	f.Add([]byte("package demo\n\nfunc f() int {\n\treturn 1\n}\n"), "demo.go", "return 1", "return 2")
	f.Add([]byte("package demo\r\n\r\nfunc f() int {\r\n\treturn 1\r\n}\r\n"), "DEMO.GO", "return 1", "return 2\n")
	f.Add([]byte("package demo\n\nfunc f() int {\n\treturn 1\n}\n"), "demo.go", "return 1", "func {")

	f.Fuzz(func(t *testing.T, contentBytes []byte, safePath, oldText, newText string) {
		if len(contentBytes) > 16<<10 || len(safePath) > 128 || len(oldText) > 4096 || len(newText) > 4096 {
			return
		}

		origCopy := bytes.Clone(contentBytes)
		updated, err := applyEdit(contentBytes, safePath, safePath, oldText, newText)
		if !bytes.Equal(contentBytes, origCopy) {
			t.Fatal("applyEdit mutated input slice")
		}

		// Independent reference model matching applyEdit's contract.
		var normBuf bytes.Buffer
		offsets := make([]int, 0, len(contentBytes)+1)
		for i := 0; i < len(contentBytes); i++ {
			offsets = append(offsets, i)
			if contentBytes[i] == '\r' && i+1 < len(contentBytes) && contentBytes[i+1] == '\n' {
				i++
				normBuf.WriteByte('\n')
			} else {
				normBuf.WriteByte(contentBytes[i])
			}
		}
		offsets = append(offsets, len(contentBytes))
		normContent := normBuf.String()
		oldNorm := strings.ReplaceAll(oldText, "\r\n", "\n")
		newNorm := strings.ReplaceAll(newText, "\r\n", "\n")

		if oldText == "" || oldText == newText || oldNorm == newNorm {
			if err == nil {
				t.Fatalf("expected error for empty/no-op edit: old=%q new=%q", oldText, newText)
			}
			return
		}

		count := strings.Count(normContent, oldNorm)
		if count != 1 {
			if err == nil {
				t.Fatalf("expected error for match count=%d, succeeded", count)
			}
			return
		}

		pos := strings.Index(normContent, oldNorm)
		start, end := offsets[pos], offsets[pos+len(oldNorm)]
		repl := []byte(newNorm)
		uniformCRLF := bytes.Contains(contentBytes, []byte("\r\n")) &&
			!bytes.Contains(bytes.ReplaceAll(contentBytes, []byte("\r\n"), nil), []byte("\n"))
		if uniformCRLF {
			repl = bytes.ReplaceAll(repl, []byte("\n"), []byte("\r\n"))
		}

		expected := make([]byte, 0, start+len(repl)+(len(contentBytes)-end))
		expected = append(expected, contentBytes[:start]...)
		expected = append(expected, repl...)
		expected = append(expected, contentBytes[end:]...)

		isGo := strings.HasSuffix(strings.ToLower(safePath), ".go")
		var goErr error
		if isGo {
			_, goErr = format.Source(expected)
		}
		tooLarge := len(expected) > maxEditBytes
		unchanged := bytes.Equal(expected, contentBytes)

		if err != nil {
			if goErr == nil && !tooLarge && !unchanged {
				t.Fatalf("unexpected applyEdit error %v for valid single-match edit", err)
			}
			return
		}

		if goErr != nil || tooLarge || unchanged {
			t.Fatalf("applyEdit succeeded when it should have failed (goErr=%v tooLarge=%v unchanged=%v)", goErr, tooLarge, unchanged)
		}
		if len(updated) != len(expected) {
			t.Fatalf("updated length = %d, want %d", len(updated), len(expected))
		}
		if !bytes.Equal(updated, expected) {
			t.Fatalf("updated bytes differ from prefix+replacement+suffix oracle")
		}
	})
}

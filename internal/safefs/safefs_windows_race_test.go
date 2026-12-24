//go:build windows

package safefs

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestOpenFileNoFollowRejectsIntermediateSwapToJunction closes NB-FS-01.
//
// Win32 has no openat(dirfd), so every component is opened by path. Directory
// handles are opened with FILE_SHARE_DELETE, which lets an attacker rename a
// verified directory and put a junction with the same name in its place before
// the next component is opened. The next open then resolves through the
// junction, finds a plain directory on the other side, and passes the
// per-component reparse check. The fix compares the final path of every opened
// handle with the final path of the handle held for its parent.
func TestOpenFileNoFollowRejectsIntermediateSwapToJunction(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{filepath.Join(ws, "a", "b"), filepath.Join(outside, "b")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const insideSecret, outsideSecret = "INSIDE-WORKSPACE", "OUTSIDE-SECRET-MUST-NOT-LEAK"
	if err := os.WriteFile(filepath.Join(ws, "a", "b", "f.txt"), []byte(insideSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "b", "f.txt"), []byte(outsideSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(ws, "a", "b", "f.txt")

	// Control: without a swap the file opens normally, so a rejection below is
	// caused by the swap and not by an unrelated failure.
	data, _, err := ReadFileNoFollow(target, OpenPolicy{MaxBytes: 4096})
	if err != nil || string(data) != insideSecret {
		t.Fatalf("control read = %q, %v", data, err)
	}

	swapped := false
	var swapErr error
	afterDirVerifiedHook = func(p string) {
		if swapped || !samePath(p, filepath.Join(ws, "a")) {
			return
		}
		swapped = true
		if err := os.Rename(filepath.Join(ws, "a"), filepath.Join(ws, "a_old")); err != nil {
			swapErr = err
			return
		}
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(ws, "a"), outside).CombinedOutput(); err != nil {
			swapErr = errors.New(string(out))
		}
	}
	t.Cleanup(func() { afterDirVerifiedHook = nil })

	data, _, err = ReadFileNoFollow(target, OpenPolicy{MaxBytes: 4096})
	if swapErr != nil {
		t.Skipf("cannot simulate the swap: %v", swapErr)
	}
	if !swapped {
		t.Fatal("hook never ran; the test does not exercise the race")
	}
	if string(data) == outsideSecret {
		t.Fatalf("content outside the workspace leaked through the swapped junction")
	}
	if !errors.Is(err, ErrPathChanged) {
		t.Fatalf("err = %v, want ErrPathChanged", err)
	}
	if len(data) != 0 {
		t.Fatalf("data returned on rejection: %q", data)
	}
}

func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

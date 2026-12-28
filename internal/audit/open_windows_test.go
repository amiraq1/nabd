//go:build windows

package audit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/amiraq1/nabd/internal/safefs"
	"github.com/amiraq1/nabd/internal/safefs/safefstest"
)

// TestOpenInAuditDirRejectsSwappedNabdDir is the NB-FS-01 regression test for
// audit: .nabd is verified, then swapped for a junction to a directory outside
// the workspace before audit.log is opened by path. The old code closed the
// verified handle first and read the outside file.
func TestOpenInAuditDirRejectsSwappedNabdDir(t *testing.T) {
	cases := []struct {
		name string
		open func(*os.Root) (*os.File, error)
	}{
		{"read", func(r *os.Root) (*os.File, error) { f, _, err := openRegularInAuditDir(r, logBaseName); return f, err }},
		{"seal", func(r *os.Root) (*os.File, error) {
			f, _, err := openRegularForSealInAuditDir(r, logBaseName)
			return f, err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, outside := t.TempDir(), t.TempDir()
			if err := os.MkdirAll(filepath.Join(ws, dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ws, dir, logBaseName), []byte("INSIDE\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(outside, logBaseName), []byte("OUTSIDE-SECRET\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(ws)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })

			// Control: without a swap the file opens, so the failure below is
			// caused by the swap.
			f, err := tc.open(root)
			if err != nil {
				t.Fatalf("control open failed: %v", err)
			}
			_ = f.Close()

			swapped := safefstest.SwapOnVerify(t, filepath.Join(ws, dir), outside)
			f, err = tc.open(root)
			if f != nil {
				defer f.Close()
			}
			if !swapped() {
				t.Fatal("the swap never happened; the test does not exercise the race")
			}
			if !errors.Is(err, safefs.ErrPathChanged) || f != nil {
				t.Fatalf("open through a swapped .nabd = (%v, %v), want ErrPathChanged and no file", f, err)
			}
		})
	}
}

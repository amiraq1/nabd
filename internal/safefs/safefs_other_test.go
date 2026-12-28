//go:build !unix && !windows

package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenFileNoFollowOtherPlatformFailsClosedOnPolicyFlags(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "regular.txt")
	if err := os.WriteFile(path, []byte("hello world"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	cases := []struct {
		name string
		pol  OpenPolicy
	}{
		{"RequireOwner", OpenPolicy{RequireOwner: true}},
		{"StrictPrivateMode", OpenPolicy{StrictPrivateMode: true}},
		{"RejectGroupWrite", OpenPolicy{RejectGroupWrite: true}},
		{"RejectExecutable", OpenPolicy{RejectExecutable: true}},
		{"RequireExecutable", OpenPolicy{RequireExecutable: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, _, err := OpenFileNoFollow(path, tc.pol)
			if f != nil {
				_ = f.Close()
			}
			if err == nil {
				t.Fatalf("OpenFileNoFollow succeeded with %s set on unsupported policy platform", tc.name)
			}
			if !strings.Contains(err.Error(), tc.name) {
				t.Fatalf("error must name rejected policy flag %s: %v", tc.name, err)
			}
		})
	}
}

func TestOpenFileNoFollowOtherPlatformAllowsNeutralPolicyAndStillBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "neutral.txt")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}

	f, info, err := OpenFileNoFollow(path, OpenPolicy{MaxBytes: 64})
	if err != nil {
		t.Fatalf("neutral policy (MaxBytes only) must still work: %v", err)
	}
	_ = f.Close()
	if info == nil || info.Size() != 10 {
		t.Fatalf("unexpected info: %+v", info)
	}

	if f, _, err := OpenFileNoFollow(path, OpenPolicy{MaxBytes: 4}); err == nil || !errors.Is(err, ErrTooLarge) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("expected ErrTooLarge for MaxBytes overflow, got %v", err)
	}

	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(path, link); err == nil {
		if f, _, err := OpenFileNoFollow(link, OpenPolicy{MaxBytes: 64}); err == nil {
			if f != nil {
				_ = f.Close()
			}
			t.Fatal("symlink must still be rejected with neutral policy")
		}
	}
}

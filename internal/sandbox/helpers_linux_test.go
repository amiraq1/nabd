//go:build linux && !android

package sandbox

import (
	"context"
	"os"
	"testing"
)

// fdCommandLocked builds a bwrap command directly from the held descriptor,
// skipping the path-replacement check, so tests can prove which file runs
// after the path was swapped. Callers hold b.mu (read). own descriptors pass
// to the Command.
func (b *linuxBackend) fdCommandLocked(ctx context.Context, args []string, own ...*os.File) *Command {
	c, err := b.newBwrapCommandLocked(ctx, args, nil, own)
	if err != nil {
		panic(err)
	}
	return c
}

// sameOpenFile reports whether a and b refer to the same file.
func sameOpenFile(t *testing.T, a, b *os.File) bool {
	t.Helper()
	sa, err := a.Stat()
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	sb, err := b.Stat()
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	return os.SameFile(sa, sb)
}

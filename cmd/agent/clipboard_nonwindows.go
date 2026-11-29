//go:build !windows

package main

import (
	"context"
	"errors"
)

func writeWindowsClipboardUnicode(ctx context.Context, text string) error {
	return errors.New("Win32 clipboard API is only available on Windows")
}

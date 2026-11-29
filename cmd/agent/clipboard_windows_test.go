//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"unicode/utf16"
	"unsafe"
)

var (
	procIsClipboardFormatAvailable = user32DLL.NewProc("IsClipboardFormatAvailable")
	procGetClipboardData           = user32DLL.NewProc("GetClipboardData")
	procGlobalSize                 = kernel32DLL.NewProc("GlobalSize")
)

func readWindowsClipboardUnicode(ctx context.Context) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	avail, _, _ := procIsClipboardFormatAvailable.Call(winCFUnicodeText)
	if avail == 0 {
		return "", false, nil
	}

	if err := openClipboardWithRetry(ctx); err != nil {
		return "", false, err
	}
	defer func() {
		_, _, _ = procCloseClipboard.Call()
	}()

	hMem, _, err := procGetClipboardData.Call(winCFUnicodeText)
	if hMem == 0 {
		return "", false, fmt.Errorf("GetClipboardData failed: %w", err)
	}

	sizeBytes, _, err := procGlobalSize.Call(hMem)
	if sizeBytes == 0 {
		return "", true, fmt.Errorf("GlobalSize failed: %w", err)
	}
	if sizeBytes < 2 {
		return "", true, nil
	}

	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return "", true, fmt.Errorf("GlobalLock failed: %w", err)
	}
	defer func() {
		_, _, _ = procGlobalUnlock.Call(hMem)
	}()

	units := make([]uint16, sizeBytes/2)
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&units[0])), ptr, uintptr(len(units)*2))
	runtime.KeepAlive(units)

	n := len(units)
	for i, u := range units {
		if u == 0 {
			n = i
			break
		}
	}
	return string(utf16.Decode(units[:n])), true, nil
}

func TestWindowsClipboardUnicodeRoundTrip(t *testing.T) {
	ctx := context.Background()
	prevText, hadPrev, err := readWindowsClipboardUnicode(ctx)
	if err != nil {
		t.Skipf("Windows clipboard unavailable in this session: %v", err)
	}
	t.Cleanup(func() {
		if hadPrev {
			_ = writeWindowsClipboardUnicode(context.Background(), prevText)
		}
	})

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "arabic_text",
			in:   "مرحباً بالعالم — تجربة النسخ العربية",
			want: "مرحباً بالعالم — تجربة النسخ العربية",
		},
		{
			name: "mixed_arabic_english_emoji_surrogates",
			in:   "الدالة foo(123) تعمل بنجاح 🚀🎉",
			want: "الدالة foo(123) تعمل بنجاح 🚀🎉",
		},
		{
			name: "multiline_crlf_normalization",
			in:   "سطر أول\nسطر ثانٍ\r\nسطر ثالث",
			want: "سطر أول\r\nسطر ثانٍ\r\nسطر ثالث",
		},
		{
			name: "empty_text",
			in:   "",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := writeWindowsClipboardUnicode(ctx, tc.in); err != nil {
				t.Fatalf("writeWindowsClipboardUnicode failed: %v", err)
			}
			got, ok, err := readWindowsClipboardUnicode(ctx)
			if err != nil {
				t.Fatalf("readWindowsClipboardUnicode failed: %v", err)
			}
			if !ok {
				t.Fatal("expected CF_UNICODETEXT to be available after write")
			}
			if got != tc.want {
				t.Fatalf("clipboard round-trip mismatch:\ngot:  %q\nwant: %q", got, tc.want)
			}
		})
	}

	t.Run("copyToClipboard_windows_default_path", func(t *testing.T) {
		sample := "نسخ مباشر إلى الحافظة 🚀\nسطر جديد"
		want := "نسخ مباشر إلى الحافظة 🚀\r\nسطر جديد"
		res, err := copyToClipboard(ctx, sample, systemEnv{goos: "windows"}, nil)
		if err != nil {
			t.Fatalf("copyToClipboard failed: %v", err)
		}
		if res.Method != "Win32 CF_UNICODETEXT" {
			t.Fatalf("expected Method=%q, got %q", "Win32 CF_UNICODETEXT", res.Method)
		}
		if res.Bytes != len(sample) || res.Unconfirmed {
			t.Fatalf("unexpected clipboardResult: %+v", res)
		}
		got, ok, err := readWindowsClipboardUnicode(ctx)
		if err != nil || !ok || got != want {
			t.Fatalf("copyToClipboard round-trip mismatch: ok=%v err=%v got=%q want=%q", ok, err, got, want)
		}
	})

	t.Run("cancelled_context_aborts_before_open", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		err := writeWindowsClipboardUnicode(cctx, "مرحبا")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

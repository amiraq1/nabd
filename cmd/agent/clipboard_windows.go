//go:build windows

package main

import (
	"context"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

const (
	winCFUnicodeText           = uintptr(13)     // CF_UNICODETEXT
	winGMEMMoveable            = uintptr(0x0002) // GMEM_MOVEABLE
	winClipboardOpenTimeout    = 300 * time.Millisecond
	winClipboardOpenRetryDelay = 10 * time.Millisecond
)

var (
	user32DLL            = syscall.NewLazyDLL("user32.dll")
	procOpenClipboard    = user32DLL.NewProc("OpenClipboard")
	procCloseClipboard   = user32DLL.NewProc("CloseClipboard")
	procEmptyClipboard   = user32DLL.NewProc("EmptyClipboard")
	procSetClipboardData = user32DLL.NewProc("SetClipboardData")

	kernel32DLL       = syscall.NewLazyDLL("kernel32.dll")
	procGlobalAlloc   = kernel32DLL.NewProc("GlobalAlloc")
	procGlobalLock    = kernel32DLL.NewProc("GlobalLock")
	procGlobalUnlock  = kernel32DLL.NewProc("GlobalUnlock")
	procGlobalFree    = kernel32DLL.NewProc("GlobalFree")
	procRtlMoveMemory = kernel32DLL.NewProc("RtlMoveMemory")
)

// openClipboardWithRetry opens the Windows clipboard on the locked OS thread,
// retrying briefly when another application temporarily holds the clipboard lock.
func openClipboardWithRetry(ctx context.Context) error {
	deadline := time.Now().Add(winClipboardOpenTimeout)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		r1, _, err := procOpenClipboard.Call(0)
		if r1 != 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("OpenClipboard failed: %w", err)
		}
		timer := time.NewTimer(winClipboardOpenRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// writeWindowsClipboardUnicode writes UTF-8 text to the Windows clipboard as
// CF_UNICODETEXT (CRLF-normalized UTF-16LE with NUL terminator) via Win32 APIs,
// bypassing clip.exe and console/OEM code page conversions.
func writeWindowsClipboardUnicode(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	units := encodeWindowsClipboardUTF16Z(text)
	byteLen := uintptr(len(units) * 2)

	// OpenClipboard binds clipboard ownership to the calling OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := openClipboardWithRetry(ctx); err != nil {
		return err
	}
	defer func() {
		_, _, _ = procCloseClipboard.Call()
	}()

	if r1, _, err := procEmptyClipboard.Call(); r1 == 0 {
		return fmt.Errorf("EmptyClipboard failed: %w", err)
	}

	hMem, _, err := procGlobalAlloc.Call(winGMEMMoveable, byteLen)
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc failed: %w", err)
	}

	// Free hMem only if SetClipboardData does not succeed; on success the OS owns hMem.
	ownedBySystem := false
	defer func() {
		if !ownedBySystem {
			_, _, _ = procGlobalFree.Call(hMem)
		}
	}()

	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return fmt.Errorf("GlobalLock failed: %w", err)
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&units[0])), byteLen)
	runtime.KeepAlive(units)
	_, _, _ = procGlobalUnlock.Call(hMem)

	ret, _, err := procSetClipboardData.Call(winCFUnicodeText, hMem)
	if ret == 0 {
		return fmt.Errorf("SetClipboardData failed: %w", err)
	}
	ownedBySystem = true
	return nil
}

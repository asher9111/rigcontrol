//go:build windows

package clipboard

import (
	"fmt"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procCreateWindowExW            = user32.NewProc("CreateWindowExW")
	procDestroyWindow              = user32.NewProc("DestroyWindow")

	procGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	procGlobalFree   = kernel32.NewProc("GlobalFree")
	procGlobalLock   = kernel32.NewProc("GlobalLock")
	procGlobalUnlock = kernel32.NewProc("GlobalUnlock")
	procGlobalSize   = kernel32.NewProc("GlobalSize")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
	hwndMessage   = ^uintptr(2) // HWND_MESSAGE = (HWND)-3

	// Another program may hold the clipboard open for a moment.
	openTries = 10
	openRetry = 20 * time.Millisecond
)

var staticClass = windows.StringToUTF16Ptr("STATIC")

// open opens the clipboard on a locked OS thread, owned by a message-only
// window (never shown), retrying while another program has it open. The
// returned func closes the clipboard and the window and unlocks the thread.
func open() (func(), error) {
	runtime.LockOSThread()
	hwnd, _, e := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(staticClass)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
	if hwnd == 0 {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("clipboard: create owner window: %w", e)
	}
	for i := 1; ; i++ {
		r, _, e := procOpenClipboard.Call(hwnd)
		if r != 0 {
			break
		}
		if i == openTries {
			procDestroyWindow.Call(hwnd)
			runtime.UnlockOSThread()
			return nil, fmt.Errorf("clipboard: another program is holding the clipboard: %w", e)
		}
		time.Sleep(openRetry)
	}
	return func() {
		procCloseClipboard.Call()
		procDestroyWindow.Call(hwnd)
		runtime.UnlockOSThread()
	}, nil
}

// ptr turns an address of system-owned memory into a pointer (without
// tripping vet's uintptr check: the memory is not Go's).
func ptr(addr uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

// Get returns the clipboard text ("" when it holds no text), or ErrTooLarge
// over MaxBytes.
func Get() (string, error) {
	closeClip, err := open()
	if err != nil {
		return "", err
	}
	defer closeClip()
	if r, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText); r == 0 {
		return "", nil
	}
	h, _, e := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", fmt.Errorf("clipboard: GetClipboardData: %w", e)
	}
	size, _, _ := procGlobalSize.Call(h)
	p, _, e := procGlobalLock.Call(h)
	if p == 0 {
		return "", fmt.Errorf("clipboard: GlobalLock: %w", e)
	}
	defer procGlobalUnlock.Call(h)
	return decodeText(unsafe.Slice((*uint16)(ptr(p)), size/2))
}

// Set replaces the clipboard with text, or fails with ErrTooLarge over
// MaxBytes. Text after an embedded NUL is dropped.
func Set(text string) error {
	u, err := encodeText(text)
	if err != nil {
		return err
	}
	closeClip, err := open()
	if err != nil {
		return err
	}
	defer closeClip()
	if r, _, e := procEmptyClipboard.Call(); r == 0 {
		return fmt.Errorf("clipboard: EmptyClipboard: %w", e)
	}
	h, _, e := procGlobalAlloc.Call(gmemMoveable, uintptr(len(u)*2))
	if h == 0 {
		return fmt.Errorf("clipboard: GlobalAlloc: %w", e)
	}
	p, _, e := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return fmt.Errorf("clipboard: GlobalLock: %w", e)
	}
	copy(unsafe.Slice((*uint16)(ptr(p)), len(u)), u)
	procGlobalUnlock.Call(h)
	// On success the system owns h.
	if r, _, e := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h)
		return fmt.Errorf("clipboard: SetClipboardData: %w", e)
	}
	return nil
}

//go:build windows

package viewer

import (
	"errors"
	"sync/atomic"
	"unsafe"
)

// mainHWND is the viewer window, set when it is created.
var mainHWND atomic.Uintptr

var procFlashWindowEx = user32.NewProc("FlashWindowEx")

const (
	flashwTray      = 0x2 // flash the taskbar button
	flashwTimerNoFG = 0xC // ... until the window comes to the front
)

type flashWInfo struct {
	cbSize  uint32
	hwnd    uintptr
	flags   uint32
	count   uint32
	timeout uint32
}

// flashTaskbar makes the viewer's taskbar button flash until the window is
// brought forward.
func flashTaskbar() error {
	h := mainHWND.Load()
	if h == 0 {
		return errors.New("no window")
	}
	fi := flashWInfo{hwnd: h, flags: flashwTray | flashwTimerNoFG, count: 5}
	fi.cbSize = uint32(unsafe.Sizeof(fi))
	procFlashWindowEx.Call(uintptr(unsafe.Pointer(&fi)))
	return nil
}

//go:build windows

package winutil

import (
	"runtime"
	"sync"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procOpenInputDesktop              = user32.NewProc("OpenInputDesktop")
	procSetThreadDesktop              = user32.NewProc("SetThreadDesktop")
	procGetThreadDesktop              = user32.NewProc("GetThreadDesktop")
	procCloseDesktop                  = user32.NewProc("CloseDesktop")
)

const genericAll = 0x10000000

var dpiOnce sync.Once

// EnsureDPIAware makes the process per-monitor DPI aware v2 so all
// coordinates are physical pixels. "Already set" / access-denied errors are
// ignored.
func EnsureDPIAware() {
	dpiOnce.Do(func() {
		procSetProcessDpiAwarenessContext.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
	})
}

// OnInputDesktop runs f on a locked OS thread attached to the current input
// desktop (logon screen, UAC prompt, or the user's desktop). It returns
// ErrNoDesktop when the input desktop cannot be opened or attached to.
func OnInputDesktop(f func() error) error {
	EnsureDPIAware()
	runtime.LockOSThread()
	h, _, _ := procOpenInputDesktop.Call(0, 0, genericAll)
	if h == 0 {
		runtime.UnlockOSThread()
		return ErrNoDesktop
	}
	orig, _, _ := procGetThreadDesktop.Call(uintptr(windows.GetCurrentThreadId()))
	if r, _, _ := procSetThreadDesktop.Call(h); r == 0 {
		procCloseDesktop.Call(h)
		runtime.UnlockOSThread()
		return ErrNoDesktop
	}
	err := f()
	restored := true
	if orig != 0 {
		r, _, _ := procSetThreadDesktop.Call(orig)
		restored = r != 0
	}
	procCloseDesktop.Call(h)
	if restored {
		runtime.UnlockOSThread() // otherwise the thread dies with this goroutine
	}
	return err
}

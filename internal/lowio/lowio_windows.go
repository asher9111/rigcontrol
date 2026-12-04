// Package lowio lowers the calling thread's I/O and CPU priority for bulk work.
package lowio

import (
	"runtime"

	"golang.org/x/sys/windows"
)

const (
	threadModeBackgroundBegin = 0x00010000
	threadModeBackgroundEnd   = 0x00020000
)

var procSetThreadPriority = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadPriority")

func setPriority(mode uintptr) bool {
	h, err := windows.GetCurrentThread()
	if err != nil {
		return false
	}
	r, _, _ := procSetThreadPriority.Call(uintptr(h), mode)
	return r != 0
}

// Begin pins the calling goroutine to its OS thread and puts the thread in
// background mode (low I/O and CPU priority). Call the returned function, from
// the same goroutine, to restore normal priority. All work that should run at
// low priority must happen on the calling goroutine between the two calls.
func Begin() (end func()) {
	runtime.LockOSThread()
	on := setPriority(threadModeBackgroundBegin)
	return func() {
		if on {
			setPriority(threadModeBackgroundEnd)
		}
		runtime.UnlockOSThread()
	}
}

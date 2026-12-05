//go:build windows

package viewer

import (
	"reflect"
	"sync"
	"unsafe"

	"github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

// WebView2 only reports a page hidden when the host sets the controller's
// IsVisible to false, and go-webview2 never does: a minimised window kept
// its page "visible", so a session went on pulling frames from the rig.
// hideWhenMinimised subclasses the window and maps WM_SIZE to IsVisible.

const (
	wmSize        = 0x0005
	sizeRestored  = 0
	sizeMinimized = 1
	sizeMaximized = 2
	gwlpWndProc   = ^uintptr(3) // GWLP_WNDPROC = -4
)

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	procSetWindowLongPtr = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProc   = user32.NewProc("CallWindowProcW")

	sizeHooks    sync.Map // hwnd -> *sizeHook
	sizeHookProc = windows.NewCallback(sizeHookWndProc)
)

type sizeHook struct {
	prev    uintptr // the library's window procedure
	c       *edge.Chromium
	visible bool // touched on the window's thread only
}

// visibilityAfterSize says what a WM_SIZE with wParam kind means for the page:
// change is false for kinds that say nothing (max-show/max-hide).
func visibilityAfterSize(kind uintptr) (visible, change bool) {
	switch kind {
	case sizeMinimized:
		return false, true
	case sizeRestored, sizeMaximized:
		return true, true
	}
	return false, false
}

func sizeHookWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	v, ok := sizeHooks.Load(hwnd)
	if !ok {
		return 0 // not reached: the hook is installed only on hooked windows
	}
	h := v.(*sizeHook)
	r, _, _ := procCallWindowProc.Call(h.prev, hwnd, msg, wp, lp)
	if msg == wmSize {
		if vis, change := visibilityAfterSize(wp); change && vis != h.visible {
			h.visible = vis
			if vis {
				_ = h.c.Show()
			} else {
				_ = h.c.Hide()
			}
		}
	}
	return r
}

// hideWhenMinimised makes wv's page hidden while its window is minimised. It
// reports false when the browser could not be reached (the page then falls
// back to treating a 0×0 viewport as hidden).
func hideWhenMinimised(wv webview2.WebView) bool {
	c := chromiumOf(wv)
	hwnd := uintptr(wv.Window())
	if c == nil || hwnd == 0 {
		return false
	}
	h := &sizeHook{c: c, visible: true}
	sizeHooks.Store(hwnd, h)
	prev, _, _ := procSetWindowLongPtr.Call(hwnd, gwlpWndProc, sizeHookProc)
	if prev == 0 {
		sizeHooks.Delete(hwnd)
		return false
	}
	h.prev = prev
	return true
}

// chromiumOf returns the *edge.Chromium that go-webview2 keeps in its
// unexported webview.browser field (the library exposes no controller), or
// nil if this version of the library is laid out differently.
func chromiumOf(wv webview2.WebView) *edge.Chromium {
	v := reflect.ValueOf(wv)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return nil
	}
	f := v.Elem().FieldByName("browser")
	if !f.IsValid() || f.Kind() != reflect.Interface {
		return nil
	}
	b := reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Interface()
	c, _ := b.(*edge.Chromium)
	return c
}

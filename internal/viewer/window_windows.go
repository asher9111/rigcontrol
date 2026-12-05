//go:build windows

package viewer

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

// MissingRuntimeMsg is shown when the WebView2 runtime cannot be started.
const MissingRuntimeMsg = "RigControl Viewer needs the Microsoft Edge WebView2 Runtime — get it from microsoft.com/edge/webview2"

// ErrNoRuntime means the WebView2 window could not be created.
var ErrNoRuntime = errors.New(MissingRuntimeMsg)

type webviewWindow struct{}

// NewWindow returns the WebView2-backed window.
func NewWindow() Window { return webviewWindow{} }

func (webviewWindow) Run(url, title string, w, h int) error {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base, _ = os.UserCacheDir()
	}
	data := filepath.Join(base, "RigControl", "webview2")
	wv := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:    false,
		DataPath: data,
		WindowOptions: webview2.WindowOptions{
			Title: title, Width: uint(w), Height: uint(h), Center: true,
			// Icon resource 1 of rc-viewer.exe (cmd/rcviewer/rcviewer.rc):
			// the window's and the taskbar's icon.
			IconId: 1,
		},
	})
	if wv == nil {
		return ErrNoRuntime
	}
	defer wv.Destroy()
	mainHWND.Store(uintptr(wv.Window()))
	hideWhenMinimised(wv) // best effort: the pages also treat a 0×0 viewport as hidden
	wv.Navigate(url)
	wv.Run()
	return nil
}

// ShowError shows a modal error box (user32 MessageBoxW).
func ShowError(title, msg string) {
	t, _ := windows.UTF16PtrFromString(title)
	m, _ := windows.UTF16PtrFromString(msg)
	windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x10) // MB_ICONERROR
}

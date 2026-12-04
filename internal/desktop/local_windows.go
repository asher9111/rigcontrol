//go:build windows

package desktop

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procOpenInputDesktop              = user32.NewProc("OpenInputDesktop")
	procSetThreadDesktop              = user32.NewProc("SetThreadDesktop")
	procGetThreadDesktop              = user32.NewProc("GetThreadDesktop")
	procCloseDesktop                  = user32.NewProc("CloseDesktop")
	procEnumDisplayMonitors           = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procSendInput                     = user32.NewProc("SendInput")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
)

const (
	genericAll        = 0x10000000
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	monitorPrimary    = 1
	srcCopy           = 0x00CC0020
	captureBlt        = 0x40000000
	biRGB             = 0
	dibRGBColors      = 0
)

var dpiOnce sync.Once

// setDPIAware makes the process per-monitor DPI aware v2 so all coordinates
// are physical pixels. "Already set" / access-denied errors are ignored.
func setDPIAware() {
	dpiOnce.Do(func() {
		procSetProcessDpiAwarenessContext.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
	})
}

type local struct{}

// NewLocal returns the in-process Windows desktop backend. It is cheap and
// has no side effects until a method is called.
func NewLocal() Desktop { return local{} }

// onInputDesktop runs fn on a locked OS thread attached to the current input
// desktop (logon screen, UAC prompt, or the user's desktop).
func onInputDesktop(fn func() error) error {
	setDPIAware()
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
	err := fn()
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

func virtualRect() Rect {
	m := func(i uintptr) int32 { r, _, _ := procGetSystemMetrics.Call(i); return int32(r) }
	return Rect{X: int(m(smXVirtualScreen)), Y: int(m(smYVirtualScreen)), W: int(m(smCXVirtualScreen)), H: int(m(smCYVirtualScreen))}
}

type winRect struct{ left, top, right, bottom int32 }

type monitorInfoEx struct {
	size    uint32
	monitor winRect
	work    winRect
	flags   uint32
	device  [32]uint16
}

var (
	enumMu      sync.Mutex // guards enumResult; callback is process-global
	enumResult  []Monitor
	enumMonProc = syscall.NewCallback(func(hMon, hdc, rc, data uintptr) uintptr {
		mi := monitorInfoEx{size: uint32(unsafe.Sizeof(monitorInfoEx{}))}
		if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r == 0 {
			return 1
		}
		enumResult = append(enumResult, Monitor{
			Index: len(enumResult),
			Rect: Rect{X: int(mi.monitor.left), Y: int(mi.monitor.top),
				W: int(mi.monitor.right - mi.monitor.left), H: int(mi.monitor.bottom - mi.monitor.top)},
			Primary: mi.flags&monitorPrimary != 0,
			Name:    windows.UTF16ToString(mi.device[:]),
		})
		return 1
	})
)

func enumMonitors() ([]Monitor, error) {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumResult = nil
	if r, _, e := procEnumDisplayMonitors.Call(0, 0, enumMonProc, 0); r == 0 {
		return nil, fmt.Errorf("desktop: EnumDisplayMonitors: %w", e)
	}
	out := enumResult
	enumResult = nil
	return out, nil
}

func (local) Monitors(ctx context.Context) ([]Monitor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []Monitor
	err := onInputDesktop(func() (err error) { out, err = enumMonitors(); return })
	return out, err
}

type bitmapInfoHeader struct {
	size                         uint32
	width, height                int32
	planes, bitCount             uint16
	compression, sizeImage       uint32
	xPelsPerMeter, yPelsPerMeter int32
	clrUsed, clrImportant        uint32
}

func (local) Screenshot(ctx context.Context, monitor int) ([]byte, Rect, error) {
	if err := ctx.Err(); err != nil {
		return nil, Rect{}, err
	}
	var data []byte
	var rect Rect
	err := onInputDesktop(func() error {
		rect = virtualRect()
		if monitor >= 0 {
			mons, err := enumMonitors()
			if err != nil {
				return err
			}
			if monitor >= len(mons) {
				return fmt.Errorf("desktop: monitor %d does not exist (have %d)", monitor, len(mons))
			}
			rect = mons[monitor].Rect
		}
		if rect.W <= 0 || rect.H <= 0 {
			return fmt.Errorf("desktop: empty capture area %+v", rect)
		}
		img, err := capture(rect)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := enc.Encode(&buf, img); err != nil {
			return err
		}
		data = buf.Bytes()
		return nil
	})
	if err != nil {
		return nil, Rect{}, err
	}
	return data, rect, nil
}

func capture(r Rect) (*image.RGBA, error) {
	screen, _, _ := procGetDC.Call(0)
	if screen == 0 {
		return nil, fmt.Errorf("desktop: GetDC failed")
	}
	defer procReleaseDC.Call(0, screen)
	mem, _, _ := procCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, fmt.Errorf("desktop: CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(mem)
	bmp, _, _ := procCreateCompatibleBitmap.Call(screen, uintptr(r.W), uintptr(r.H))
	if bmp == 0 {
		return nil, fmt.Errorf("desktop: CreateCompatibleBitmap failed")
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	// GetDIBits needs the bitmap out of any DC, so select the old one back
	// right after the BitBlt (and on its failure path); the deferred
	// DeleteObject/DeleteDC then free everything.
	ok, _, e := procBitBlt.Call(mem, 0, 0, uintptr(r.W), uintptr(r.H), screen,
		uintptr(int32(r.X)), uintptr(int32(r.Y)), srcCopy|captureBlt)
	procSelectObject.Call(mem, old)
	if ok == 0 {
		return nil, fmt.Errorf("desktop: BitBlt: %w", e)
	}
	bi := bitmapInfoHeader{size: uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		width: int32(r.W), height: -int32(r.H), planes: 1, bitCount: 32, compression: biRGB}
	img := image.NewRGBA(image.Rect(0, 0, r.W, r.H))
	if n, _, e := procGetDIBits.Call(mem, bmp, 0, uintptr(r.H),
		uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&bi)), dibRGBColors); n == 0 {
		return nil, fmt.Errorf("desktop: GetDIBits: %w", e)
	}
	// BGRA -> RGBA, force opaque.
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+2] = img.Pix[i+2], img.Pix[i]
		img.Pix[i+3] = 0xFF
	}
	return img, nil
}

func (local) Input(ctx context.Context, ev InputEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return onInputDesktop(func() error {
		ins, err := buildInputs(ev, virtualRect())
		if err != nil {
			return err
		}
		send := func(batch []input) error {
			n, _, e := procSendInput.Call(uintptr(len(batch)), uintptr(unsafe.Pointer(&batch[0])), unsafe.Sizeof(input{}))
			if int(n) < len(batch) {
				return fmt.Errorf("desktop: SendInput inserted %d of %d events (blocked by UIPI?): %v", n, len(batch), e)
			}
			return nil
		}
		// A double click is two down/up pairs; keep them in one batch so
		// they fall inside the system double-click time.
		return send(ins)
	})
}

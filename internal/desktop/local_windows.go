//go:build windows

package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"rigcontrol/internal/screen"
	"rigcontrol/internal/winutil"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")

	procEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = user32.NewProc("GetMonitorInfoW")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procSendInput           = user32.NewProc("SendInput")
)

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	monitorPrimary    = 1
)

// Local is the in-process Windows desktop: Desktop and Live over the real
// screen, input and clipboard.
type Local struct{}

// NewLocal returns the in-process Windows desktop backend. It is cheap and
// has no side effects until a method is called.
func NewLocal() *Local { return &Local{} }

// onInputDesktop runs fn on the current input desktop, mapping the shared
// helper's error onto this package's ErrNoDesktop.
func onInputDesktop(fn func() error) error {
	err := winutil.OnInputDesktop(fn)
	if errors.Is(err, winutil.ErrNoDesktop) {
		return ErrNoDesktop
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

// Monitors implements Desktop.
func (*Local) Monitors(ctx context.Context) ([]Monitor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []Monitor
	err := onInputDesktop(func() (err error) { out, err = enumMonitors(); return })
	return out, err
}

// Screenshot implements Desktop.
func (*Local) Screenshot(ctx context.Context, monitor int) ([]byte, Rect, error) {
	img, rect, err := capture(ctx, monitor)
	if err != nil {
		return nil, Rect{}, err
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, Rect{}, err
	}
	return buf.Bytes(), rect, nil
}

// Thumbnail implements Desktop.
func (*Local) Thumbnail(ctx context.Context, monitor, maxw int) ([]byte, Rect, error) {
	if err := checkThumbnailWidth(maxw); err != nil {
		return nil, Rect{}, err
	}
	img, rect, err := capture(ctx, monitor)
	if err != nil {
		return nil, Rect{}, err
	}
	b, err := encodeThumbnail(img, maxw)
	if err != nil {
		return nil, Rect{}, err
	}
	return b, rect, nil
}

// capture grabs monitor (-1 = the whole virtual desktop) of the input
// desktop with GDI.
func capture(ctx context.Context, monitor int) (*image.RGBA, Rect, error) {
	if err := ctx.Err(); err != nil {
		return nil, Rect{}, err
	}
	var img *image.RGBA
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
		var err error
		img, err = screen.CaptureGDI(image.Rect(rect.X, rect.Y, rect.X+rect.W, rect.Y+rect.H))
		return err
	})
	if err != nil {
		return nil, Rect{}, err
	}
	return img, rect, nil
}

// Input implements Desktop.
func (*Local) Input(ctx context.Context, ev InputEvent) error {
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

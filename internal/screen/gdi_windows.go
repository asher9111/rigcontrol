//go:build windows

package screen

import (
	"fmt"
	"image"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"rigcontrol/internal/winutil"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	procGetDC     = user32.NewProc("GetDC")
	procReleaseDC = user32.NewProc("ReleaseDC")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
)

const (
	srcCopy      = 0x00CC0020
	captureBlt   = 0x40000000
	biRGB        = 0
	dibRGBColors = 0
)

type bitmapInfoHeader struct {
	size                         uint32
	width, height                int32
	planes, bitCount             uint16
	compression, sizeImage       uint32
	xPelsPerMeter, yPelsPerMeter int32
	clrUsed, clrImportant        uint32
}

// CaptureGDI grabs r (virtual-desktop coordinates) from the screen DC of the
// calling thread's desktop. The result has Min at (0,0), RGBA byte order and
// alpha forced to 255 (GDI leaves it 0). Call it on the input desktop, e.g.
// via winutil.OnInputDesktop.
func CaptureGDI(r image.Rectangle) (*image.RGBA, error) {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("screen: empty capture area %v", r)
	}
	scr, _, _ := procGetDC.Call(0)
	if scr == 0 {
		return nil, fmt.Errorf("screen: GetDC failed")
	}
	defer procReleaseDC.Call(0, scr)
	mem, _, _ := procCreateCompatibleDC.Call(scr)
	if mem == 0 {
		return nil, fmt.Errorf("screen: CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(mem)
	bmp, _, _ := procCreateCompatibleBitmap.Call(scr, uintptr(w), uintptr(h))
	if bmp == 0 {
		return nil, fmt.Errorf("screen: CreateCompatibleBitmap failed")
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	// GetDIBits needs the bitmap out of any DC, so select the old one back
	// right after the BitBlt (and on its failure path); the deferred
	// DeleteObject/DeleteDC then free everything.
	ok, _, e := procBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), scr,
		uintptr(int32(r.Min.X)), uintptr(int32(r.Min.Y)), srcCopy|captureBlt)
	procSelectObject.Call(mem, old)
	if ok == 0 {
		return nil, fmt.Errorf("screen: BitBlt: %w", e)
	}
	bi := bitmapInfoHeader{size: uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		width: int32(w), height: -int32(h), planes: 1, bitCount: 32, compression: biRGB}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if n, _, e := procGetDIBits.Call(mem, bmp, 0, uintptr(h),
		uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&bi)), dibRGBColors); n == 0 {
		return nil, fmt.Errorf("screen: GetDIBits: %w", e)
	}
	// BGRA -> RGBA, force opaque.
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+2] = img.Pix[i+2], img.Pix[i]
		img.Pix[i+3] = 0xFF
	}
	return img, nil
}

type gdiCapturer struct {
	rect image.Rectangle
	prev *image.RGBA
}

// NewGDICapturer captures rect (virtual-desktop coordinates) of the input
// desktop on every Next call and diffs it against the previous capture. The
// monitor index is informational; the caller resolved it to rect.
func NewGDICapturer(_ int, rect image.Rectangle) Capturer { return &gdiCapturer{rect: rect} }

func (g *gdiCapturer) Rect() image.Rectangle { return g.rect }
func (g *gdiCapturer) Close() error          { g.prev = nil; return nil }

// Next captures once; pacing is the caller's job, so timeout is unused.
func (g *gdiCapturer) Next(time.Duration) (*image.RGBA, []image.Rectangle, error) {
	var cur *image.RGBA
	err := winutil.OnInputDesktop(func() (err error) { cur, err = CaptureGDI(g.rect); return })
	if err != nil {
		return nil, nil, err
	}
	dirty := DiffTiles(g.prev, cur, diffTile)
	if len(dirty) == 0 {
		return nil, nil, nil
	}
	g.prev = cur
	return cur, dirty, nil
}

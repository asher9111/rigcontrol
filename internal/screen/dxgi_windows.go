//go:build windows

package screen

import (
	"errors"
	"fmt"
	"image"
	"math"
	"syscall"
	"time"
	"unsafe"

	d3d "github.com/kirides/go-d3d"
	"github.com/kirides/go-d3d/d3d11"
	"github.com/kirides/go-d3d/dxgi"
	"golang.org/x/sys/windows"

	"rigcontrol/internal/winutil"
)

// go-d3d only creates devices on the first hardware adapter; the output we
// duplicate may hang off another one, so D3D11CreateDevice is called here.
var procD3D11CreateDevice = windows.NewLazySystemDLL("d3d11.dll").NewProc("D3D11CreateDevice")

const (
	d3dDriverTypeUnknown = 0 // required when an adapter is passed
	dxgiRotationIdentity = 1
	dxgiRotationUnspec   = 0
)

// dxgiCapturer duplicates one output with DXGI Desktop Duplication. It
// keeps the last returned image and builds each new one from it plus the
// regions DXGI reports dirty or moved, so a still screen costs nothing and
// a small change costs a small copy. Not safe for concurrent use.
type dxgiCapturer struct {
	rect image.Rectangle

	device  *d3d11.ID3D11Device
	ctx     *d3d11.ID3D11DeviceContext
	dup     *dxgi.IDXGIOutputDuplication
	staging *d3d11.ID3D11Texture2D // CPU-readable copy target, made on first frame
	surface *dxgi.IDXGISurface     // staging viewed as a mappable surface

	prev   *image.RGBA // last returned image; never written again
	moves  []dxgi.DXGI_OUTDUPL_MOVE_RECT
	dirty  []dxgi.RECT
	region []image.Rectangle
}

// NewDXGICapturer duplicates the adapter output whose desktop coordinates
// equal rect (monitor is informational; the caller resolved it to rect).
// Tile coordinates are relative to rect and images have Min (0,0) and alpha
// 255, as with the GDI capturer. It fails when no output matches, the
// output is rotated (unsupported; GDI handles it) or duplication is refused
// (e.g. on the secure desktop). Rect is fixed: after a display-mode change
// Next returns ErrAccessLost and a new capturer will no longer match.
func NewDXGICapturer(_ int, rect image.Rectangle) (Capturer, error) {
	c := &dxgiCapturer{rect: rect}
	// DuplicateOutput belongs on a thread attached to the input desktop;
	// the resulting objects are not tied to that thread.
	err := winutil.OnInputDesktop(c.open)
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func hrErr(what string, hr int32) error {
	if hr >= 0 {
		return nil
	}
	return fmt.Errorf("screen: %s: %w", what, d3d.HRESULT(hr))
}

// open finds the output, creates a device on its adapter and starts the
// duplication.
func (c *dxgiCapturer) open() error {
	var factory *dxgi.IDXGIFactory1
	if err := dxgi.CreateDXGIFactory1(&factory); err != nil {
		return fmt.Errorf("screen: CreateDXGIFactory1: %w", err)
	}
	defer factory.Release()

	adapter, output, err := findOutput(factory, c.rect)
	if err != nil {
		return err
	}
	defer adapter.Release()
	defer output.Release()

	if err := c.createDevice(adapter); err != nil {
		return err
	}
	var dxgiDev *dxgi.IDXGIDevice1
	if err := hrErr("query IDXGIDevice1", c.device.QueryInterface(dxgi.IID_IDXGIDevice1, &dxgiDev)); err != nil {
		return err
	}
	defer dxgiDev.Release()

	// DuplicateOutput1 is the one that works for per-monitor-v2 DPI aware
	// processes (winutil.OnInputDesktop makes us one); DuplicateOutput is
	// the fallback. Both deliver B8G8R8A8.
	var out5 *dxgi.IDXGIOutput5
	if err := hrErr("query IDXGIOutput5", output.QueryInterface(dxgi.IID_IDXGIOutput5, &out5)); err != nil {
		return err
	}
	defer out5.Release()
	hr := out5.DuplicateOutput1(dxgiDev, 0, []dxgi.DXGI_FORMAT{dxgi.DXGI_FORMAT_B8G8R8A8_UNORM}, &c.dup)
	if hr < 0 {
		c.dup = nil
		var out1 *dxgi.IDXGIOutput1
		if err := hrErr("query IDXGIOutput1", output.QueryInterface(dxgi.IID_IDXGIOutput1, &out1)); err != nil {
			return err
		}
		defer out1.Release()
		if err := hrErr("DuplicateOutput", out1.DuplicateOutput(dxgiDev, &c.dup)); err != nil {
			c.dup = nil
			return err
		}
	}

	var desc dxgi.DXGI_OUTDUPL_DESC
	if err := hrErr("duplication GetDesc", c.dup.GetDesc(&desc)); err != nil {
		return err
	}
	if desc.Rotation != dxgiRotationIdentity && desc.Rotation != dxgiRotationUnspec {
		return fmt.Errorf("screen: DXGI: rotated output (rotation %d) unsupported", desc.Rotation)
	}
	if int(desc.ModeDesc.Width) != c.rect.Dx() || int(desc.ModeDesc.Height) != c.rect.Dy() {
		return fmt.Errorf("screen: DXGI: output mode %dx%d does not match %v",
			desc.ModeDesc.Width, desc.ModeDesc.Height, c.rect)
	}
	return nil
}

// findOutput returns the attached output whose desktop coordinates equal
// rect, with its adapter. The caller releases both.
func findOutput(factory *dxgi.IDXGIFactory1, rect image.Rectangle) (*dxgi.IDXGIAdapter1, *dxgi.IDXGIOutput, error) {
	for ai := uint32(0); ; ai++ {
		var adapter *dxgi.IDXGIAdapter1
		if factory.EnumAdapters1(ai, &adapter) < 0 {
			break
		}
		for oi := uint32(0); ; oi++ {
			var out *dxgi.IDXGIOutput
			if int32(adapter.EnumOutputs(oi, &out)) < 0 {
				break
			}
			if outputRect(out) == rect {
				return adapter, out, nil
			}
			out.Release()
		}
		adapter.Release()
	}
	return nil, nil, fmt.Errorf("screen: DXGI: no output at %v", rect)
}

// outputRect is the output's desktop rect, or empty when it is not attached
// to the desktop or cannot be described. go-d3d only exposes GetDesc on
// IDXGIOutput5 (Windows 10 1703+).
func outputRect(out *dxgi.IDXGIOutput) image.Rectangle {
	var out5 *dxgi.IDXGIOutput5
	if out.QueryInterface(dxgi.IID_IDXGIOutput5, &out5) < 0 {
		return image.Rectangle{}
	}
	defer out5.Release()
	var desc dxgi.DXGI_OUTPUT_DESC
	if out5.GetDesc(&desc) < 0 || desc.AttachedToDesktop == 0 {
		return image.Rectangle{}
	}
	dc := desc.DesktopCoordinates
	return image.Rect(int(dc.Left), int(dc.Top), int(dc.Right), int(dc.Bottom))
}

func (c *dxgiCapturer) createDevice(adapter *dxgi.IDXGIAdapter1) error {
	levels := [...]uint32{0xb100, 0xb000, 0xa100, 0xa000, 0x9300, 0x9200, 0x9100} // 11_1 … 9_1
	var level uint32
	hr, _, _ := syscall.SyscallN(procD3D11CreateDevice.Addr(),
		uintptr(unsafe.Pointer(adapter)),
		d3dDriverTypeUnknown,
		0, // software rasteriser module
		0, // flags
		uintptr(unsafe.Pointer(&levels[0])),
		uintptr(len(levels)),
		d3d11.D3D11_SDK_VERSION,
		uintptr(unsafe.Pointer(&c.device)),
		uintptr(unsafe.Pointer(&level)),
		uintptr(unsafe.Pointer(&c.ctx)))
	if err := hrErr("D3D11CreateDevice", int32(hr)); err != nil {
		c.device, c.ctx = nil, nil
		return err
	}
	return nil
}

func (c *dxgiCapturer) Rect() image.Rectangle { return c.rect }

// Close releases every COM object; it is safe to call more than once.
func (c *dxgiCapturer) Close() error {
	if c.surface != nil {
		c.surface.Release()
		c.surface = nil
	}
	if c.staging != nil {
		c.staging.Release()
		c.staging = nil
	}
	if c.dup != nil {
		c.dup.Release()
		c.dup = nil
	}
	if c.ctx != nil {
		c.ctx.Release()
		c.ctx = nil
	}
	if c.device != nil {
		c.device.Release()
		c.device = nil
	}
	c.prev = nil
	return nil
}

// isLost reports the AcquireNextFrame results after which the duplication
// is dead and has to be recreated.
func isLost(hr d3d.HRESULT) bool {
	switch hr {
	case d3d.DXGI_ERROR_ACCESS_LOST, d3d.DXGI_ERROR_DEVICE_REMOVED, d3d.DXGI_ERROR_DEVICE_RESET:
		return true
	}
	return false
}

// Next waits up to timeout for a new desktop frame. It returns a fresh
// image (the previous one is never modified) and the 64×64 tiles that
// really changed; (nil, nil, nil) when nothing did.
func (c *dxgiCapturer) Next(timeout time.Duration) (*image.RGBA, []image.Rectangle, error) {
	if c.dup == nil {
		return nil, nil, errors.New("screen: DXGI capturer closed")
	}
	deadline := time.Now().Add(timeout)
	for {
		ms := uint32(min(max(time.Until(deadline).Milliseconds(), 0), math.MaxUint32-1)) // MaxUint32 = INFINITE
		var info dxgi.DXGI_OUTDUPL_FRAME_INFO
		var res *dxgi.IDXGIResource
		hr := d3d.HRESULT(c.dup.AcquireNextFrame(ms, &info, &res))
		switch {
		case hr == d3d.DXGI_ERROR_WAIT_TIMEOUT:
			return nil, nil, nil
		case isLost(hr):
			return nil, nil, fmt.Errorf("%w (%v)", ErrAccessLost, hr)
		case hr.Failed():
			return nil, nil, fmt.Errorf("screen: AcquireNextFrame: %w", hr)
		}
		if info.LastPresentTime != 0 {
			return c.frame(&info, res)
		}
		// Only the pointer changed; we do not draw it. The very first frame
		// after DuplicateOutput is such a frame (with a black texture), the
		// desktop image follows shortly, so keep waiting until the deadline.
		res.Release()
		c.dup.ReleaseFrame()
		if !time.Now().Before(deadline) {
			return nil, nil, nil
		}
	}
}

// frame turns an acquired desktop frame into the next image and releases
// the frame.
func (c *dxgiCapturer) frame(info *dxgi.DXGI_OUTDUPL_FRAME_INFO, res *dxgi.IDXGIResource) (*image.RGBA, []image.Rectangle, error) {
	defer c.dup.ReleaseFrame()
	defer res.Release()

	var tex *d3d11.ID3D11Texture2D
	if err := hrErr("query desktop texture", res.QueryInterface(d3d11.IID_ID3D11Texture2D, &tex)); err != nil {
		return nil, nil, err
	}
	defer tex.Release()
	if err := c.ensureStaging(tex); err != nil {
		return nil, nil, err
	}

	bounds := image.Rect(0, 0, c.rect.Dx(), c.rect.Dy())
	if c.prev == nil {
		c.region = append(c.region[:0], bounds)
	} else if err := c.frameRegions(info); err != nil {
		return nil, nil, err
	}
	if len(c.region) == 0 {
		return nil, nil, nil
	}
	// Bring only the changed regions over to the staging texture; the rest
	// of it is stale but never read.
	for _, r := range c.region {
		box := d3d11.D3D11_BOX{Left: uint32(r.Min.X), Top: uint32(r.Min.Y), Front: 0,
			Right: uint32(r.Max.X), Bottom: uint32(r.Max.Y), Back: 1}
		c.ctx.CopySubresourceRegion2D(c.staging, 0, box.Left, box.Top, 0, tex, 0, &box)
	}

	img := image.NewRGBA(bounds)
	if c.prev != nil {
		copy(img.Pix, c.prev.Pix)
	}
	var mapped dxgi.DXGI_MAPPED_RECT
	if err := hrErr("Map staging", c.surface.Map(&mapped, dxgi.DXGI_MAP_READ)); err != nil {
		return nil, nil, err
	}
	src := unsafe.Slice((*byte)(mapped.PBits), int(mapped.Pitch)*bounds.Dy())
	for _, r := range c.region {
		copyBGRA(img, src, int(mapped.Pitch), r)
	}
	c.surface.Unmap()

	var tiles []image.Rectangle
	if c.prev == nil {
		tiles = DiffTiles(nil, img, diffTile)
	} else {
		// DXGI over-reports (e.g. a blinking caret repaints a whole line);
		// keep only the tiles whose pixels changed.
		for _, t := range tilesCovering(c.region, bounds, diffTile) {
			if tileDiffers(c.prev, img, t.Min.X, t.Min.Y, t.Max.X, t.Max.Y) {
				tiles = append(tiles, t)
			}
		}
		if len(tiles) == 0 {
			return nil, nil, nil
		}
	}
	c.prev = img
	return img, tiles, nil
}

// ensureStaging creates the CPU-readable copy of the desktop texture once.
func (c *dxgiCapturer) ensureStaging(tex *d3d11.ID3D11Texture2D) error {
	if c.staging != nil {
		return nil
	}
	var desc d3d11.D3D11_TEXTURE2D_DESC
	if err := hrErr("desktop texture GetDesc", tex.GetDesc(&desc)); err != nil {
		return err
	}
	if desc.Format != uint32(dxgi.DXGI_FORMAT_B8G8R8A8_UNORM) {
		return fmt.Errorf("screen: DXGI: unexpected desktop format %d", desc.Format)
	}
	if int(desc.Width) != c.rect.Dx() || int(desc.Height) != c.rect.Dy() {
		return fmt.Errorf("%w (desktop texture %dx%d, want %v)", ErrAccessLost, desc.Width, desc.Height, c.rect.Size())
	}
	desc.Usage = d3d11.D3D11_USAGE_STAGING
	desc.CPUAccessFlags = d3d11.D3D11_CPU_ACCESS_READ
	desc.BindFlags, desc.MiscFlags = 0, 0
	desc.MipLevels, desc.ArraySize = 1, 1
	desc.SampleDesc.Count, desc.SampleDesc.Quality = 1, 0
	if err := hrErr("CreateTexture2D staging", c.device.CreateTexture2D(&desc, &c.staging)); err != nil {
		c.staging = nil
		return err
	}
	if err := hrErr("query staging surface", c.staging.QueryInterface(dxgi.IID_IDXGISurface, &c.surface)); err != nil {
		c.surface = nil
		return err
	}
	return nil
}

// frameRegions collects this frame's move destinations and dirty rects,
// clipped to the output, into c.region.
func (c *dxgiCapturer) frameRegions(info *dxgi.DXGI_OUTDUPL_FRAME_INFO) error {
	c.region = c.region[:0]
	if info.TotalMetadataBufferSize == 0 {
		return nil
	}
	bounds := image.Rect(0, 0, c.rect.Dx(), c.rect.Dy())
	add := func(r dxgi.RECT) {
		if rr := image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom)).Intersect(bounds); !rr.Empty() {
			c.region = append(c.region, rr)
		}
	}

	n, err := fetchRects(&c.moves, c.dup.GetFrameMoveRects)
	if err != nil {
		return fmt.Errorf("screen: GetFrameMoveRects: %w", err)
	}
	for _, m := range c.moves[:n] {
		add(m.Dest)
	}
	n, err = fetchRects(&c.dirty, c.dup.GetFrameDirtyRects)
	if err != nil {
		return fmt.Errorf("screen: GetFrameDirtyRects: %w", err)
	}
	for _, r := range c.dirty[:n] {
		add(r)
	}
	return nil
}

// fetchRects calls a GetFrame*Rects method, growing *buf until the rects
// fit, and returns how many it wrote. The buffer must not be empty: DXGI
// answers a NULL buffer with E_INVALIDARG instead of the size it needs.
func fetchRects[T any](buf *[]T, get func([]T, *uint32) int32) (int, error) {
	if len(*buf) == 0 {
		*buf = make([]T, 16)
	}
	for {
		var n uint32
		hr := d3d.HRESULT(get(*buf, &n))
		switch {
		case hr == d3d.DXGI_ERROR_MORE_DATA:
			*buf = make([]T, max(int(n), 2*len(*buf)+1))
		case hr.Failed():
			return 0, hr
		default:
			return min(int(n), len(*buf)), nil
		}
	}
}

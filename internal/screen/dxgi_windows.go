//go:build windows

package screen

import (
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

// NewDXGICapturer duplicates the adapter output whose desktop coordinates
// equal rect (monitor is informational; the caller resolved it to rect).
// Tile coordinates are relative to rect and images have Min (0,0) and alpha
// 255, as with the GDI capturer; the first image comes from GDI if DXGI
// presents nothing before the first Next times out (a still desktop).
//
// Creation fails with errDXGIUnsuitable when no output matches, the output
// is rotated (unsupported; GDI handles it) or its mode does not match rect,
// and with other errors when duplication is refused (e.g. on the secure
// desktop). Rect is fixed: after a display-mode change Next returns
// ErrAccessLost and a new capturer will no longer match.
func NewDXGICapturer(_ int, rect image.Rectangle) (Capturer, error) {
	src := &dxgiSource{rect: rect}
	// DuplicateOutput belongs on a thread attached to the input desktop;
	// the resulting objects are not tied to that thread.
	if err := winutil.OnInputDesktop(src.open); err != nil {
		src.close()
		return nil, err
	}
	return &dupCapturer{rect: rect, src: src, seed: seedGDI}, nil
}

func seedGDI(r image.Rectangle) (img *image.RGBA, err error) {
	err = winutil.OnInputDesktop(func() error { img, err = CaptureGDI(r); return err })
	return img, err
}

// dxgiSource is the frameSource of one duplicated output.
type dxgiSource struct {
	rect image.Rectangle

	device  *d3d11.ID3D11Device
	ctx     *d3d11.ID3D11DeviceContext
	dup     *dxgi.IDXGIOutputDuplication
	staging *d3d11.ID3D11Texture2D // CPU-readable copy target, made on first frame
	surface *dxgi.IDXGISurface     // staging viewed as a mappable surface

	// The held frame (between frame and release).
	held bool
	res  *dxgi.IDXGIResource
	tex  *d3d11.ID3D11Texture2D

	moves  []dxgi.DXGI_OUTDUPL_MOVE_RECT
	dirty  []dxgi.RECT
	region []image.Rectangle
}

// isLost reports the results after which the duplication is dead and has
// to be recreated.
func isLost(hr d3d.HRESULT) bool {
	switch hr {
	case d3d.DXGI_ERROR_ACCESS_LOST, d3d.DXGI_ERROR_DEVICE_REMOVED, d3d.DXGI_ERROR_DEVICE_RESET:
		return true
	}
	return false
}

// dxgiErr is nil for a success HRESULT, wraps ErrAccessLost for the
// duplication-is-dead ones and is a plain error otherwise.
func dxgiErr[T int32 | uint32](what string, code T) error {
	hr := d3d.HRESULT(code)
	switch {
	case !hr.Failed():
		return nil
	case isLost(hr):
		return fmt.Errorf("%w: %s: %v", ErrAccessLost, what, hr)
	default:
		return fmt.Errorf("screen: %s: %w", what, hr)
	}
}

// eAccessDenied is E_ACCESSDENIED, which go-d3d does not name.
const eAccessDenied d3d.HRESULT = 0x80070005

// creationErr is dxgiErr for the calls that set up a duplication, except
// that results a retry in dxgiRetry will not fix — duplication unsupported
// (e.g. a remote or basic-display session) or refused (E_ACCESSDENIED, as
// on the secure desktop) — wrap errDXGIUnsuitable for the long back-off.
func creationErr[T int32 | uint32](what string, code T) error {
	switch hr := d3d.HRESULT(code); hr {
	case d3d.DXGI_ERROR_UNSUPPORTED, eAccessDenied:
		return fmt.Errorf("%w: %s: %v", errDXGIUnsuitable, what, hr)
	}
	return dxgiErr(what, code)
}

// open finds the output, creates a device on its adapter and starts the
// duplication.
func (s *dxgiSource) open() error {
	var factory *dxgi.IDXGIFactory1
	if err := dxgi.CreateDXGIFactory1(&factory); err != nil {
		return fmt.Errorf("screen: CreateDXGIFactory1: %w", err)
	}
	defer factory.Release()

	adapter, output, err := findOutput(factory, s.rect)
	if err != nil {
		return err
	}
	defer adapter.Release()
	defer output.Release()

	if err := s.createDevice(adapter); err != nil {
		return err
	}
	var dxgiDev *dxgi.IDXGIDevice1
	if err := dxgiErr("query IDXGIDevice1", s.device.QueryInterface(dxgi.IID_IDXGIDevice1, &dxgiDev)); err != nil {
		return err
	}
	defer dxgiDev.Release()

	// DuplicateOutput1 is the one that works for per-monitor-v2 DPI aware
	// processes (winutil.OnInputDesktop makes us one); DuplicateOutput is
	// the fallback. Both deliver B8G8R8A8.
	var out5 *dxgi.IDXGIOutput5
	if output.QueryInterface(dxgi.IID_IDXGIOutput5, &out5) < 0 {
		return fmt.Errorf("%w: no IDXGIOutput5 (Windows 10 1703+ needed)", errDXGIUnsuitable)
	}
	defer out5.Release()
	hr := out5.DuplicateOutput1(dxgiDev, 0, []dxgi.DXGI_FORMAT{dxgi.DXGI_FORMAT_B8G8R8A8_UNORM}, &s.dup)
	if hr < 0 {
		s.dup = nil
		var out1 *dxgi.IDXGIOutput1
		if err := dxgiErr("query IDXGIOutput1", output.QueryInterface(dxgi.IID_IDXGIOutput1, &out1)); err != nil {
			return err
		}
		defer out1.Release()
		if err := creationErr("DuplicateOutput", out1.DuplicateOutput(dxgiDev, &s.dup)); err != nil {
			s.dup = nil
			return err
		}
	}

	var desc dxgi.DXGI_OUTDUPL_DESC
	if err := dxgiErr("duplication GetDesc", s.dup.GetDesc(&desc)); err != nil {
		return err
	}
	if desc.Rotation != dxgiRotationIdentity && desc.Rotation != dxgiRotationUnspec {
		return fmt.Errorf("%w: rotated output (rotation %d)", errDXGIUnsuitable, desc.Rotation)
	}
	if int(desc.ModeDesc.Width) != s.rect.Dx() || int(desc.ModeDesc.Height) != s.rect.Dy() {
		return fmt.Errorf("%w: output mode %dx%d does not match %v",
			errDXGIUnsuitable, desc.ModeDesc.Width, desc.ModeDesc.Height, s.rect)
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
	return nil, nil, fmt.Errorf("%w: no output at %v", errDXGIUnsuitable, rect)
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

func (s *dxgiSource) createDevice(adapter *dxgi.IDXGIAdapter1) error {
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
		uintptr(unsafe.Pointer(&s.device)),
		uintptr(unsafe.Pointer(&level)),
		uintptr(unsafe.Pointer(&s.ctx)))
	if err := creationErr("D3D11CreateDevice", uint32(hr)); err != nil {
		s.device, s.ctx = nil, nil
		return err
	}
	return nil
}

// close releases every COM object; it is safe to call more than once.
func (s *dxgiSource) close() {
	s.release()
	if s.surface != nil {
		s.surface.Release()
		s.surface = nil
	}
	if s.staging != nil {
		s.staging.Release()
		s.staging = nil
	}
	if s.dup != nil {
		s.dup.Release()
		s.dup = nil
	}
	if s.ctx != nil {
		s.ctx.Release()
		s.ctx = nil
	}
	if s.device != nil {
		s.device.Release()
		s.device = nil
	}
}

// release lets go of the held frame (texture, resource, then ReleaseFrame).
func (s *dxgiSource) release() {
	if s.tex != nil {
		s.tex.Release()
		s.tex = nil
	}
	if s.res != nil {
		s.res.Release()
		s.res = nil
	}
	if s.held {
		s.dup.ReleaseFrame()
		s.held = false
	}
}

func (s *dxgiSource) frame(deadline time.Time, whole bool) ([]image.Rectangle, bool, error) {
	for {
		ms := uint32(min(max(time.Until(deadline).Milliseconds(), 0), math.MaxUint32-1)) // MaxUint32 = INFINITE
		var info dxgi.DXGI_OUTDUPL_FRAME_INFO
		var res *dxgi.IDXGIResource
		hr := d3d.HRESULT(s.dup.AcquireNextFrame(ms, &info, &res))
		if hr == d3d.DXGI_ERROR_WAIT_TIMEOUT {
			return nil, false, nil
		}
		if err := dxgiErr("AcquireNextFrame", uint32(hr)); err != nil {
			return nil, false, err
		}
		s.held, s.res = true, res
		if info.LastPresentTime != 0 {
			regions, err := s.prepare(&info, whole)
			if err != nil {
				s.release()
				return nil, false, err
			}
			return regions, true, nil
		}
		// Only the pointer changed; we do not draw it. The very first frame
		// after DuplicateOutput is such a frame (with a black texture).
		s.release()
		if !time.Now().Before(deadline) {
			return nil, false, nil
		}
	}
}

// prepare copies the frame's changed regions (or all of it) to the staging
// texture and returns them.
func (s *dxgiSource) prepare(info *dxgi.DXGI_OUTDUPL_FRAME_INFO, whole bool) ([]image.Rectangle, error) {
	if err := dxgiErr("query desktop texture", s.res.QueryInterface(d3d11.IID_ID3D11Texture2D, &s.tex)); err != nil {
		s.tex = nil
		return nil, err
	}
	if err := s.ensureStaging(s.tex); err != nil {
		return nil, err
	}
	bounds := image.Rect(0, 0, s.rect.Dx(), s.rect.Dy())
	switch {
	case whole:
		s.region = append(s.region[:0], bounds)
	case info.TotalMetadataBufferSize == 0:
		// The image was presented but DXGI says nothing about where: treat
		// the whole output as changed (dupCapturer keeps only tiles whose
		// pixels differ) rather than drop the change.
		s.region = append(s.region[:0], bounds)
	default:
		if err := s.frameRegions(bounds); err != nil {
			return nil, err
		}
	}
	// Bring only the changed regions over to the staging texture; the rest
	// of it is stale but never read.
	for _, r := range s.region {
		box := d3d11.D3D11_BOX{Left: uint32(r.Min.X), Top: uint32(r.Min.Y), Front: 0,
			Right: uint32(r.Max.X), Bottom: uint32(r.Max.Y), Back: 1}
		s.ctx.CopySubresourceRegion2D(s.staging, 0, box.Left, box.Top, 0, s.tex, 0, &box)
	}
	return s.region, nil
}

func (s *dxgiSource) read(dst *image.RGBA, rs []image.Rectangle) error {
	var mapped dxgi.DXGI_MAPPED_RECT
	if err := dxgiErr("Map staging", s.surface.Map(&mapped, dxgi.DXGI_MAP_READ)); err != nil {
		return err
	}
	defer s.surface.Unmap()
	src := unsafe.Slice((*byte)(mapped.PBits), int(mapped.Pitch)*s.rect.Dy())
	for _, r := range rs {
		copyBGRA(dst, src, int(mapped.Pitch), r)
	}
	return nil
}

// ensureStaging creates the CPU-readable copy of the desktop texture once.
func (s *dxgiSource) ensureStaging(tex *d3d11.ID3D11Texture2D) error {
	if s.staging != nil {
		return nil
	}
	var desc d3d11.D3D11_TEXTURE2D_DESC
	if err := dxgiErr("desktop texture GetDesc", tex.GetDesc(&desc)); err != nil {
		return err
	}
	if desc.Format != uint32(dxgi.DXGI_FORMAT_B8G8R8A8_UNORM) {
		return fmt.Errorf("screen: DXGI: unexpected desktop format %d", desc.Format)
	}
	if int(desc.Width) != s.rect.Dx() || int(desc.Height) != s.rect.Dy() {
		return fmt.Errorf("%w: desktop texture %dx%d, want %v", ErrAccessLost, desc.Width, desc.Height, s.rect.Size())
	}
	desc.Usage = d3d11.D3D11_USAGE_STAGING
	desc.CPUAccessFlags = d3d11.D3D11_CPU_ACCESS_READ
	desc.BindFlags, desc.MiscFlags = 0, 0
	desc.MipLevels, desc.ArraySize = 1, 1
	desc.SampleDesc.Count, desc.SampleDesc.Quality = 1, 0
	if err := dxgiErr("CreateTexture2D staging", s.device.CreateTexture2D(&desc, &s.staging)); err != nil {
		s.staging = nil
		return err
	}
	if err := dxgiErr("query staging surface", s.staging.QueryInterface(dxgi.IID_IDXGISurface, &s.surface)); err != nil {
		s.surface = nil
		return err
	}
	return nil
}

// frameRegions collects the held frame's move destinations and dirty
// rects, clipped to bounds, into s.region.
func (s *dxgiSource) frameRegions(bounds image.Rectangle) error {
	s.region = s.region[:0]
	add := func(r dxgi.RECT) {
		if rr := image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom)).Intersect(bounds); !rr.Empty() {
			s.region = append(s.region, rr)
		}
	}
	n, err := fetchRects("GetFrameMoveRects", &s.moves, s.dup.GetFrameMoveRects)
	if err != nil {
		return err
	}
	for _, m := range s.moves[:n] {
		add(m.Dest)
	}
	n, err = fetchRects("GetFrameDirtyRects", &s.dirty, s.dup.GetFrameDirtyRects)
	if err != nil {
		return err
	}
	for _, r := range s.dirty[:n] {
		add(r)
	}
	return nil
}

// fetchRects calls a GetFrame*Rects method, growing *buf until the rects
// fit, and returns how many it wrote. The buffer must not be empty: DXGI
// answers a NULL buffer with E_INVALIDARG instead of the size it needs.
func fetchRects[T any](what string, buf *[]T, get func([]T, *uint32) int32) (int, error) {
	if len(*buf) == 0 {
		*buf = make([]T, 16)
	}
	for {
		var n uint32
		code := get(*buf, &n)
		if d3d.HRESULT(code) == d3d.DXGI_ERROR_MORE_DATA {
			*buf = make([]T, max(int(n), 2*len(*buf)+1))
			continue
		}
		if err := dxgiErr(what, code); err != nil {
			return 0, err
		}
		return min(int(n), len(*buf)), nil
	}
}

package screen

import (
	"errors"
	"image"
	"image/color"
	"reflect"
	"testing"
	"time"
)

type srcStep struct {
	regions []image.Rectangle
	ok      bool
	err     error
}

// fakeSource replays frame steps (then "nothing came") and reads pixels
// from screen, a picture of the desktop the test edits.
type fakeSource struct {
	screen    *image.RGBA
	steps     []srcStep
	wholeArgs []bool
	held      bool
	releases  int
	readErr   error
	closed    bool
}

func (f *fakeSource) frame(_ time.Time, whole bool) ([]image.Rectangle, bool, error) {
	f.wholeArgs = append(f.wholeArgs, whole)
	if len(f.steps) == 0 {
		return nil, false, nil
	}
	s := f.steps[0]
	f.steps = f.steps[1:]
	f.held = s.ok && s.err == nil
	return s.regions, s.ok, s.err
}

func (f *fakeSource) read(dst *image.RGBA, rs []image.Rectangle) error {
	if !f.held {
		return errors.New("fakeSource: read without a held frame")
	}
	if f.readErr != nil {
		return f.readErr
	}
	for _, r := range rs {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(dst.Pix[dst.PixOffset(r.Min.X, y):dst.PixOffset(r.Max.X, y)],
				f.screen.Pix[f.screen.PixOffset(r.Min.X, y):f.screen.PixOffset(r.Max.X, y)])
		}
	}
	return nil
}

func (f *fakeSource) release() { f.held = false; f.releases++ }
func (f *fakeSource) close()   { f.closed = true }

var (
	dupRect  = image.Rect(1920, 0, 2048, 128) // 128×128 at a non-zero origin
	dupWhole = []image.Rectangle{
		image.Rect(0, 0, 64, 64), image.Rect(64, 0, 128, 64),
		image.Rect(0, 64, 64, 128), image.Rect(64, 64, 128, 128),
	}
)

func newDup(src *fakeSource, seed func(image.Rectangle) (*image.RGBA, error)) *dupCapturer {
	return &dupCapturer{rect: dupRect, src: src, seed: seed}
}

func TestDup_StillDesktopSeedsFirstImageFromGDI(t *testing.T) {
	gray := solid(128, 128, color.RGBA{50, 50, 50, 255})
	src := &fakeSource{} // never presents
	var seeded []image.Rectangle
	c := newDup(src, func(r image.Rectangle) (*image.RGBA, error) { seeded = append(seeded, r); return gray, nil })

	img, dirty, err := c.Next(100 * time.Millisecond)
	if err != nil || img != gray || !reflect.DeepEqual(dirty, dupWhole) {
		t.Fatalf("first Next = %p, %v, %v; want the seed image, whole", img, dirty, err)
	}
	if !reflect.DeepEqual(seeded, []image.Rectangle{dupRect}) {
		t.Fatalf("seed calls = %v, want one for %v", seeded, dupRect)
	}
	img, dirty, err = c.Next(100 * time.Millisecond)
	if img != nil || dirty != nil || err != nil || len(seeded) != 1 {
		t.Fatalf("second Next = %v, %v, %v (seeds %d); want nothing, no new seed", img != nil, dirty, err, len(seeded))
	}
	if !reflect.DeepEqual(src.wholeArgs, []bool{true, false}) {
		t.Fatalf("whole args = %v", src.wholeArgs)
	}
}

func TestDup_PatchesChangedRegionsAndKeepsOnlyChangedTiles(t *testing.T) {
	gray := solid(128, 128, color.RGBA{50, 50, 50, 255})
	screen := solid(128, 128, color.RGBA{50, 50, 50, 255})
	src := &fakeSource{screen: screen, steps: []srcStep{
		{}, // nothing before the first deadline: seeded
		{ok: true, regions: []image.Rectangle{image.Rect(10, 70, 20, 80), image.Rect(64, 0, 128, 64)}},
	}}
	c := newDup(src, func(image.Rectangle) (*image.RGBA, error) { return gray, nil })
	if _, _, err := c.Next(time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// One region really changed; the other is reported but identical.
	screen.Set(12, 75, color.RGBA{255, 0, 0, 255})
	img, dirty, err := c.Next(time.Millisecond)
	if err != nil || img == nil {
		t.Fatalf("Next = %v, %v", img != nil, err)
	}
	if want := []image.Rectangle{image.Rect(0, 64, 64, 128)}; !reflect.DeepEqual(dirty, want) {
		t.Fatalf("dirty = %v, want %v", dirty, want)
	}
	if img == gray || img.RGBAAt(12, 75) != (color.RGBA{255, 0, 0, 255}) || img.RGBAAt(100, 100) != (color.RGBA{50, 50, 50, 255}) {
		t.Fatal("new image is not the previous one patched with the change")
	}
	if gray.RGBAAt(12, 75) != (color.RGBA{50, 50, 50, 255}) {
		t.Fatal("previously returned image was modified")
	}
	if src.releases != 1 || src.held {
		t.Fatalf("releases = %d, held = %v; want 1, false", src.releases, src.held)
	}
}

func TestDup_FirstPresentedFrameIsReadWhole(t *testing.T) {
	screen := solid(128, 128, color.RGBA{9, 8, 7, 255})
	src := &fakeSource{screen: screen, steps: []srcStep{
		{ok: true, regions: []image.Rectangle{image.Rect(0, 0, 1, 1)}},
		{ok: true, regions: []image.Rectangle{image.Rect(0, 0, 1, 1)}}, // unchanged pixels
	}}
	c := newDup(src, func(image.Rectangle) (*image.RGBA, error) { t.Fatal("seeded although DXGI delivered"); return nil, nil })
	img, dirty, err := c.Next(time.Millisecond)
	if err != nil || img == nil || !reflect.DeepEqual(dirty, dupWhole) || img.RGBAAt(127, 127) != (color.RGBA{9, 8, 7, 255}) {
		t.Fatalf("first Next = %v, %v, %v", img != nil, dirty, err)
	}
	if img, dirty, err := c.Next(time.Millisecond); img != nil || dirty != nil || err != nil {
		t.Fatalf("unchanged frame = %v, %v, %v; want nothing", img != nil, dirty, err)
	}
	if src.releases != 2 {
		t.Fatalf("releases = %d, want 2", src.releases)
	}
}

func TestDup_ErrorsReleaseTheFrame(t *testing.T) {
	boom := errors.New("boom")
	src := &fakeSource{screen: solid(128, 128, color.RGBA{}), readErr: boom,
		steps: []srcStep{{ok: true, regions: []image.Rectangle{image.Rect(0, 0, 1, 1)}}}}
	c := newDup(src, nil)
	if _, _, err := c.Next(time.Millisecond); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if src.held {
		t.Fatal("frame still held after a read error")
	}
	c.Close()
	if !src.closed {
		t.Fatal("Close did not close the source")
	}
	if _, _, err := c.Next(time.Millisecond); err == nil {
		t.Fatal("Next after Close succeeded")
	}
}

//go:build windows

package screen_test

import (
	"context"
	"image"
	"os"
	"testing"
	"time"

	"rigcontrol/internal/desktop"
	"rigcontrol/internal/screen"
	"rigcontrol/internal/winutil"
)

// monitor0 resolves monitor 0 the way the live-view caller does (R1).
func monitor0(t *testing.T) image.Rectangle {
	t.Helper()
	mons, err := desktop.NewLocal().Monitors(context.Background())
	if err != nil || len(mons) == 0 {
		t.Fatalf("Monitors = %v, %v", mons, err)
	}
	r := mons[0].Rect
	return image.Rect(r.X, r.Y, r.X+r.W, r.Y+r.H)
}

func TestDXGI_Real(t *testing.T) {
	if os.Getenv("RC_DESKTOP_TESTS") != "1" {
		t.Skip("set RC_DESKTOP_TESTS=1 to capture the real screen")
	}
	rect := monitor0(t)
	c, err := screen.NewDXGICapturer(0, rect)
	if err != nil {
		t.Fatalf("NewDXGICapturer(0, %v): %v", rect, err)
	}
	defer c.Close()
	if c.Rect() != rect {
		t.Fatalf("Rect = %v, want %v", c.Rect(), rect)
	}
	img, dirty, err := c.Next(time.Second)
	if err != nil || img == nil {
		t.Fatalf("first Next = %v, %d tiles, %v", img != nil, len(dirty), err)
	}
	if img.Bounds() != image.Rect(0, 0, rect.Dx(), rect.Dy()) {
		t.Fatalf("image bounds = %v, want %v sized", img.Bounds(), rect.Size())
	}
	if len(dirty) != len(screen.DiffTiles(nil, img, 64)) {
		t.Fatalf("first frame has %d dirty tiles, want the whole image", len(dirty))
	}
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0xFF {
			t.Fatalf("alpha at byte %d = %d, want 255", i, img.Pix[i])
		}
	}
	// The picture must be the desktop (not, e.g., the black texture DXGI
	// hands out before the first present): compare with GDI, allowing for
	// whatever animates on screen meanwhile.
	var gdi *image.RGBA
	if err := winutil.OnInputDesktop(func() (err error) { gdi, err = screen.CaptureGDI(rect); return }); err != nil {
		t.Fatal(err)
	}
	differ := len(screen.DiffTiles(gdi, img, 64))
	if differ > len(dirty)/2 {
		t.Fatalf("%d of %d tiles differ from a GDI capture", differ, len(dirty))
	}
	t.Logf("monitor 0 %v: %dx%d image, %d tiles, %d differ from GDI",
		rect, img.Bounds().Dx(), img.Bounds().Dy(), len(dirty), differ)

	// A still screen yields nothing; a changing one yields a fresh image.
	img2, dirty2, err := c.Next(200 * time.Millisecond)
	if err != nil {
		t.Fatalf("second Next: %v", err)
	}
	if img2 != nil && img2 == img {
		t.Fatal("second Next reused the first image")
	}
	t.Logf("second Next: image=%v, %d tiles", img2 != nil, len(dirty2))
}

func TestOpenCapturer_Real(t *testing.T) {
	if os.Getenv("RC_DESKTOP_TESTS") != "1" {
		t.Skip("set RC_DESKTOP_TESTS=1 to capture the real screen")
	}
	rect := monitor0(t)
	c, err := screen.OpenCapturer(0, rect)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	img, dirty, err := c.Next(time.Second)
	if err != nil || img == nil || len(dirty) == 0 {
		t.Fatalf("first Next = %v, %d tiles, %v", img != nil, len(dirty), err)
	}
	if img.Bounds().Size() != rect.Size() {
		t.Fatalf("image %v, want size %v", img.Bounds(), rect.Size())
	}
}

// TestDXGI_FirstFrameTiming reports how long the first image takes on every
// monitor. On a still desktop DXGI may present nothing; the capturer then
// seeds from GDI when the timeout passes, so it must never return nil.
func TestDXGI_FirstFrameTiming(t *testing.T) {
	if os.Getenv("RC_DESKTOP_TESTS") != "1" {
		t.Skip("set RC_DESKTOP_TESTS=1 to capture the real screen")
	}
	mons, err := desktop.NewLocal().Monitors(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mons {
		rect := image.Rect(m.Rect.X, m.Rect.Y, m.Rect.X+m.Rect.W, m.Rect.Y+m.Rect.H)
		c, err := screen.NewDXGICapturer(m.Index, rect)
		if err != nil {
			t.Logf("monitor %d %v: no DXGI: %v", m.Index, rect, err)
			continue
		}
		start := time.Now()
		img, dirty, err := c.Next(5 * time.Second)
		took := time.Since(start)
		if err != nil || img == nil {
			c.Close()
			t.Fatalf("monitor %d: first Next(5s) = %v, %v after %v", m.Index, img != nil, err, took)
		}
		// Was the monitor still? Count changed frames over the next second.
		changes := 0
		for i := 0; i < 4; i++ {
			if img, _, _ := c.Next(250 * time.Millisecond); img != nil {
				changes++
			}
		}
		c.Close()
		t.Logf("monitor %d %v: first image after %v, %d tiles; changed in %d of the next 4 quarter-seconds",
			m.Index, rect, took.Round(time.Millisecond), len(dirty), changes)
	}
}

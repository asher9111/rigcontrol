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

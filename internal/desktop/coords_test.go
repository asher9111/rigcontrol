package desktop

import (
	"context"
	"errors"
	"testing"
)

func TestToAbsolute_SingleMonitor(t *testing.T) {
	v := Rect{0, 0, 1920, 1080}
	ax, ay, err := ToAbsolute(0, 0, v)
	if err != nil || ax != 0 || ay != 0 {
		t.Fatalf("origin: %d,%d %v", ax, ay, err)
	}
	ax, ay, err = ToAbsolute(1919, 1079, v)
	if err != nil || ax != 65535 || ay != 65535 {
		t.Fatalf("corner: %d,%d %v", ax, ay, err)
	}
}

func TestToAbsolute_MultiMonitorNegativeOrigin(t *testing.T) {
	v := Rect{-1920, 0, 5760, 2160}
	ax, ay, err := ToAbsolute(-1920, 0, v)
	if err != nil || ax != 0 || ay != 0 {
		t.Fatalf("origin: %d,%d %v", ax, ay, err)
	}
	ax, ay, err = ToAbsolute(3839, 2159, v)
	if err != nil || ax != 65535 || ay != 65535 {
		t.Fatalf("corner: %d,%d %v", ax, ay, err)
	}
}

func TestToAbsolute_OutsideIsError(t *testing.T) {
	v := Rect{-1920, 0, 5760, 2160}
	for _, p := range [][2]int{{-1921, 0}, {3840, 0}, {0, -1}, {0, 2160}} {
		if _, _, err := ToAbsolute(p[0], p[1], v); err == nil {
			t.Errorf("%v should be outside", p)
		}
	}
	if _, _, err := ToAbsolute(0, 0, Rect{0, 0, 0, 0}); err == nil {
		t.Error("empty virtual rect should error")
	}
}

// A whole-desktop screenshot has size virtual.W x virtual.H with pixel (px,py)
// corresponding to desktop point (virtual.X+px, virtual.Y+py). Clicking that
// point must map to the same absolute position as the pixel's own position.
func TestScreenshotAndClickShareCoordinates(t *testing.T) {
	v := Rect{-1920, -200, 5760, 2160}
	for _, p := range [][2]int{{0, 0}, {1920, 200}, {5759, 2159}, {123, 456}} {
		x, y := v.X+p[0], v.Y+p[1]
		ax, ay, err := ToAbsolute(x, y, v)
		if err != nil {
			t.Fatal(err)
		}
		wantX := int32(int64(p[0]) * 65535 / int64(v.W-1))
		wantY := int32(int64(p[1]) * 65535 / int64(v.H-1))
		if ax != wantX || ay != wantY {
			t.Errorf("pixel %v: got %d,%d want %d,%d", p, ax, ay, wantX, wantY)
		}
	}
}

func TestUnavailable(t *testing.T) {
	d := Unavailable()
	if _, err := d.Monitors(context.Background()); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("Monitors: %v", err)
	}
	if _, _, err := d.Screenshot(context.Background(), -1); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("Screenshot: %v", err)
	}
	if err := d.Input(context.Background(), InputEvent{Kind: "move"}); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("Input: %v", err)
	}
}

//go:build windows

package screen

import (
	"image"
	"os"
	"testing"
	"time"
)

func TestGDICapturer_Real(t *testing.T) {
	if os.Getenv("RC_DESKTOP_TESTS") != "1" {
		t.Skip("set RC_DESKTOP_TESTS=1 to capture the real screen")
	}
	c := NewGDICapturer(0, image.Rect(0, 0, 64, 64))
	defer c.Close()
	img, dirty, err := c.Next(time.Second)
	if err != nil || img == nil || len(dirty) == 0 {
		t.Fatalf("first Next = %v, %v, %v", img != nil, dirty, err)
	}
	if img.Pix[3] != 0xFF {
		t.Fatalf("alpha = %d, want 255", img.Pix[3])
	}
	img, dirty, err = c.Next(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if img != nil || dirty != nil {
		t.Skip("screen changed between captures; cannot assert the no-change path")
	}
}

package desktop

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestScaleBox_SizeAndAspect(t *testing.T) {
	for _, tc := range []struct {
		w, h, maxw, ww, wh int
	}{
		{1920, 1080, 320, 320, 180},
		{3840, 2160, 320, 320, 180},
		{1280, 1024, 320, 320, 256},
		{1000, 333, 100, 100, 33},
		{100, 50, 320, 100, 50}, // never upscaled
		{5000, 2, 64, 64, 1},    // never 0 high
	} {
		got := scaleBox(image.NewRGBA(image.Rect(0, 0, tc.w, tc.h)), tc.maxw).Bounds()
		if got != image.Rect(0, 0, tc.ww, tc.wh) {
			t.Errorf("scaleBox(%dx%d, %d) = %v, want %dx%d", tc.w, tc.h, tc.maxw, got, tc.ww, tc.wh)
		}
	}
}

func TestScaleBox_AveragesBlocks(t *testing.T) {
	// 128×64: left half white, right half black; 2:1 down to 64×32.
	src := image.NewRGBA(image.Rect(0, 0, 128, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 128; x++ {
			v := uint8(0)
			if x < 64 {
				v = 255
			}
			if x == 0 && y < 2 {
				v = 55 // block (0,0) averages 255,255,55,55 → 155
			}
			src.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	dst := scaleBox(src, 64)
	for _, tc := range []struct {
		x, y int
		want uint8
	}{{0, 0, 155}, {0, 1, 255}, {31, 31, 255}, {32, 0, 0}, {63, 31, 0}} {
		if got := dst.RGBAAt(tc.x, tc.y); got != (color.RGBA{tc.want, tc.want, tc.want, 255}) {
			t.Errorf("pixel (%d,%d) = %v, want %d", tc.x, tc.y, got, tc.want)
		}
	}
}

func TestScaleBox_SourceOffsetBounds(t *testing.T) {
	// A sub-image whose bounds do not start at (0,0).
	full := solid(200, 100, color.RGBA{0, 0, 0, 255})
	for y := 0; y < 100; y++ {
		for x := 100; x < 200; x++ {
			full.SetRGBA(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	sub := full.SubImage(image.Rect(100, 0, 200, 100)).(*image.RGBA)
	dst := scaleBox(sub, 64)
	if dst.Bounds() != image.Rect(0, 0, 64, 64) || dst.RGBAAt(0, 0) != (color.RGBA{255, 0, 0, 255}) {
		t.Fatalf("scaled sub-image: %v %v", dst.Bounds(), dst.RGBAAt(0, 0))
	}
}

func TestEncodeThumbnail(t *testing.T) {
	b, err := encodeThumbnail(solid(1920, 1080, color.RGBA{10, 200, 30, 255}), 320)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width != 320 || cfg.Height != 180 {
		t.Fatalf("thumbnail = %+v, %v; want a 320×180 JPEG", cfg, err)
	}
	for _, w := range []int{0, 63, 1921} {
		if _, err := encodeThumbnail(solid(10, 10, color.RGBA{}), w); err == nil {
			t.Errorf("maxw %d accepted", w)
		}
	}
}

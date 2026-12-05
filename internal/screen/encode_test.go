package screen

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"testing"
)

func gradient() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(x*7), byte(y*5), byte(x^y), 255
		}
	}
	return img
}

func TestEncodeTile_JPEGAndPNGDecode(t *testing.T) {
	img := gradient()
	r := image.Rect(64, 64, 150, 120)
	for _, q := range []Quality{QualityFast, QualityBalanced} {
		tile, err := EncodeTile(img, r, q)
		if err != nil {
			t.Fatal(err)
		}
		if tile.Format != FormatJPEG || tile.X != 64 || tile.Y != 64 || tile.W != 86 || tile.H != 56 {
			t.Fatalf("%s: %+v", q, tile)
		}
		dec, err := jpeg.Decode(bytes.NewReader(tile.Data))
		if err != nil || dec.Bounds().Dx() != 86 || dec.Bounds().Dy() != 56 {
			t.Fatalf("%s decode: %v %v", q, dec, err)
		}
	}
	fast, _ := EncodeTile(img, r, QualityFast)
	bal, _ := EncodeTile(img, r, QualityBalanced)
	if len(fast.Data) >= len(bal.Data) {
		t.Fatalf("fast (%d) should be smaller than balanced (%d)", len(fast.Data), len(bal.Data))
	}

	tile, err := EncodeTile(img, r, QualitySharp)
	if err != nil || tile.Format != FormatPNG {
		t.Fatalf("%+v %v", tile, err)
	}
	dec, err := png.Decode(bytes.NewReader(tile.Data))
	if err != nil || dec.Bounds().Dx() != 86 || dec.Bounds().Dy() != 56 {
		t.Fatalf("png decode: %v %v", dec, err)
	}
	for y := 0; y < 56; y++ {
		for x := 0; x < 86; x++ {
			wr, wg, wb, wa := img.At(64+x, 64+y).RGBA()
			gr, gg, gb, ga := dec.At(x, y).RGBA()
			if wr != gr || wg != gg || wb != gb || wa != ga {
				t.Fatalf("pixel %d,%d differs", x, y)
			}
		}
	}
}

func TestParseQuality(t *testing.T) {
	for in, want := range map[string]Quality{"": QualityBalanced, "fast": QualityFast, "balanced": QualityBalanced, "sharp": QualitySharp} {
		if got, err := ParseQuality(in); err != nil || got != want {
			t.Fatalf("%q: %v %v", in, got, err)
		}
	}
	if _, err := ParseQuality("ultra"); err == nil {
		t.Fatal("expected error")
	}
}

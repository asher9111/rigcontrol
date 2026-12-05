package screen

import (
	"image"
	"testing"
)

func TestCopyBGRA_SwizzlesForcesAlphaAndRespectsPitch(t *testing.T) {
	// 3×2 source with a 16-byte pitch (4 bytes of row padding).
	const pitch = 16
	src := make([]byte, pitch*2)
	for y := 0; y < 2; y++ {
		for x := 0; x < 3; x++ {
			o := y*pitch + x*4
			src[o], src[o+1], src[o+2], src[o+3] = byte(10*y+x), 100, 200, 0 // B G R A(0)
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, 3, 2))
	copyBGRA(dst, src, pitch, image.Rect(1, 0, 3, 2)) // only columns 1..2

	for y := 0; y < 2; y++ {
		for x := 0; x < 3; x++ {
			o := dst.PixOffset(x, y)
			got := [4]byte(dst.Pix[o : o+4])
			want := [4]byte{200, 100, byte(10*y + x), 255}
			if x == 0 {
				want = [4]byte{} // outside r: untouched
			}
			if got != want {
				t.Fatalf("pixel (%d,%d) = %v, want %v", x, y, got, want)
			}
		}
	}
}

func TestDiffRawBGRA(t *testing.T) {
	const w, h = 130, 70
	prev := make([]byte, w*h*4)
	cur := make([]byte, len(prev))
	if got := diffRawBGRA(prev, cur, w, h, 64); len(got) != 0 {
		t.Fatalf("identical frames differ: %v", got)
	}
	cur[(69*w+129)*4+1] = 9 // bottom-right pixel, in the clipped 2x1 tile grid corner
	cur[(3*w+70)*4] = 1     // tile (1,0)
	got := diffRawBGRA(prev, cur, w, h, 64)
	want := []image.Rectangle{image.Rect(64, 0, 128, 64), image.Rect(128, 64, 130, 70)}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v, want %v", got, want)
	}
}

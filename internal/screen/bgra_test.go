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

package screen

import "image"

// copyBGRA copies r (in dst's coordinates) from a 32-bit BGRA surface whose
// rows are pitch bytes apart into dst, swapping to RGBA and forcing alpha to
// 255 (desktop surfaces leave it undefined; PNG tiles would be transparent).
// src's origin is dst's origin.
func copyBGRA(dst *image.RGBA, src []byte, pitch int, r image.Rectangle) {
	r = r.Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	n := r.Dx() * 4
	for y := r.Min.Y; y < r.Max.Y; y++ {
		s := src[(y-dst.Rect.Min.Y)*pitch+(r.Min.X-dst.Rect.Min.X)*4:][:n]
		d := dst.Pix[dst.PixOffset(r.Min.X, y):][:n]
		for i := 0; i < n; i += 4 {
			d[i], d[i+1], d[i+2], d[i+3] = s[i+2], s[i+1], s[i], 0xFF
		}
	}
}

package desktop

import (
	"bytes"
	"image"
	"image/jpeg"
)

// Thumbnail widths (pixels) accepted by Desktop.Thumbnail, and the default
// the routes use when none is asked for.
const (
	ThumbnailMinWidth     = 64
	ThumbnailMaxWidth     = 1920
	ThumbnailDefaultWidth = 320

	thumbnailQuality = 70
)

// checkThumbnailWidth reports a bad request for a maxw out of range.
func checkThumbnailWidth(maxw int) error {
	if maxw < ThumbnailMinWidth || maxw > ThumbnailMaxWidth {
		return badRequest("maxw must be %d to %d, got %d", ThumbnailMinWidth, ThumbnailMaxWidth, maxw)
	}
	return nil
}

// encodeThumbnail scales img to at most maxw wide and encodes it as JPEG
// quality 70.
func encodeThumbnail(img *image.RGBA, maxw int) ([]byte, error) {
	if err := checkThumbnailWidth(maxw); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, scaleBox(img, maxw), &jpeg.Options{Quality: thumbnailQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// scaleBox shrinks src to maxw pixels wide, keeping the aspect ratio (height
// rounded, at least 1), with a box filter: each destination pixel is the
// average of the source block it covers. A source no wider than maxw is
// returned as is (never enlarged).
func scaleBox(src *image.RGBA, maxw int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= maxw || sh == 0 {
		return src
	}
	dw := maxw
	dh := max((sh*dw+sw/2)/sw, 1)
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	// Source column span of each destination column; every span is at least
	// one pixel wide because sw > dw (rows likewise, as sh >= dh).
	xs := make([]int, dw+1)
	for x := range xs {
		xs[x] = x * sw / dw
	}
	sum := make([]uint64, dw*4)
	for y := 0; y < dh; y++ {
		y0, y1 := y*sh/dh, (y+1)*sh/dh
		clear(sum)
		for sy := y0; sy < y1; sy++ {
			row := src.Pix[src.PixOffset(b.Min.X, b.Min.Y+sy):]
			for x := 0; x < dw; x++ {
				s := sum[x*4 : x*4+4 : x*4+4]
				p := row[xs[x]*4 : xs[x+1]*4]
				for i := 0; i < len(p); i += 4 {
					s[0] += uint64(p[i])
					s[1] += uint64(p[i+1])
					s[2] += uint64(p[i+2])
					s[3] += uint64(p[i+3])
				}
			}
		}
		out := dst.Pix[y*dst.Stride : y*dst.Stride+dw*4]
		for x := 0; x < dw; x++ {
			n := uint64((y1 - y0) * (xs[x+1] - xs[x]))
			for c := 0; c < 4; c++ {
				out[x*4+c] = uint8((sum[x*4+c] + n/2) / n)
			}
		}
	}
	return dst
}

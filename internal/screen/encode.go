package screen

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
)

// Quality is a tile encoding preset.
type Quality string

const (
	QualityFast     Quality = "fast"
	QualityBalanced Quality = "balanced"
	QualitySharp    Quality = "sharp"
)

// ParseQuality validates a preset name; the empty string means balanced.
func ParseQuality(s string) (Quality, error) {
	switch Quality(s) {
	case "":
		return QualityBalanced, nil
	case QualityFast, QualityBalanced, QualitySharp:
		return Quality(s), nil
	}
	return "", fmt.Errorf("unknown quality %q (want fast, balanced or sharp)", s)
}

// EncodeTile encodes region r of img. fast and balanced use JPEG (60/80),
// sharp uses PNG at BestSpeed.
func EncodeTile(img *image.RGBA, r image.Rectangle, q Quality) (Tile, error) {
	r = r.Intersect(img.Bounds())
	if r.Empty() {
		return Tile{}, fmt.Errorf("screen: empty tile region")
	}
	sub := img.SubImage(r)
	var buf bytes.Buffer
	t := Tile{X: r.Min.X, Y: r.Min.Y, W: r.Dx(), H: r.Dy()}
	switch q {
	case QualityFast, QualityBalanced:
		quality := 80
		if q == QualityFast {
			quality = 60
		}
		if err := jpeg.Encode(&buf, sub, &jpeg.Options{Quality: quality}); err != nil {
			return Tile{}, err
		}
		t.Format = FormatJPEG
	case QualitySharp:
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := enc.Encode(&buf, sub); err != nil {
			return Tile{}, err
		}
		t.Format = FormatPNG
	default:
		return Tile{}, fmt.Errorf("unknown quality %q", q)
	}
	t.Data = buf.Bytes()
	return t, nil
}

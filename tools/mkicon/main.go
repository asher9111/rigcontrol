// Command mkicon draws RigControl's icon and writes it as a Windows .ico
// (16, 24, 32, 48 px as 32-bit bitmaps, 256 px as PNG). Run it by hand from
// the repository root after changing the design, then regenerate the
// resources with tools/resources.ps1:
//
//	go run ./tools/mkicon
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

// sizes are the images in the icon, smallest first.
var sizes = []int{16, 24, 32, 48, 256}

// accent is the viewer's accent blue, #2f6fdf.
var accent = color.NRGBA{0x2f, 0x6f, 0xdf, 0xff}

func main() {
	out := flag.String("o", "assets/rigcontrol.ico", "output file")
	flag.Parse()
	ico, err := buildICO(sizes)
	if err == nil {
		err = os.WriteFile(*out, ico, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkicon:", err)
		os.Exit(1)
	}
	fmt.Println("wrote", *out)
}

// samples per pixel side for anti-aliasing.
const ss = 4

// draw renders the icon at n×n pixels. Shapes are defined on the unit square
// (y down) and anti-aliased by supersampling.
func draw(n int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	for py := 0; py < n; py++ {
		for px := 0; px < n; px++ {
			var r, g, b, a float64 // premultiplied sums
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(n)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(n)
					if !background(x, y) {
						continue
					}
					a++
					if foreground(x, y) {
						r, g, b = r+1, g+1, b+1
					} else {
						r += float64(accent.R) / 255
						g += float64(accent.G) / 255
						b += float64(accent.B) / 255
					}
				}
			}
			if a == 0 {
				continue
			}
			img.SetNRGBA(px, py, color.NRGBA{
				R: uint8(math.Round(r / a * 255)),
				G: uint8(math.Round(g / a * 255)),
				B: uint8(math.Round(b / a * 255)),
				A: uint8(math.Round(a / (ss * ss) * 255)),
			})
		}
	}
	return img
}

// background is the blue rounded square.
func background(x, y float64) bool { return inRoundRect(x, y, 0.03, 0.03, 0.97, 0.97, 0.2) }

// foreground is the white artwork: a monitor outline on a stand, and a
// four-pointed star (the night sky) on its screen.
func foreground(x, y float64) bool {
	const stroke = 0.07
	monitor := inRoundRect(x, y, 0.17, 0.2, 0.83, 0.66, 0.06) &&
		!inRoundRect(x, y, 0.17+stroke, 0.2+stroke, 0.83-stroke, 0.66-stroke, 0.02)
	neck := inRoundRect(x, y, 0.45, 0.64, 0.55, 0.75, 0)
	base := inRoundRect(x, y, 0.32, 0.74, 0.68, 0.81, 0.035)
	return monitor || neck || base || inStar(x, y, 0.5, 0.43, 0.13)
}

// inRoundRect reports whether (x, y) is inside the rectangle [x0,x1]×[y0,y1]
// with corners rounded to radius r.
func inRoundRect(x, y, x0, y0, x1, y1, r float64) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	cx := math.Max(x0+r, math.Min(x, x1-r))
	cy := math.Max(y0+r, math.Min(y, y1-r))
	return math.Hypot(x-cx, y-cy) <= r
}

// inStar is a four-pointed star (an astroid) of radius r around (cx, cy)
// with a small round core, so it stays visible at 16 px.
func inStar(x, y, cx, cy, r float64) bool {
	dx, dy := math.Abs(x-cx)/r, math.Abs(y-cy)/r
	return math.Sqrt(dx)+math.Sqrt(dy) <= 1 || math.Hypot(dx, dy) <= 0.3
}

// buildICO draws each size and packs them into an .ico: sizes below 256 as
// 32-bit BMP (BITMAPINFOHEADER, bottom-up BGRA, empty AND mask), 256 as PNG.
func buildICO(sizes []int) ([]byte, error) {
	var images [][]byte
	for _, n := range sizes {
		img := draw(n)
		if n >= 256 {
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err != nil {
				return nil, err
			}
			images = append(images, buf.Bytes())
		} else {
			images = append(images, bmpEntry(img))
		}
	}
	var out bytes.Buffer
	le := binary.LittleEndian
	w := func(v any) { _ = binary.Write(&out, le, v) }
	w(uint16(0))          // reserved
	w(uint16(1))          // type: icon
	w(uint16(len(sizes))) // count
	offset := 6 + 16*len(sizes)
	for i, n := range sizes {
		dim := uint8(n)
		if n >= 256 {
			dim = 0 // 0 means 256
		}
		w(dim)        // width
		w(dim)        // height
		w(uint8(0))   // palette colours
		w(uint8(0))   // reserved
		w(uint16(1))  // planes
		w(uint16(32)) // bits per pixel
		w(uint32(len(images[i])))
		w(uint32(offset))
		offset += len(images[i])
	}
	for _, b := range images {
		out.Write(b)
	}
	return out.Bytes(), nil
}

// bmpEntry is img as an icon bitmap: the header's height counts the colour
// rows and the AND-mask rows; alpha does the masking, so the mask is empty.
func bmpEntry(img *image.NRGBA) []byte {
	n := img.Bounds().Dx()
	maskRow := ((n + 31) / 32) * 4
	var out bytes.Buffer
	le := binary.LittleEndian
	w := func(v any) { _ = binary.Write(&out, le, v) }
	w(uint32(40))                 // header size
	w(int32(n))                   // width
	w(int32(2 * n))               // height: colour + mask
	w(uint16(1))                  // planes
	w(uint16(32))                 // bits per pixel
	w(uint32(0))                  // BI_RGB
	w(uint32(n*n*4 + maskRow*n))  // image size
	w(int32(0))                   // x pixels per metre
	w(int32(0))                   // y pixels per metre
	w(uint32(0))                  // colours used
	w(uint32(0))                  // important colours
	for y := n - 1; y >= 0; y-- { // bottom-up
		for x := 0; x < n; x++ {
			c := img.NRGBAAt(x, y)
			out.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}
	out.Write(make([]byte, maskRow*n))
	return out.Bytes()
}

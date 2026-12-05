package main

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestBuildICO(t *testing.T) {
	ico, err := buildICO(sizes)
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	if le.Uint16(ico[0:]) != 0 || le.Uint16(ico[2:]) != 1 || int(le.Uint16(ico[4:])) != len(sizes) {
		t.Fatalf("header % x", ico[:6])
	}
	for i, n := range sizes {
		e := ico[6+16*i:]
		w, size, off := int(e[0]), int(le.Uint32(e[8:])), int(le.Uint32(e[12:]))
		if w == 0 {
			w = 256
		}
		if w != n || le.Uint16(e[6:]) != 32 || off+size > len(ico) {
			t.Fatalf("entry %d: % x", i, e[:16])
		}
		data := ico[off : off+size]
		if n == 256 {
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil || img.Bounds().Dx() != 256 {
				t.Fatalf("256 px PNG: %v", err)
			}
			continue
		}
		if le.Uint32(data) != 40 || int(int32(le.Uint32(data[8:]))) != 2*n {
			t.Fatalf("%d px BMP header % x", n, data[:16])
		}
	}
}

// The corners are transparent, the middle of the frame is opaque white and
// the background is the accent blue.
func TestDraw(t *testing.T) {
	img := draw(256)
	if a := img.NRGBAAt(0, 0).A; a != 0 {
		t.Fatalf("corner alpha %d", a)
	}
	if c := img.NRGBAAt(128, 12); c != accent {
		t.Fatalf("background %v", c)
	}
	// Left edge of the monitor frame, halfway down.
	if c := img.NRGBAAt(52, 110); c.R != 255 || c.G != 255 || c.B != 255 || c.A != 255 {
		t.Fatalf("frame %v", c)
	}
	// Star centre.
	if c := img.NRGBAAt(128, 110); c.R != 255 || c.A != 255 {
		t.Fatalf("star %v", c)
	}
}

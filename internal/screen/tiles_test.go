package screen

import (
	"image"
	"testing"
)

func TestDiffTiles_SinglePixelChange(t *testing.T) {
	prev := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	cur := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	cur.Pix[cur.PixOffset(100, 70)] = 255
	got := DiffTiles(prev, cur, 64)
	if len(got) != 1 || got[0] != image.Rect(64, 64, 128, 128) {
		t.Fatalf("got %v", got)
	}
	if got := DiffTiles(cur, cur, 64); len(got) != 0 {
		t.Fatalf("identical images: %v", got)
	}
}

func TestDiffTiles_NilPrevIsWholeImage(t *testing.T) {
	cur := image.NewRGBA(image.Rect(0, 0, 130, 64))
	if got := DiffTiles(nil, cur, 64); len(got) != 3 {
		t.Fatalf("got %v", got)
	}
}

func TestDiffTiles_EdgeTiles(t *testing.T) {
	cur := image.NewRGBA(image.Rect(0, 0, 1000, 500))
	got := DiffTiles(nil, cur, 64)
	if len(got) != 16*8 {
		t.Fatalf("tiles = %d, want %d", len(got), 16*8)
	}
	bounds := cur.Bounds()
	area := 0
	for _, r := range got {
		if !r.In(bounds) {
			t.Fatalf("%v outside %v", r, bounds)
		}
		area += r.Dx() * r.Dy()
	}
	if area != 1000*500 {
		t.Fatalf("area = %d", area)
	}
	last := got[len(got)-1]
	if last != image.Rect(960, 448, 1000, 500) {
		t.Fatalf("last = %v", last)
	}
	// A change in the clipped corner is detected.
	prev := image.NewRGBA(cur.Bounds())
	cur.Pix[cur.PixOffset(999, 499)] = 1
	d := DiffTiles(prev, cur, 64)
	if len(d) != 1 || d[0] != last {
		t.Fatalf("got %v", d)
	}
}

func TestSplit_Max256(t *testing.T) {
	got := Split([]image.Rectangle{image.Rect(0, 0, 600, 300), image.Rect(10, 10, 74, 74)}, 256)
	if len(got) != 3*2+1 {
		t.Fatalf("pieces = %d: %v", len(got), got)
	}
	area := 0
	for _, r := range got {
		if r.Dx() > 256 || r.Dy() > 256 {
			t.Fatalf("too big: %v", r)
		}
		area += r.Dx() * r.Dy()
	}
	if area != 600*300+64*64 {
		t.Fatalf("area = %d", area)
	}
}

func TestMerge_Dedupes(t *testing.T) {
	a := []image.Rectangle{image.Rect(64, 0, 128, 64), image.Rect(0, 0, 64, 64)}
	b := []image.Rectangle{image.Rect(0, 0, 64, 64), image.Rect(0, 64, 64, 128)}
	got := Merge(a, b)
	want := []image.Rectangle{image.Rect(0, 0, 64, 64), image.Rect(64, 0, 128, 64), image.Rect(0, 64, 64, 128)}
	if len(got) != 3 {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if len(Merge(nil, nil)) != 0 {
		t.Fatal("empty merge")
	}
}

func TestTilesCovering_SnapsClipsAndDedups(t *testing.T) {
	bounds := image.Rect(0, 0, 130, 100)
	got := tilesCovering([]image.Rectangle{
		image.Rect(10, 10, 20, 20),    // inside tile (0,0)
		image.Rect(60, 60, 70, 70),    // spans four tiles
		image.Rect(120, 90, 500, 500), // runs off the image: clipped
		image.Rect(-50, -50, -1, -1),  // fully outside: ignored
		image.Rect(5, 5, 5, 5),        // empty: ignored
	}, bounds, 64)
	want := []image.Rectangle{
		image.Rect(0, 0, 64, 64), image.Rect(64, 0, 128, 64),
		image.Rect(0, 64, 64, 100), image.Rect(64, 64, 128, 100), image.Rect(128, 64, 130, 100),
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

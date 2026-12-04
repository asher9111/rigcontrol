package screen

import (
	"bytes"
	"image"
	"sort"
)

// DiffTiles returns the size×size tiles (clipped to the image) of cur whose
// pixels differ from prev. A nil prev, or one with different bounds, yields
// every tile.
func DiffTiles(prev, cur *image.RGBA, size int) []image.Rectangle {
	if cur == nil || size <= 0 {
		return nil
	}
	b := cur.Bounds()
	same := prev != nil && prev.Bounds() == b
	var out []image.Rectangle
	for y := b.Min.Y; y < b.Max.Y; y += size {
		y1 := min(y+size, b.Max.Y)
		for x := b.Min.X; x < b.Max.X; x += size {
			x1 := min(x+size, b.Max.X)
			if !same || tileDiffers(prev, cur, x, y, x1, y1) {
				out = append(out, image.Rect(x, y, x1, y1))
			}
		}
	}
	return out
}

func tileDiffers(prev, cur *image.RGBA, x0, y0, x1, y1 int) bool {
	n := (x1 - x0) * 4
	for y := y0; y < y1; y++ {
		po := prev.PixOffset(x0, y)
		co := cur.PixOffset(x0, y)
		if !bytes.Equal(prev.Pix[po:po+n], cur.Pix[co:co+n]) {
			return true
		}
	}
	return false
}

func sortRects(rs []image.Rectangle) {
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].Min.Y != rs[j].Min.Y {
			return rs[i].Min.Y < rs[j].Min.Y
		}
		return rs[i].Min.X < rs[j].Min.X
	})
}

// Merge returns the union of two tile sets without duplicates, ordered by
// row then column.
func Merge(a, b []image.Rectangle) []image.Rectangle {
	seen := make(map[image.Rectangle]struct{}, len(a)+len(b))
	out := make([]image.Rectangle, 0, len(a)+len(b))
	for _, set := range [2][]image.Rectangle{a, b} {
		for _, r := range set {
			if _, ok := seen[r]; ok {
				continue
			}
			seen[r] = struct{}{}
			out = append(out, r)
		}
	}
	sortRects(out)
	return out
}

// Split cuts every rectangle into pieces no larger than max×max.
func Split(rs []image.Rectangle, max int) []image.Rectangle {
	if max <= 0 {
		return nil
	}
	var out []image.Rectangle
	for _, r := range rs {
		for y := r.Min.Y; y < r.Max.Y; y += max {
			for x := r.Min.X; x < r.Max.X; x += max {
				out = append(out, image.Rect(x, y, min(x+max, r.Max.X), min(y+max, r.Max.Y)))
			}
		}
	}
	return out
}

// tilesCovering returns the size×size grid tiles (clipped to bounds) that
// any of rs touches, without duplicates, ordered by row then column. It
// turns arbitrary dirty rectangles into the same tiles DiffTiles reports.
func tilesCovering(rs []image.Rectangle, bounds image.Rectangle, size int) []image.Rectangle {
	if size <= 0 {
		return nil
	}
	seen := make(map[image.Rectangle]struct{})
	var out []image.Rectangle
	for _, r := range rs {
		r = r.Intersect(bounds)
		if r.Empty() {
			continue
		}
		x0 := bounds.Min.X + (r.Min.X-bounds.Min.X)/size*size
		y0 := bounds.Min.Y + (r.Min.Y-bounds.Min.Y)/size*size
		for y := y0; y < r.Max.Y; y += size {
			for x := x0; x < r.Max.X; x += size {
				t := image.Rect(x, y, min(x+size, bounds.Max.X), min(y+size, bounds.Max.Y))
				if _, ok := seen[t]; !ok {
					seen[t] = struct{}{}
					out = append(out, t)
				}
			}
		}
	}
	sortRects(out)
	return out
}

package screen

import (
	"errors"
	"fmt"
	"image"
	"time"
)

// frameSource is the Desktop Duplication side of a DXGI capturer: it hands
// out desktop frames of one output. Split out so the image logic in
// dupCapturer is testable without a GPU.
type frameSource interface {
	// frame waits until deadline for a frame that changed the desktop
	// image. ok == false means none came (only timeouts or pointer moves).
	// On ok the frame is held until release; regions are the changed areas
	// in output coordinates, clipped to the output. With whole set the
	// entire output is made readable (regions are then ignored).
	frame(deadline time.Time, whole bool) (regions []image.Rectangle, ok bool, err error)
	// read converts rs of the held frame into dst (RGBA, alpha 255).
	read(dst *image.RGBA, rs []image.Rectangle) error
	release()
	close()
}

// dupCapturer turns frames into images: each returned image is a fresh copy
// of the previous one with the changed regions read in, and the dirty tiles
// are the 64×64 tiles whose pixels really changed. Not safe for concurrent
// use.
type dupCapturer struct {
	rect image.Rectangle
	src  frameSource
	// seed captures rect another way (GDI). A still desktop may present
	// nothing for a long time after DuplicateOutput, and the viewer needs a
	// first picture.
	seed func(image.Rectangle) (*image.RGBA, error)
	prev *image.RGBA // last returned image; never written again
}

func (c *dupCapturer) Rect() image.Rectangle { return c.rect }

// Close releases the source; it is safe to call more than once.
func (c *dupCapturer) Close() error {
	if c.src != nil {
		c.src.close()
		c.src = nil
	}
	c.prev = nil
	return nil
}

// Next waits up to timeout for a new desktop frame. It returns a fresh
// image and the tiles that really changed; (nil, nil, nil) when nothing
// did. If the first image cannot come from DXGI before timeout, it is
// seeded from GDI and later DXGI changes patch it.
func (c *dupCapturer) Next(timeout time.Duration) (*image.RGBA, []image.Rectangle, error) {
	if c.src == nil {
		return nil, nil, errors.New("screen: DXGI capturer closed")
	}
	bounds := image.Rect(0, 0, c.rect.Dx(), c.rect.Dy())
	whole := c.prev == nil
	regions, ok, err := c.src.frame(time.Now().Add(timeout), whole)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		if !whole {
			return nil, nil, nil
		}
		img, err := c.seed(c.rect)
		if err != nil {
			return nil, nil, fmt.Errorf("screen: seeding first DXGI image: %w", err)
		}
		if img.Bounds() != bounds {
			return nil, nil, fmt.Errorf("screen: seed image %v, want %v", img.Bounds(), bounds)
		}
		c.prev = img
		return img, tilesCovering([]image.Rectangle{bounds}, bounds, diffTile), nil
	}
	defer c.src.release()
	if whole {
		regions = []image.Rectangle{bounds}
	}
	if len(regions) == 0 {
		return nil, nil, nil
	}

	img := image.NewRGBA(bounds)
	if c.prev != nil {
		copy(img.Pix, c.prev.Pix)
	}
	if err := c.src.read(img, regions); err != nil {
		return nil, nil, err
	}
	var tiles []image.Rectangle
	if whole {
		tiles = tilesCovering(regions, bounds, diffTile)
	} else {
		// DXGI over-reports (a blinking caret repaints a whole line); keep
		// only the tiles whose pixels changed.
		for _, t := range tilesCovering(regions, bounds, diffTile) {
			if tileDiffers(c.prev, img, t.Min.X, t.Min.Y, t.Max.X, t.Max.Y) {
				tiles = append(tiles, t)
			}
		}
		if len(tiles) == 0 {
			return nil, nil, nil
		}
	}
	c.prev = img
	return img, tiles, nil
}

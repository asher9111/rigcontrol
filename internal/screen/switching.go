package screen

import (
	"errors"
	"fmt"
	"image"
	"time"
)

// ErrAccessLost means a DXGI capturer can no longer duplicate its output:
// the input desktop switched (logon screen, UAC prompt), the display mode
// changed or the graphics device was reset. The capturer is dead; open a
// new one.
var ErrAccessLost = errors.New("screen: desktop duplication access lost")

// dxgiRetry is how often a switching capturer that fell back to GDI tries
// to get DXGI back.
const dxgiRetry = 2 * time.Second

type capFactory func() (Capturer, error)

// OpenCapturer captures monitor (index in desktop.Monitors order), whose
// virtual-desktop rect the caller resolved. It prefers DXGI Desktop
// Duplication (cheap dirty rectangles) and falls back to GDI where DXGI
// cannot see, e.g. the secure desktop; see newSwitching.
func OpenCapturer(monitor int, rect image.Rectangle) (Capturer, error) {
	return newSwitching(
		func() (Capturer, error) { return NewDXGICapturer(monitor, rect) },
		func() (Capturer, error) { return NewGDICapturer(monitor, rect), nil },
		time.Now)
}

// switching starts on DXGI. When DXGI cannot be created, or a DXGI Next
// fails with ErrAccessLost, it switches to GDI and tries DXGI again every
// dxgiRetry. The first image after opening or after any switch is reported
// whole, because the viewer's picture may be stale. Not safe for concurrent
// use (like every Capturer).
type switching struct {
	newDXGI, newGDI capFactory
	now             func() time.Time

	rect    image.Rectangle
	cur     Capturer
	onDXGI  bool
	lastTry time.Time // last DXGI creation attempt while on GDI
	full    bool      // report the next image whole
}

func newSwitching(newDXGI, newGDI capFactory, now func() time.Time) (*switching, error) {
	s := &switching{newDXGI: newDXGI, newGDI: newGDI, now: now, full: true}
	if c, err := newDXGI(); err == nil {
		s.cur, s.onDXGI = c, true
	} else if err := s.useGDI(); err != nil {
		return nil, err
	}
	s.rect = s.cur.Rect()
	return s, nil
}

// useGDI replaces the current capturer (if any) with a GDI one.
func (s *switching) useGDI() error {
	if s.cur != nil {
		_ = s.cur.Close()
		s.cur = nil
	}
	c, err := s.newGDI()
	if err != nil {
		return fmt.Errorf("screen: GDI capturer: %w", err)
	}
	s.cur, s.onDXGI, s.lastTry, s.full = c, false, s.now(), true
	return nil
}

func (s *switching) Rect() image.Rectangle { return s.rect }

func (s *switching) Close() error {
	if s.cur == nil {
		return nil
	}
	err := s.cur.Close()
	s.cur = nil
	return err
}

func (s *switching) Next(timeout time.Duration) (*image.RGBA, []image.Rectangle, error) {
	if s.cur == nil {
		return nil, nil, errors.New("screen: capturer closed")
	}
	if !s.onDXGI && s.now().Sub(s.lastTry) >= dxgiRetry {
		s.lastTry = s.now()
		if c, err := s.newDXGI(); err == nil {
			_ = s.cur.Close()
			s.cur, s.onDXGI, s.full = c, true, true
		}
	}
	img, dirty, err := s.cur.Next(timeout)
	if s.onDXGI && errors.Is(err, ErrAccessLost) {
		if err := s.useGDI(); err != nil {
			return nil, nil, err
		}
		img, dirty, err = s.cur.Next(timeout)
	}
	if err != nil || img == nil {
		return nil, nil, err
	}
	if s.full {
		s.full = false
		dirty = DiffTiles(nil, img, diffTile)
	}
	return img, dirty, nil
}

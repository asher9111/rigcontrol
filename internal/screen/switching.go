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

// errDXGIUnsuitable marks DXGI creation failures that retrying soon will
// not fix: no output at the rect, a rotated output, a mode that does not
// match the rect, a Windows without IDXGIOutput5, duplication unsupported
// or refused (DXGI_ERROR_UNSUPPORTED, E_ACCESSDENIED).
var errDXGIUnsuitable = errors.New("screen: output unsuitable for DXGI duplication")

const (
	// dxgiRetry is how often a switching capturer that fell back to GDI
	// tries to get DXGI back.
	dxgiRetry = 2 * time.Second
	// dxgiRetryUnsuitable is the retry interval after an errDXGIUnsuitable
	// failure, so the rig does not build a D3D device every 2 s for nothing.
	dxgiRetryUnsuitable = 60 * time.Second
)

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
// fails for any reason (ErrAccessLost at a desktop switch being the usual
// one), it switches to GDI, which can always capture, and tries DXGI again
// every dxgiRetry (dxgiRetryUnsuitable after an errDXGIUnsuitable failure).
// A retried DXGI capturer is only a trial until it delivers its first
// image: GDI keeps running meanwhile and is closed only then, so a DXGI
// that can be created but not used (the logon screen) costs neither a new
// GDI capturer nor a whole-image resend. The first image after opening or
// after any switch is reported whole, because the viewer's picture may be
// stale. GDI errors are returned. Not safe for concurrent use (like every
// Capturer).
type switching struct {
	newDXGI, newGDI capFactory
	now             func() time.Time

	rect       image.Rectangle
	cur        Capturer
	onDXGI     bool
	trial      Capturer      // DXGI capturer on probation while cur is GDI
	lastTry    time.Time     // last DXGI creation attempt (or loss) while on GDI
	retryAfter time.Duration // wait after lastTry before trying DXGI again
	full       bool          // report the next image whole
}

func newSwitching(newDXGI, newGDI capFactory, now func() time.Time) (*switching, error) {
	s := &switching{newDXGI: newDXGI, newGDI: newGDI, now: now, full: true}
	if c, err := newDXGI(); err == nil {
		s.cur, s.onDXGI = c, true
	} else if err := s.useGDI(err); err != nil {
		return nil, err
	}
	s.rect = s.cur.Rect()
	return s, nil
}

// useGDI replaces the current capturer (if any) with a GDI one; why is the
// DXGI failure that caused it and sets the retry interval.
func (s *switching) useGDI(why error) error {
	if s.cur != nil {
		_ = s.cur.Close()
		s.cur = nil
	}
	c, err := s.newGDI()
	if err != nil {
		return fmt.Errorf("screen: GDI capturer: %w", err)
	}
	s.cur, s.onDXGI, s.full = c, false, true
	s.noteDXGIFailure(why)
	return nil
}

func (s *switching) noteDXGIFailure(err error) {
	s.lastTry, s.retryAfter = s.now(), dxgiRetry
	if errors.Is(err, errDXGIUnsuitable) {
		s.retryAfter = dxgiRetryUnsuitable
	}
}

func (s *switching) Rect() image.Rectangle { return s.rect }

func (s *switching) Close() error {
	if s.trial != nil {
		_ = s.trial.Close()
		s.trial = nil
	}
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
	deadline := s.now().Add(timeout)
	if !s.onDXGI {
		if img, ok := s.tryDXGI(timeout); ok {
			return img, DiffTiles(nil, img, diffTile), nil
		}
		timeout = max(deadline.Sub(s.now()), 0)
	}
	img, dirty, err := s.cur.Next(timeout)
	if s.onDXGI && err != nil {
		if err := s.useGDI(err); err != nil {
			return nil, nil, err
		}
		img, dirty, err = s.cur.Next(max(deadline.Sub(s.now()), 0))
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

// tryDXGI runs the DXGI trial while on GDI, starting one when a retry is
// due. ok means the trial delivered its first image and has replaced GDI;
// otherwise GDI stays current and untouched (a failed trial is closed and
// the retry wait restarts).
func (s *switching) tryDXGI(timeout time.Duration) (img *image.RGBA, ok bool) {
	if s.trial == nil {
		if s.now().Sub(s.lastTry) < s.retryAfter {
			return nil, false
		}
		c, err := s.newDXGI()
		if err != nil {
			s.noteDXGIFailure(err)
			return nil, false
		}
		s.trial = c
	}
	img, _, err := s.trial.Next(timeout)
	if err != nil {
		_ = s.trial.Close()
		s.trial = nil
		s.noteDXGIFailure(err)
		return nil, false
	}
	if img == nil {
		return nil, false
	}
	_ = s.cur.Close()
	s.cur, s.trial, s.onDXGI, s.full = s.trial, nil, true, false
	return img, true
}

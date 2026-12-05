package screen

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"reflect"
	"testing"
	"time"
)

// fakeCap replays steps (then reports "no change") and records Close.
type fakeCap struct {
	rect     image.Rectangle
	steps    []step
	i        int
	closed   bool
	timeouts []time.Duration
	onNext   func() // runs at the start of every Next
}

func (c *fakeCap) Rect() image.Rectangle { return c.rect }
func (c *fakeCap) Close() error          { c.closed = true; return nil }
func (c *fakeCap) Next(timeout time.Duration) (*image.RGBA, []image.Rectangle, error) {
	c.timeouts = append(c.timeouts, timeout)
	if c.onNext != nil {
		c.onNext()
	}
	if c.closed {
		return nil, nil, errors.New("fakeCap: Next after Close")
	}
	if c.i >= len(c.steps) {
		return nil, nil, nil
	}
	s := c.steps[c.i]
	c.i++
	return s.img, s.dirty, s.err
}

// factories hands out the queued capturers in order and counts calls; once
// the queue is empty it fails.
type factories struct {
	queue []*fakeCap
	calls int
	err   error // returned once the queue is empty (default: a transient error)
}

func (f *factories) make() (Capturer, error) {
	f.calls++
	if len(f.queue) == 0 {
		if f.err != nil {
			return nil, f.err
		}
		return nil, errors.New("fake: unavailable")
	}
	c := f.queue[0]
	f.queue = f.queue[1:]
	return c, nil
}

type testClock struct{ t time.Time }

func (c *testClock) now() time.Time          { return c.t }
func (c *testClock) advance(d time.Duration) { c.t = c.t.Add(d) }

var (
	swRect = image.Rect(-128, 0, 0, 128) // 128×128: four 64×64 tiles
	swFull = []image.Rectangle{
		image.Rect(0, 0, 64, 64), image.Rect(64, 0, 128, 64),
		image.Rect(0, 64, 64, 128), image.Rect(64, 64, 128, 128),
	}
	swPart = []image.Rectangle{image.Rect(64, 64, 128, 128)}
)

func expectNext(t *testing.T, c Capturer, wantImg *image.RGBA, wantDirty []image.Rectangle) {
	t.Helper()
	img, dirty, err := c.Next(100 * time.Millisecond)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if img != wantImg {
		t.Fatalf("Next returned image %p, want %p", img, wantImg)
	}
	if !reflect.DeepEqual(dirty, wantDirty) {
		t.Fatalf("dirty = %v, want %v", dirty, wantDirty)
	}
}

func TestSwitching_FallsBackAndRecovers(t *testing.T) {
	a := solid(128, 128, color.RGBA{1, 2, 3, 255})
	b := solid(128, 128, color.RGBA{4, 5, 6, 255})
	dx1 := &fakeCap{rect: swRect, steps: []step{
		{img: a, dirty: swPart},
		{img: b, dirty: swPart},
		{err: fmt.Errorf("acquire: %w", ErrAccessLost)},
	}}
	dx2 := &fakeCap{rect: swRect, steps: []step{
		{}, // nothing new before the timeout
		{img: b, dirty: swPart},
		{img: a, dirty: swPart},
	}}
	gdi := &fakeCap{rect: swRect, steps: []step{
		{img: a, dirty: swPart},
		{img: b, dirty: swPart},
		{img: a, dirty: swPart},
	}}
	dxF := &factories{queue: []*fakeCap{dx1, dx2}}
	gdiF := &factories{queue: []*fakeCap{gdi}}
	clk := &testClock{t: time.Unix(1000, 0)}

	c, err := newSwitching(dxF.make, gdiF.make, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	if c.Rect() != swRect {
		t.Fatalf("Rect = %v, want %v", c.Rect(), swRect)
	}
	expectNext(t, c, a, swFull) // first frame of a session is always whole
	expectNext(t, c, b, swPart) // then DXGI's own dirty tiles

	// Access lost (desktop switch): GDI takes over in the same call and
	// its first image is reported whole.
	expectNext(t, c, a, swFull)
	if !dx1.closed {
		t.Fatal("lost DXGI capturer not closed")
	}
	if gdiF.calls != 1 {
		t.Fatalf("GDI factory calls = %d, want 1", gdiF.calls)
	}

	clk.advance(1999 * time.Millisecond) // too early to retry DXGI
	expectNext(t, c, b, swPart)
	if dxF.calls != 1 {
		t.Fatalf("DXGI retried after %v: calls = %d", 1999*time.Millisecond, dxF.calls)
	}

	clk.advance(time.Millisecond) // 2 s after the fallback: DXGI is tried
	expectNext(t, c, a, swPart)   // dx2 had nothing yet: GDI keeps capturing ...
	if dxF.calls != 2 || gdi.closed {
		t.Fatalf("DXGI calls = %d, GDI closed = %v; want 2, false", dxF.calls, gdi.closed)
	}
	expectNext(t, c, b, swFull) // ... until DXGI's first image, reported whole
	if !gdi.closed || dxF.calls != 2 {
		t.Fatalf("GDI closed = %v, DXGI calls = %d after DXGI delivered; want true, 2", gdi.closed, dxF.calls)
	}
	expectNext(t, c, a, swPart)

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if !dx2.closed {
		t.Fatal("Close did not close the active capturer")
	}
}

func TestSwitching_DXGIUnavailableUsesGDI(t *testing.T) {
	a := solid(128, 128, color.RGBA{1, 2, 3, 255})
	b := solid(128, 128, color.RGBA{4, 5, 6, 255})
	gdi := &fakeCap{rect: swRect, steps: []step{
		{img: a, dirty: swPart},
		{img: b, dirty: swPart},
		{img: a, dirty: swPart},
	}}
	dxF := &factories{}
	gdiF := &factories{queue: []*fakeCap{gdi}}
	clk := &testClock{t: time.Unix(1000, 0)}

	c, err := newSwitching(dxF.make, gdiF.make, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	expectNext(t, c, a, swFull)
	clk.advance(time.Second)
	expectNext(t, c, b, swPart)
	if dxF.calls != 1 {
		t.Fatalf("DXGI factory calls = %d, want 1", dxF.calls)
	}
	clk.advance(time.Second) // retry is due; it fails again: stay on GDI
	expectNext(t, c, a, swPart)
	if dxF.calls != 2 || gdiF.calls != 1 || gdi.closed {
		t.Fatalf("DXGI calls = %d, GDI calls = %d, GDI closed = %v; want 2, 1, false",
			dxF.calls, gdiF.calls, gdi.closed)
	}
	c.Close()
	if !gdi.closed {
		t.Fatal("Close did not close the GDI capturer")
	}
}

func TestSwitching_AnyDXGIErrorFallsBackToGDI(t *testing.T) {
	a := solid(128, 128, color.RGBA{1, 2, 3, 255})
	boom := errors.New("boom")
	clk := &testClock{t: time.Unix(1000, 0)}
	dx := &fakeCap{rect: swRect, steps: []step{{img: a, dirty: swPart}, {err: boom}}}
	// The failing DXGI call used 30 ms of the 100 ms budget.
	dx.onNext = func() {
		if dx.i == 1 {
			clk.advance(30 * time.Millisecond)
		}
	}
	gdiBoom := errors.New("gdi boom")
	gdi := &fakeCap{rect: swRect, steps: []step{{img: a, dirty: swPart}, {err: gdiBoom}}}
	dxF := &factories{queue: []*fakeCap{dx}}
	gdiF := &factories{queue: []*fakeCap{gdi}}
	c, err := newSwitching(dxF.make, gdiF.make, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	expectNext(t, c, a, swFull)
	expectNext(t, c, a, swFull) // generic DXGI error: GDI, whole image
	if !dx.closed || gdiF.calls != 1 {
		t.Fatalf("DXGI closed = %v, GDI calls = %d; want true, 1", dx.closed, gdiF.calls)
	}
	if want := []time.Duration{70 * time.Millisecond}; !reflect.DeepEqual(gdi.timeouts, want) {
		t.Fatalf("GDI got timeouts %v, want %v (the rest of the budget)", gdi.timeouts, want)
	}
	// GDI's own errors are the caller's business.
	if _, _, err := c.Next(100 * time.Millisecond); !errors.Is(err, gdiBoom) {
		t.Fatalf("err = %v, want the GDI error", err)
	}
}

func TestSwitching_UnsuitableOutputBacksOff(t *testing.T) {
	a := solid(128, 128, color.RGBA{1, 2, 3, 255})
	gdi := &fakeCap{rect: swRect, steps: []step{{img: a, dirty: swPart}}}
	dxF := &factories{err: fmt.Errorf("%w: rotated", errDXGIUnsuitable)}
	gdiF := &factories{queue: []*fakeCap{gdi}}
	clk := &testClock{t: time.Unix(1000, 0)}
	c, err := newSwitching(dxF.make, gdiF.make, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	expectNext(t, c, a, swFull)
	clk.advance(dxgiRetryUnsuitable - time.Millisecond)
	c.Next(time.Millisecond)
	if dxF.calls != 1 {
		t.Fatalf("unsuitable output retried before %v: calls = %d", dxgiRetryUnsuitable, dxF.calls)
	}
	clk.advance(time.Millisecond)
	c.Next(time.Millisecond)
	if dxF.calls != 2 {
		t.Fatalf("DXGI calls = %d after %v, want 2", dxF.calls, dxgiRetryUnsuitable)
	}
}

func TestSwitching_NoCapturerAtAll(t *testing.T) {
	clk := &testClock{t: time.Unix(1000, 0)}
	if _, err := newSwitching((&factories{}).make, (&factories{}).make, clk.now); err == nil {
		t.Fatal("newSwitching succeeded with both factories failing")
	}
}

// At the logon screen DXGI can often be created but not used: the trial's
// first Next fails. GDI must carry on undisturbed — same capturer, no
// whole-image resend — instead of being rebuilt every retry.
func TestSwitching_FailedDXGITrialKeepsGDI(t *testing.T) {
	a := solid(128, 128, color.RGBA{1, 2, 3, 255})
	b := solid(128, 128, color.RGBA{4, 5, 6, 255})
	gdi := &fakeCap{rect: swRect, steps: []step{
		{img: a, dirty: swPart},
		{img: b, dirty: swPart},
		{img: a, dirty: swPart},
		{img: b, dirty: swPart},
	}}
	clk := &testClock{t: time.Unix(1000, 0)}
	trial1 := &fakeCap{rect: swRect, steps: []step{{err: fmt.Errorf("acquire: %w", ErrAccessLost)}}}
	trial2 := &fakeCap{rect: swRect, steps: []step{{err: errors.New("boom")}}}
	// The failing trial used 30 ms of the 100 ms budget.
	trial1.onNext = func() { clk.advance(30 * time.Millisecond) }
	dxF := &factories{queue: []*fakeCap{trial1, trial2}}
	gdiF := &factories{queue: []*fakeCap{gdi}}
	// Start on GDI: the first DXGI creation fails.
	c, err := newSwitching(func() (Capturer, error) { dxF.calls++; return nil, errors.New("secure desktop") },
		gdiF.make, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	c.newDXGI = dxF.make // later creations succeed
	expectNext(t, c, a, swFull)

	clk.advance(dxgiRetry)
	expectNext(t, c, b, swPart) // trial failed: GDI's own dirty tiles, not a whole image
	if dxF.calls != 2 || !trial1.closed || gdi.closed || gdiF.calls != 1 {
		t.Fatalf("DXGI calls = %d, trial closed = %v, GDI closed = %v, GDI calls = %d; want 2, true, false, 1",
			dxF.calls, trial1.closed, gdi.closed, gdiF.calls)
	}
	if want := []time.Duration{100 * time.Millisecond, 70 * time.Millisecond}; !reflect.DeepEqual(gdi.timeouts, want) {
		t.Fatalf("GDI timeouts = %v, want %v (the rest of the budget)", gdi.timeouts, want)
	}

	clk.advance(dxgiRetry - 31*time.Millisecond) // the failed trial restarted the 2 s wait
	expectNext(t, c, a, swPart)
	if dxF.calls != 2 {
		t.Fatalf("DXGI retried too early: calls = %d", dxF.calls)
	}
	clk.advance(dxgiRetry)
	expectNext(t, c, b, swPart)
	if dxF.calls != 3 || !trial2.closed || gdi.closed || gdiF.calls != 1 {
		t.Fatalf("2nd trial: DXGI calls = %d, trial closed = %v, GDI closed = %v, GDI calls = %d",
			dxF.calls, trial2.closed, gdi.closed, gdiF.calls)
	}
}

func TestSwitching_UnsuitableTrialBacksOff(t *testing.T) {
	a := solid(128, 128, color.RGBA{1, 2, 3, 255})
	gdi := &fakeCap{rect: swRect, steps: []step{{img: a, dirty: swPart}}}
	trial := &fakeCap{rect: swRect, steps: []step{{err: fmt.Errorf("%w: access denied", errDXGIUnsuitable)}}}
	calls := 0
	mk := func() (Capturer, error) {
		calls++
		if calls == 2 {
			return trial, nil
		}
		return nil, errors.New("fake: unavailable")
	}
	clk := &testClock{t: time.Unix(1000, 0)}
	c, err := newSwitching(mk, (&factories{queue: []*fakeCap{gdi}}).make, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	expectNext(t, c, a, swFull)
	clk.advance(dxgiRetry)
	c.Next(time.Millisecond)
	if calls != 2 || !trial.closed {
		t.Fatalf("calls = %d, trial closed = %v", calls, trial.closed)
	}
	clk.advance(dxgiRetryUnsuitable - time.Millisecond)
	c.Next(time.Millisecond)
	if calls != 2 {
		t.Fatalf("retried before %v after an unsuitable trial: calls = %d", dxgiRetryUnsuitable, calls)
	}
	clk.advance(time.Millisecond)
	c.Next(time.Millisecond)
	if calls != 3 {
		t.Fatalf("calls = %d after %v, want 3", calls, dxgiRetryUnsuitable)
	}
}

func TestSwitching_CloseClosesPendingTrial(t *testing.T) {
	gdi := &fakeCap{rect: swRect}
	trial := &fakeCap{rect: swRect} // never delivers
	calls := 0
	mk := func() (Capturer, error) {
		calls++
		if calls == 2 {
			return trial, nil
		}
		return nil, errors.New("fake: unavailable")
	}
	clk := &testClock{t: time.Unix(1000, 0)}
	c, err := newSwitching(mk, (&factories{queue: []*fakeCap{gdi}}).make, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(dxgiRetry)
	c.Next(time.Millisecond)
	if trial.closed || gdi.closed {
		t.Fatal("pending trial or GDI closed early")
	}
	c.Close()
	if !trial.closed || !gdi.closed {
		t.Fatalf("Close: trial closed = %v, GDI closed = %v", trial.closed, gdi.closed)
	}
}

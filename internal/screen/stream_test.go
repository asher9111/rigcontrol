package screen

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"sync"
	"testing"
	"time"
)

// fakeClock hands out ticks under test control.
type fakeClock struct {
	ch   chan time.Time
	base time.Time
	n    int
}

func newFakeClock() *fakeClock {
	return &fakeClock{ch: make(chan time.Time), base: time.Unix(1000, 0)}
}

func (f *fakeClock) ticker(time.Duration) (<-chan time.Time, func()) { return f.ch, func() {} }

// tick delivers one tick d after the previous one; it returns once the loop
// has received it.
func (f *fakeClock) tick(t *testing.T, d time.Duration) {
	t.Helper()
	f.base = f.base.Add(d)
	select {
	case f.ch <- f.base:
	case <-time.After(5 * time.Second):
		t.Fatal("stream loop not receiving ticks")
	}
}

type step struct {
	img   *image.RGBA
	dirty []image.Rectangle
	err   error
}

// scriptCap replays steps, then reports "no change".
type scriptCap struct {
	rect  image.Rectangle
	steps []step
	i     int
	last  *image.RGBA
}

func (c *scriptCap) Rect() image.Rectangle { return c.rect }
func (c *scriptCap) Close() error          { return nil }
func (c *scriptCap) Next(time.Duration) (*image.RGBA, []image.Rectangle, error) {
	if c.i >= len(c.steps) {
		return nil, nil, nil
	}
	s := c.steps[c.i]
	c.i++
	return s.img, s.dirty, s.err
}

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

// sink collects written bytes; slowF delays every write that starts a frame.
type sink struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	slowF time.Duration
}

func (s *sink) Write(p []byte) (int, error) {
	if s.slowF > 0 && len(p) > 0 && p[0] == TypeFrame {
		time.Sleep(s.slowF)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *sink) msgs(t *testing.T) []Msg {
	t.Helper()
	s.mu.Lock()
	data := append([]byte(nil), s.buf.Bytes()...)
	s.mu.Unlock()
	r := NewReader(bytes.NewReader(data))
	var out []Msg
	for {
		m, err := r.Next()
		if err != nil {
			return out
		}
		out = append(out, m)
	}
}

func (s *sink) types(t *testing.T) string {
	var b []byte
	for _, m := range s.msgs(t) {
		b = append(b, m.Type)
	}
	return string(b)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

type run struct {
	cancel context.CancelFunc
	done   chan error
}

func start(c Capturer, o Options, s *sink, clk *fakeClock) *run {
	ctx, cancel := context.WithCancel(context.Background())
	r := &run{cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- stream(ctx, c, o, NewWriter(s), config{newTicker: clk.ticker}) }()
	return r
}

func (r *run) stop(t *testing.T) error {
	t.Helper()
	r.cancel()
	select {
	case err := <-r.done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not return after cancel")
		return nil
	}
}

var opts10 = Options{Monitor: 2, FPS: 10, Quality: QualitySharp}

func TestStream_HeaderFirst(t *testing.T) {
	c := &scriptCap{rect: image.Rect(-1920, 0, 0, 1080)}
	s := &sink{}
	r := start(c, opts10, s, newFakeClock())
	waitFor(t, "header", func() bool { return len(s.msgs(t)) >= 1 })
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	m := s.msgs(t)[0]
	if m.Type != TypeHeader || m.Header.Monitor != 2 || m.Header.Rect != c.rect {
		t.Fatalf("first message = %+v %+v", m, m.Header)
	}
}

func TestStream_FramesSequenceAndPixels(t *testing.T) {
	red := solid(64, 64, color.RGBA{255, 0, 0, 255})
	c := &scriptCap{rect: red.Bounds(), steps: []step{{red, []image.Rectangle{red.Bounds()}, nil}}}
	s := &sink{}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	clk.tick(t, 100*time.Millisecond)
	waitFor(t, "frame", func() bool { return len(s.msgs(t)) >= 2 })
	r.stop(t)
	f := s.msgs(t)[1]
	if f.Type != TypeFrame || f.Frame.Seq != 1 || len(f.Frame.Tiles) != 1 {
		t.Fatalf("got %+v", f)
	}
	img, err := png.Decode(bytes.NewReader(f.Frame.Tiles[0].Data))
	if err != nil {
		t.Fatal(err)
	}
	if got := color.RGBAModel.Convert(img.At(10, 10)); got != (color.RGBA{255, 0, 0, 255}) {
		t.Fatalf("pixel = %v", got)
	}
}

func TestStream_NothingWhileStill(t *testing.T) {
	c := &scriptCap{rect: image.Rect(0, 0, 64, 64)}
	s := &sink{}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	for i := 0; i < 25; i++ { // 2.5 s of virtual time
		clk.tick(t, 100*time.Millisecond)
	}
	waitFor(t, "keepalive", func() bool { return s.types(t) == "HK" })
	r.stop(t)
	if got := s.types(t); got != "HK" {
		t.Fatalf("messages = %q, want HK", got)
	}
}

func TestStream_SlowWriterSendsLatestOnly(t *testing.T) {
	const ticks = 20
	var steps []step
	var last *image.RGBA
	for i := 0; i < ticks; i++ {
		last = solid(64, 64, color.RGBA{uint8(i + 1), 0, 0, 255})
		steps = append(steps, step{last, []image.Rectangle{last.Bounds()}, nil})
	}
	c := &scriptCap{rect: last.Bounds(), steps: steps}
	s := &sink{slowF: 300 * time.Millisecond}
	clk := newFakeClock()
	started := time.Now()
	r := start(c, opts10, s, clk)
	for i := 0; i < ticks; i++ {
		clk.tick(t, 100*time.Millisecond)
	}
	want := uint8(ticks)
	var lastRed uint8
	waitFor(t, "last image sent", func() bool {
		msgs := s.msgs(t)
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Type == TypeFrame {
				img, err := png.Decode(bytes.NewReader(msgs[i].Frame.Tiles[0].Data))
				if err != nil {
					t.Fatal(err)
				}
				rr, _, _, _ := img.At(0, 0).RGBA()
				lastRed = uint8(rr >> 8)
				return lastRed == want
			}
		}
		return false
	})
	elapsed := time.Since(started)
	r.stop(t)
	frames := 0
	for _, m := range s.msgs(t) {
		if m.Type == TypeFrame {
			frames++
		}
	}
	if max := 1 + int(elapsed/(300*time.Millisecond)) + 1; frames > max || frames >= ticks {
		t.Fatalf("sent %d frames in %v for %d captures (max %d)", frames, elapsed, ticks, max)
	}
}

func TestStream_CancelReturnsNil(t *testing.T) {
	c := &scriptCap{rect: image.Rect(0, 0, 64, 64)}
	s := &sink{}
	r := start(c, opts10, s, newFakeClock())
	if err := r.stop(t); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

func TestStream_CaptureErrorWritesE(t *testing.T) {
	boom := errors.New("boom")
	c := &scriptCap{rect: image.Rect(0, 0, 64, 64), steps: []step{{err: boom}}}
	s := &sink{}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	clk.tick(t, 100*time.Millisecond)
	select {
	case err := <-r.done:
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not return")
	}
	msgs := s.msgs(t)
	last := msgs[len(msgs)-1]
	if last.Type != TypeError || last.Err.Code != "capture_failed" || last.Err.Message != "boom" {
		t.Fatalf("last = %+v %+v", last, last.Err)
	}
}

func TestOptions_Validate(t *testing.T) {
	for _, tc := range []struct {
		o  Options
		ok bool
	}{
		{Options{Monitor: 0, FPS: 5}, true},
		{Options{Monitor: 1, FPS: 10, Quality: QualitySharp}, true},
		{Options{Monitor: 0, FPS: 20, Quality: QualityFast}, true},
		{Options{Monitor: 0, FPS: 15}, false},
		{Options{Monitor: 0, FPS: 0}, false},
		{Options{Monitor: -1, FPS: 10}, false},
		{Options{Monitor: 0, FPS: 10, Quality: "ultra"}, false},
	} {
		if err := tc.o.Validate(); (err == nil) != tc.ok {
			t.Errorf("%+v: err = %v, want ok=%v", tc.o, err, tc.ok)
		}
	}
}

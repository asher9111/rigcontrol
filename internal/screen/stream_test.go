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

	"rigcontrol/internal/winutil"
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
	mu       sync.Mutex
	buf      bytes.Buffer
	slowF    time.Duration
	blockCtx context.Context // frame writes block until it is done
	failF    error           // frame writes fail with this
	blocked  chan struct{}   // closed when a frame write starts blocking
	once     sync.Once
	started  chan struct{} // closed when the first frame write starts (optional)
	startOne sync.Once
}

func (s *sink) Write(p []byte) (int, error) {
	if s.blockCtx != nil && len(p) > 0 && p[0] == TypeFrame {
		s.once.Do(func() { close(s.blocked) })
		<-s.blockCtx.Done()
		return 0, s.blockCtx.Err()
	}
	if s.failF != nil && len(p) > 0 && p[0] == TypeFrame {
		return 0, s.failF
	}
	if s.started != nil && len(p) > 0 && p[0] == TypeFrame {
		s.startOne.Do(func() { close(s.started) })
	}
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
	return startCtx(context.Background(), c, o, s, clk)
}

func startCtx(parent context.Context, c Capturer, o Options, s *sink, clk *fakeClock) *run {
	ctx, cancel := context.WithCancel(parent)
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
		{Options{Monitor: 0, FPS: 30, Quality: QualityBalanced}, true},
		{Options{Monitor: 0, FPS: 15}, false},
		{Options{Monitor: 0, FPS: 60}, false},
		{Options{Monitor: 0, FPS: 0}, false},
		{Options{Monitor: -1, FPS: 10}, false},
		{Options{Monitor: 0, FPS: 10, Quality: "ultra"}, false},
	} {
		if err := tc.o.Validate(); (err == nil) != tc.ok {
			t.Errorf("%+v: err = %v, want ok=%v", tc.o, err, tc.ok)
		}
	}
}

func oneTile(img *image.RGBA, r image.Rectangle) step { return step{img, []image.Rectangle{r}, nil} }

func TestStream_CancelUnblocksStalledWriter(t *testing.T) {
	img := solid(64, 64, color.RGBA{1, 2, 3, 255})
	c := &scriptCap{rect: img.Bounds(), steps: []step{oneTile(img, img.Bounds())}}
	ctx, cancel := context.WithCancel(context.Background())
	s := &sink{blockCtx: ctx, blocked: make(chan struct{})}
	clk := newFakeClock()
	r := startCtx(ctx, c, opts10, s, clk)
	r.cancel = cancel
	clk.tick(t, 100*time.Millisecond)
	select {
	case <-s.blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("sender never wrote a frame")
	}
	select {
	case err := <-r.done:
		t.Fatalf("returned while the writer was stalled: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := r.stop(t); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

func TestStream_SenderWriteErrorIsReturned(t *testing.T) {
	boom := errors.New("peer gone")
	img := solid(64, 64, color.RGBA{1, 2, 3, 255})
	c := &scriptCap{rect: img.Bounds(), steps: []step{oneTile(img, img.Bounds())}}
	s := &sink{failF: boom}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	clk.tick(t, 100*time.Millisecond)
	select {
	case err := <-r.done:
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		clk.tick(t, 100*time.Millisecond) // loop notices the sender error on its next select
		t.Fatal("stream did not return the write error")
	}
}

func TestStream_SlowWriterMergesDistinctRects(t *testing.T) {
	// Frame 1 occupies the slow writer; captures 2..4 each dirty a
	// different tile (in different 256 blocks, so they stay separate
	// regions), and the next frame must carry all three.
	base := solid(768, 64, color.RGBA{0, 0, 0, 255})
	var steps []step
	steps = append(steps, oneTile(base, image.Rect(0, 0, 64, 64)))
	var last *image.RGBA
	for i := 0; i < 3; i++ {
		last = solid(768, 64, color.RGBA{uint8(10 + i), 0, 0, 255})
		steps = append(steps, oneTile(last, image.Rect(i*256, 0, i*256+64, 64)))
	}
	c := &scriptCap{rect: base.Bounds(), steps: steps}
	s := &sink{slowF: 300 * time.Millisecond, started: make(chan struct{})}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	clk.tick(t, 100*time.Millisecond)
	<-s.started // frame 1 is now in flight
	for i := 0; i < 3; i++ {
		clk.tick(t, 100*time.Millisecond)
	}
	waitFor(t, "merged frame", func() bool {
		n := 0
		for _, m := range s.msgs(t) {
			if m.Type == TypeFrame {
				n++
			}
		}
		return n >= 2
	})
	r.stop(t)
	var frames []*Frame
	for _, m := range s.msgs(t) {
		if m.Type == TypeFrame {
			frames = append(frames, m.Frame)
		}
	}
	if len(frames) != 2 || len(frames[1].Tiles) != 3 {
		t.Fatalf("frames = %d, tiles in 2nd = %v", len(frames), frames)
	}
	for i, tl := range frames[1].Tiles {
		img, err := png.Decode(bytes.NewReader(tl.Data))
		if err != nil {
			t.Fatal(err)
		}
		if rr, _, _, _ := img.At(0, 0).RGBA(); uint8(rr>>8) != 10+2 {
			t.Errorf("tile %d red = %d, want newest image (12)", i, rr>>8)
		}
	}
}

func TestStream_NoDesktopTolerated(t *testing.T) {
	img := solid(64, 64, color.RGBA{9, 9, 9, 255})
	steps := make([]step, 0, 12)
	for i := 0; i < maxNoDesktop; i++ {
		steps = append(steps, step{err: winutil.ErrNoDesktop})
	}
	steps = append(steps, oneTile(img, img.Bounds()))
	c := &scriptCap{rect: img.Bounds(), steps: steps}
	s := &sink{}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	for i := 0; i < maxNoDesktop+1; i++ {
		clk.tick(t, 100*time.Millisecond)
	}
	waitFor(t, "frame after desktop switch", func() bool { return s.types(t) == "HF" })
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}

	// One more consecutive failure than tolerated is fatal.
	steps = steps[:0]
	for i := 0; i <= maxNoDesktop; i++ {
		steps = append(steps, step{err: winutil.ErrNoDesktop})
	}
	s2 := &sink{}
	clk2 := newFakeClock()
	r2 := start(&scriptCap{rect: img.Bounds(), steps: steps}, opts10, s2, clk2)
	for i := 0; i <= maxNoDesktop; i++ {
		clk2.tick(t, 100*time.Millisecond)
	}
	select {
	case err := <-r2.done:
		if !errors.Is(err, winutil.ErrNoDesktop) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream kept going")
	}
	if got := s2.types(t); got != "HE" {
		t.Fatalf("messages = %q, want HE", got)
	}
}

// The stream must encode exactly the image it was handed, even when the
// capturer later hands out more (ownership contract of Capturer.Next).
func TestStream_EncodesImageGiven(t *testing.T) {
	var imgs []*image.RGBA
	var steps []step
	for i := 0; i < 3; i++ {
		img := solid(64, 64, color.RGBA{uint8(50 * (i + 1)), 0, 0, 255})
		imgs = append(imgs, img)
		steps = append(steps, oneTile(img, img.Bounds()))
	}
	c := &scriptCap{rect: imgs[0].Bounds(), steps: steps}
	s := &sink{}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	for i := 0; i < 3; i++ {
		clk.tick(t, 100*time.Millisecond)
	}
	waitFor(t, "last frame", func() bool {
		msgs := s.msgs(t)
		if len(msgs) < 2 {
			return false
		}
		m := msgs[len(msgs)-1]
		if m.Type != TypeFrame {
			return false
		}
		img, err := png.Decode(bytes.NewReader(m.Frame.Tiles[0].Data))
		if err != nil {
			t.Fatal(err)
		}
		rr, _, _, _ := img.At(0, 0).RGBA()
		return uint8(rr>>8) == 150
	})
	r.stop(t)
	for i, img := range imgs {
		if img.Pix[0] != uint8(50*(i+1)) {
			t.Errorf("image %d was modified: %d", i, img.Pix[0])
		}
	}
}

// A full-screen change is sent as at most one region per 256×256 block (not
// one JPEG per 64×64 tile) and the regions reassemble into the image.
func TestStream_FullScreenGroupedInto256Regions(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for y := 0; y < 1080; y++ {
		for x := 0; x < 1920; x++ {
			o := img.PixOffset(x, y)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = uint8(x), uint8(y), uint8(x/256*16+y/256), 255
		}
	}
	c := &scriptCap{rect: img.Bounds(), steps: []step{{img, DiffTiles(nil, img, diffTile), nil}}}
	s := &sink{}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	clk.tick(t, 100*time.Millisecond)
	waitFor(t, "frame", func() bool { return len(s.msgs(t)) >= 2 })
	r.stop(t)
	f := s.msgs(t)[1].Frame
	if len(f.Tiles) > 40 {
		t.Fatalf("tiles = %d, want <= 40", len(f.Tiles))
	}
	area := 0
	for _, tl := range f.Tiles {
		if tl.W > 256 || tl.H > 256 {
			t.Fatalf("region %dx%d larger than 256", tl.W, tl.H)
		}
		area += tl.W * tl.H
		dec, err := png.Decode(bytes.NewReader(tl.Data))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []image.Point{{0, 0}, {tl.W - 1, tl.H - 1}, {tl.W / 2, tl.H / 3}} {
			got := color.RGBAModel.Convert(dec.At(dec.Bounds().Min.X+p.X, dec.Bounds().Min.Y+p.Y))
			want := img.RGBAAt(tl.X+p.X, tl.Y+p.Y)
			if got != want {
				t.Fatalf("tile at %d,%d pixel %v = %v, want %v", tl.X, tl.Y, p, got, want)
			}
		}
	}
	if area != 1920*1080 {
		t.Fatalf("covered area = %d", area)
	}
}

func TestStream_SinglePixelOneSmallRegion(t *testing.T) {
	prev := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	cur := image.NewRGBA(prev.Bounds())
	cur.Pix[cur.PixOffset(100, 70)] = 255
	c := &scriptCap{rect: cur.Bounds(), steps: []step{{cur, DiffTiles(prev, cur, diffTile), nil}}}
	s := &sink{}
	clk := newFakeClock()
	r := start(c, opts10, s, clk)
	clk.tick(t, 100*time.Millisecond)
	waitFor(t, "frame", func() bool { return len(s.msgs(t)) >= 2 })
	r.stop(t)
	f := s.msgs(t)[1].Frame
	if len(f.Tiles) != 1 {
		t.Fatalf("tiles = %d, want 1", len(f.Tiles))
	}
	if tl := f.Tiles[0]; tl.X != 64 || tl.Y != 64 || tl.W != 64 || tl.H != 64 {
		t.Fatalf("region = %+v, want the 64x64 tile at 64,64", tl)
	}
}

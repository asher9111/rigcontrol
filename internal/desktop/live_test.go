package desktop

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/clipboard"
	"rigcontrol/internal/screen"
)

// memDesktop is a concurrency-safe fake Desktop for the live tests.
type memDesktop struct {
	mu        sync.Mutex
	mons      []Monitor
	monErr    error
	thumb     *image.RGBA // what Thumbnail "captures"
	thumbRect Rect
	gotThumb  [2]int // monitor, maxw
	inputs    []InputEvent
	// releaseDelay slows keyup/mouseup down, so a test can tell whether
	// someone waited for the release.
	releaseDelay time.Duration
}

func (f *memDesktop) Monitors(context.Context) ([]Monitor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Monitor(nil), f.mons...), f.monErr
}

func (f *memDesktop) setMonitors(m []Monitor, err error) {
	f.mu.Lock()
	f.mons, f.monErr = m, err
	f.mu.Unlock()
}

func (f *memDesktop) Screenshot(context.Context, int) ([]byte, Rect, error) {
	return nil, Rect{}, errors.New("memDesktop: no screenshots")
}

func (f *memDesktop) Thumbnail(_ context.Context, monitor, maxw int) ([]byte, Rect, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gotThumb = [2]int{monitor, maxw}
	b, err := encodeThumbnail(f.thumb, maxw)
	return b, f.thumbRect, err
}

func (f *memDesktop) Input(_ context.Context, ev InputEvent) error {
	if ev.Kind == "keyup" || ev.Kind == "mouseup" {
		f.mu.Lock()
		d := f.releaseDelay
		f.mu.Unlock()
		time.Sleep(d)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, ev)
	return nil
}

func (f *memDesktop) events() []InputEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]InputEvent(nil), f.inputs...)
}

// waitEvents waits until the desktop has received at least n events.
func (f *memDesktop) waitEvents(t *testing.T, n int) []InputEvent {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ev := f.events()
		if len(ev) >= n {
			return ev
		}
		if time.Now().After(deadline) {
			t.Fatalf("desktop got %d events, want %d: %+v", len(ev), n, ev)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type fakeFrame struct {
	img   *image.RGBA
	dirty []image.Rectangle
}

// fakeCapturer hands out the frames pushed to it and records misuse:
// Close while Next runs, or Next after Close.
type fakeCapturer struct {
	rect   image.Rectangle
	frames chan fakeFrame
	closed chan struct{}

	mu      sync.Mutex
	inNext  bool
	isDone  bool
	misused bool
}

func newFakeCapturer(rect image.Rectangle) *fakeCapturer {
	return &fakeCapturer{rect: rect, frames: make(chan fakeFrame, 8), closed: make(chan struct{})}
}

func (c *fakeCapturer) Rect() image.Rectangle { return c.rect }

func (c *fakeCapturer) Next(timeout time.Duration) (*image.RGBA, []image.Rectangle, error) {
	c.mu.Lock()
	if c.isDone {
		c.misused = true
	}
	c.inNext = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.inNext = false; c.mu.Unlock() }()
	select {
	case f := <-c.frames:
		return f.img, f.dirty, nil
	case <-time.After(timeout):
		return nil, nil, nil
	}
}

func (c *fakeCapturer) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inNext || c.isDone {
		c.misused = true
	}
	if !c.isDone {
		c.isDone = true
		close(c.closed)
	}
	return nil
}

// waitClosed waits for Close and fails on misuse.
func (c *fakeCapturer) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-c.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("capturer was not closed")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.misused {
		t.Fatal("capturer closed during Next, twice, or used after Close")
	}
}

// fakeOpener records what the stream asked to capture.
type fakeOpener struct {
	mu      sync.Mutex
	c       *fakeCapturer
	monitor int
	rect    image.Rectangle
	opened  int
}

func (o *fakeOpener) open(monitor int, rect image.Rectangle) (screen.Capturer, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.monitor, o.rect = monitor, rect
	o.opened++
	o.c = newFakeCapturer(rect)
	return o.c, nil
}

func (o *fakeOpener) capturer() *fakeCapturer {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.c
}

type fakeClipboard struct {
	mu     sync.Mutex
	text   string
	getErr error
}

func (c *fakeClipboard) Get() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text, c.getErr
}

func (c *fakeClipboard) Set(s string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(s) > clipboard.MaxBytes {
		return clipboard.ErrTooLarge
	}
	c.text = s
	return nil
}

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

var twoMonitors = []Monitor{
	{Index: 0, Rect: Rect{X: 0, Y: 0, W: 1920, H: 1080}, Primary: true},
	{Index: 1, Rect: Rect{X: -1280, Y: 0, W: 1280, H: 1024}},
}

// nextMsg returns the next non-keepalive message.
func nextMsg(t *testing.T, r *screen.Reader) screen.Msg {
	t.Helper()
	for {
		m, err := r.Next()
		if err != nil {
			t.Fatalf("reading the stream: %v", err)
		}
		if m.Type != screen.TypeKeepalive {
			return m
		}
	}
}

// checkStream reads the header and one frame carrying dirty.
func checkStream(t *testing.T, rd *screen.Reader, wantRect image.Rectangle, monitor int, dirty []image.Rectangle) {
	t.Helper()
	m := nextMsg(t, rd)
	if m.Type != screen.TypeHeader || m.Header.Rect != wantRect || m.Header.Monitor != monitor {
		t.Fatalf("first message = %q %+v, want header %v monitor %d", m.Type, m.Header, wantRect, monitor)
	}
	m = nextMsg(t, rd)
	if m.Type != screen.TypeFrame {
		t.Fatalf("second message = %q, want a frame", m.Type)
	}
	var got []image.Rectangle
	for _, tl := range m.Frame.Tiles {
		got = append(got, image.Rect(tl.X, tl.Y, tl.X+tl.W, tl.Y+tl.H))
	}
	if !reflect.DeepEqual(got, dirty) {
		t.Fatalf("frame tiles = %v, want %v", got, dirty)
	}
}

func TestLocalStream_RoundTripAndClose(t *testing.T) {
	d := &memDesktop{mons: twoMonitors}
	op := &fakeOpener{}
	l := &procLive{d: d, open: op.open, clip: &fakeClipboard{}}
	rc, err := l.Stream(context.Background(), screen.Options{Monitor: 1, FPS: 20, Quality: screen.QualitySharp})
	if err != nil {
		t.Fatal(err)
	}
	want := image.Rect(-1280, 0, 0, 1024)
	if op.rect != want || op.monitor != 1 {
		t.Fatalf("opened monitor %d rect %v, want 1 %v", op.monitor, op.rect, want)
	}
	// Tiles in different 256×256 blocks stay separate regions.
	dirty := []image.Rectangle{image.Rect(0, 0, 64, 64), image.Rect(384, 320, 448, 384)}
	op.capturer().frames <- fakeFrame{solid(1280, 1024, color.RGBA{200, 10, 10, 255}), dirty}
	checkStream(t, screen.NewReader(rc), want, 1, dirty)
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	op.capturer().waitClosed(t)
}

func TestLocalStream_CancelClosesCapturer(t *testing.T) {
	d := &memDesktop{mons: twoMonitors}
	op := &fakeOpener{}
	l := &procLive{d: d, open: op.open, clip: &fakeClipboard{}}
	ctx, cancel := context.WithCancel(context.Background())
	rc, err := l.Stream(ctx, screen.Options{Monitor: 0, FPS: 20})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	// Nobody reads: the header write is blocked in the pipe. Cancelling
	// must still end the stream and close the capturer.
	cancel()
	op.capturer().waitClosed(t)
}

func TestLocalStream_BadRequests(t *testing.T) {
	d := &memDesktop{mons: twoMonitors}
	op := &fakeOpener{}
	l := &procLive{d: d, open: op.open, clip: &fakeClipboard{}}
	ctx := context.Background()
	if _, err := l.Stream(ctx, screen.Options{Monitor: 2, FPS: 10}); err == nil || !strings.Contains(err.Error(), "monitor 2") {
		t.Fatalf("unknown monitor err = %v", err)
	}
	if _, err := l.Stream(ctx, screen.Options{Monitor: 0, FPS: 7}); err == nil {
		t.Fatal("fps 7 accepted")
	}
	d.setMonitors(nil, fmt.Errorf("switch: %w", ErrNoDesktop))
	if _, err := l.Stream(ctx, screen.Options{Monitor: 0}); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("no desktop err = %v", err)
	}
	if op.opened != 0 {
		t.Fatalf("a capturer was opened for a bad request")
	}
}

func TestLocalStream_DisplayChangeEndsStream(t *testing.T) {
	defer func(old time.Duration) { displayCheckEvery = old }(displayCheckEvery)
	displayCheckEvery = 20 * time.Millisecond
	d := &memDesktop{mons: twoMonitors}
	op := &fakeOpener{}
	l := &procLive{d: d, open: op.open, clip: &fakeClipboard{}}
	rc, err := l.Stream(context.Background(), screen.Options{Monitor: 0, FPS: 20})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	rd := screen.NewReader(rc)
	if m := nextMsg(t, rd); m.Type != screen.TypeHeader {
		t.Fatalf("first message %q", m.Type)
	}
	d.setMonitors([]Monitor{{Index: 0, Rect: Rect{W: 2560, H: 1440}, Primary: true}}, nil)
	m := nextMsg(t, rd)
	if m.Type != screen.TypeError || !strings.Contains(m.Err.Message, "display") {
		t.Fatalf("after a mode change got %q %+v, want an error message about the display", m.Type, m.Err)
	}
	op.capturer().waitClosed(t)
}

func TestLocalInputStream_CloseReleasesHeld(t *testing.T) {
	d := &memDesktop{}
	l := &procLive{d: d, open: (&fakeOpener{}).open, clip: &fakeClipboard{}}
	w, err := l.InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, `{"kind":"keydown","scan":42}`+"\n\n")
	_, _ = io.WriteString(w, `{"kind":"mousedown","button":"left","x":5,"y":6}`+"\r\n")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// Close returns once the far end has released everything.
	want := []InputEvent{
		{Kind: "keydown", Scan: 42},
		{Kind: "mousedown", Button: "left", X: 5, Y: 6},
		{Kind: "keyup", Scan: 42},
		{Kind: "mouseup", Button: "left", X: 5, Y: 6},
	}
	if got := d.events(); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %+v, want %+v", got, want)
	}
}

func TestLocalInputStream_CancelReleasesHeld(t *testing.T) {
	d := &memDesktop{}
	l := &procLive{d: d, open: (&fakeOpener{}).open, clip: &fakeClipboard{}}
	ctx, cancel := context.WithCancel(context.Background())
	w, err := l.InputStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, _ = io.WriteString(w, `{"kind":"keydown","scan":29}`+"\n")
	d.waitEvents(t, 1)
	cancel()
	got := d.waitEvents(t, 2)
	if got[1] != (InputEvent{Kind: "keyup", Scan: 29}) {
		t.Fatalf("after cancel got %+v, want keyup 29", got[1])
	}
	if _, err := io.WriteString(w, `{"kind":"move"}`+"\n"); err == nil {
		t.Fatal("write after the session ended succeeded")
	}
}

func TestLocalInputStream_BadLinesEndSession(t *testing.T) {
	for name, line := range map[string]string{
		"oversized": `{"kind":"type","text":"` + strings.Repeat("a", 65<<10) + `"}`,
		"not json":  `{"kind":`,
	} {
		t.Run(name, func(t *testing.T) {
			d := &memDesktop{}
			l := &procLive{d: d, open: (&fakeOpener{}).open, clip: &fakeClipboard{}}
			w, err := l.InputStream(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			_, _ = io.WriteString(w, `{"kind":"keydown","scan":42}`+"\n")
			_, _ = io.WriteString(w, line+"\n")
			got := d.waitEvents(t, 2)
			if len(got) != 2 || got[1] != (InputEvent{Kind: "keyup", Scan: 42}) {
				t.Fatalf("events = %+v, want keydown then the release", got)
			}
			if _, err := io.WriteString(w, `{"kind":"move"}`+"\n"); err == nil {
				t.Fatal("write after the session ended succeeded")
			}
		})
	}
}

func TestLocalClipboard(t *testing.T) {
	clip := &fakeClipboard{}
	l := &procLive{d: &memDesktop{}, open: (&fakeOpener{}).open, clip: clip}
	ctx := context.Background()
	if err := l.ClipboardSet(ctx, "héllo"); err != nil {
		t.Fatal(err)
	}
	if got, err := l.ClipboardGet(ctx); err != nil || got != "héllo" {
		t.Fatalf("ClipboardGet = %q, %v", got, err)
	}
}

func TestStreamOptionsFromQuery(t *testing.T) {
	o, err := StreamOptionsFromQuery(url.Values{})
	if err != nil || o != (screen.Options{Monitor: 0, FPS: 10, Quality: screen.QualityBalanced}) {
		t.Fatalf("defaults = %+v, %v", o, err)
	}
	in := screen.Options{Monitor: 2, FPS: 20, Quality: screen.QualitySharp}
	if o, err := StreamOptionsFromQuery(StreamQuery(in)); err != nil || o != in {
		t.Fatalf("round trip = %+v, %v", o, err)
	}
	for _, q := range []string{"monitor=-1", "monitor=x", "fps=7", "fps=ten", "quality=ultra"} {
		v, _ := url.ParseQuery(q)
		if _, err := StreamOptionsFromQuery(v); err == nil {
			t.Errorf("%s accepted", q)
		}
	}
}

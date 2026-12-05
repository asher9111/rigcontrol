package viewer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/desktop"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/screen"
	"rigcontrol/internal/service"
	"rigcontrol/internal/testenv"
)

// monDesktop is fakeDesktop with a chosen monitor layout.
type monDesktop struct {
	fakeDesktop
	mons []desktop.Monitor
}

func (d monDesktop) Monitors(context.Context) ([]desktop.Monitor, error) { return d.mons, nil }

var twoMonitors = []desktop.Monitor{
	{Index: 0, Rect: desktop.Rect{W: 1920, H: 1080}, Primary: true},
	{Index: 1, Rect: desktop.Rect{X: -3840, W: 3840, H: 2160}},
}

// fakeIn records the JSON lines written to one input stream.
type fakeIn struct {
	mu     sync.Mutex
	buf    []byte
	evs    []desktop.InputEvent
	closed bool
	fail   bool // every Write fails
}

func (f *fakeIn) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return 0, errors.New("fake input broke")
	}
	f.buf = append(f.buf, p...)
	for {
		i := bytes.IndexByte(f.buf, '\n')
		if i < 0 {
			break
		}
		var ev desktop.InputEvent
		if err := json.Unmarshal(f.buf[:i], &ev); err != nil {
			return 0, err
		}
		f.evs = append(f.evs, ev)
		f.buf = f.buf[i+1:]
	}
	return len(p), nil
}

func (f *fakeIn) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeIn) events() []desktop.InputEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]desktop.InputEvent(nil), f.evs...)
}

func (f *fakeIn) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// fakeLive is a desktop.Live that streams fixed bytes and records input and
// clipboard traffic; it touches no real screen, input or clipboard.
type fakeLive struct {
	stream []byte

	mu        sync.Mutex
	ins       []*fakeIn
	failFirst bool // the first input stream fails every write
	clip      string
}

func (l *fakeLive) Stream(context.Context, screen.Options) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(l.stream)), nil
}

func (l *fakeLive) InputStream(context.Context) (io.WriteCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	in := &fakeIn{fail: l.failFirst && len(l.ins) == 0}
	l.ins = append(l.ins, in)
	return in, nil
}

func (l *fakeLive) ClipboardGet(context.Context) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.clip, nil
}

func (l *fakeLive) ClipboardSet(_ context.Context, s string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clip = s
	return nil
}

func (l *fakeLive) inputs() []*fakeIn {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*fakeIn(nil), l.ins...)
}

func (l *fakeLive) clipText() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.clip
}

// fakeClip is an injected local clipboard.
type fakeClip struct {
	mu   sync.Mutex
	text string
}

func (c *fakeClip) Get() (string, error) { c.mu.Lock(); defer c.mu.Unlock(); return c.text, nil }
func (c *fakeClip) Set(s string) error   { c.mu.Lock(); defer c.mu.Unlock(); c.text = s; return nil }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// liveServer starts a node with fl and two monitors, and a viewer server on it.
func liveServer(t *testing.T, fl *fakeLive, clip LocalClipboard) (*Server, string, *http.Cookie) {
	t.Helper()
	n := testenv.StartNode(t, "astrorig", service.WithDesktop(monDesktop{mons: twoMonitors}), service.WithLive(fl))
	s, u, _, _ := startServerWith(t, n.Cfg, func(o *Options) { o.Clipboard = clip })
	base, cookie := session(t, u)
	return s, base, cookie
}

func TestMapNormalized_MultiMonitor(t *testing.T) {
	r := desktop.Rect{X: -3840, Y: 0, W: 3840, H: 2160}
	near := func(a, b int) bool { return a-b <= 1 && b-a <= 1 }
	cases := []struct {
		nx, ny float64
		x, y   int
		exact  bool
	}{
		{0, 0, -3840, 0, true},
		{1, 1, -1, 2159, true},
		{0.5, 0.5, -1920, 1080, false},
		{-0.2, 1.7, -3840, 2159, true}, // clamped
	}
	for _, c := range cases {
		x, y := MapNormalized(c.nx, c.ny, r)
		if c.exact && (x != c.x || y != c.y) || !near(x, c.x) || !near(y, c.y) {
			t.Errorf("MapNormalized(%v,%v) = (%d,%d), want (%d,%d)", c.nx, c.ny, x, y, c.x, c.y)
		}
	}
}

func TestSession_StreamPassthrough(t *testing.T) {
	var b bytes.Buffer
	w := screen.NewWriter(&b)
	_ = w.Header(screen.Header{Rect: image.Rect(0, 0, 1920, 1080)})
	_ = w.Frame(screen.Frame{Seq: 1, Tiles: []screen.Tile{{X: 0, Y: 0, W: 2, H: 2, Format: screen.FormatPNG, Data: []byte("not really a png")}}})
	_ = w.Keepalive()
	fl := &fakeLive{stream: b.Bytes()}
	_, base, cookie := liveServer(t, fl, &fakeClip{})

	resp, body := do(t, "GET", base+"/api/m/astrorig/stream?monitor=0&fps=5&quality=fast", cookie, "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-rc-frames" {
		t.Fatalf("%d %q %.80q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if body != b.String() {
		t.Fatalf("stream changed in transit: got %d bytes, want %d", len(body), b.Len())
	}
	if resp, _ := do(t, "GET", base+"/api/m/astrorig/stream?fps=7", cookie, "", nil); resp.StatusCode != 400 {
		t.Fatalf("bad fps: %d", resp.StatusCode)
	}
}

func TestSession_InputMapsAndForwards(t *testing.T) {
	fl := &fakeLive{}
	_, base, cookie := liveServer(t, fl, &fakeClip{})
	hdr := map[string]string{"Origin": base}
	post := func(body string) (*http.Response, string) {
		return do(t, "POST", base+"/api/m/astrorig/input", cookie, body, hdr)
	}
	// Invalid batches are refused whole and open nothing.
	for _, b := range []string{
		`{"monitor":5,"events":[{"kind":"move","nx":0,"ny":0}]}`,
		`{"monitor":0,"events":[{"kind":"type","text":"x"}]}`,
		`{"monitor":0,"events":[{"kind":"mousedown","nx":0,"ny":0,"button":"thumb"}]}`,
		`{"monitor":0,"events":[{"kind":"keydown"}]}`,
		`{"monitor":0,"events":[{"kind":"scroll","nx":0,"ny":0}]}`,
		`nope`,
	} {
		if resp, body := post(b); resp.StatusCode != 400 {
			t.Fatalf("%s: %d %s", b, resp.StatusCode, body)
		}
	}
	if n := len(fl.inputs()); n != 0 {
		t.Fatalf("invalid batches opened %d input streams", n)
	}

	if resp, body := post(`{"monitor":1,"events":[{"kind":"move","nx":0,"ny":0},{"kind":"mousedown","nx":1,"ny":1,"button":"left"}]}`); resp.StatusCode != 200 {
		t.Fatalf("batch 1: %d %s", resp.StatusCode, body)
	}
	if resp, body := post(`{"monitor":0,"events":[{"kind":"mouseup","nx":0.5,"ny":0.5,"button":"left"},{"kind":"keydown","scan":29,"ext":true},{"kind":"keyup","scan":29,"ext":true},{"kind":"scroll","nx":0,"ny":0,"delta":-1}]}`); resp.StatusCode != 200 {
		t.Fatalf("batch 2: %d %s", resp.StatusCode, body)
	}
	want := []desktop.InputEvent{
		{Kind: "move", X: -3840, Y: 0},
		{Kind: "mousedown", X: -1, Y: 2159, Button: "left"},
		{Kind: "mouseup", X: 960, Y: 540, Button: "left"},
		{Kind: "keydown", Scan: 29, Ext: true},
		{Kind: "keyup", Scan: 29, Ext: true},
		{Kind: "scroll", X: 0, Y: 0, Delta: -1},
	}
	waitFor(t, "6 events", func() bool { ins := fl.inputs(); return len(ins) == 1 && len(ins[0].events()) >= len(want) })
	if ins := fl.inputs(); len(ins) != 1 {
		t.Fatalf("%d input streams, want 1", len(ins))
	}
	got := fl.inputs()[0].events()
	if len(got) != len(want) {
		t.Fatalf("events %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// input/close ends the node's input stream; the next batch opens a new one.
	if resp, body := do(t, "POST", base+"/api/m/astrorig/input/close", cookie, "", hdr); resp.StatusCode != 200 {
		t.Fatalf("close: %d %s", resp.StatusCode, body)
	}
	waitFor(t, "input stream closed", fl.inputs()[0].isClosed)
	if resp, body := post(`{"monitor":0,"events":[{"kind":"move","nx":0,"ny":0}]}`); resp.StatusCode != 200 {
		t.Fatalf("batch 3: %d %s", resp.StatusCode, body)
	}
	waitFor(t, "second input stream", func() bool { ins := fl.inputs(); return len(ins) == 2 && len(ins[1].events()) == 1 })
}

func TestSession_InputReopensAfterWriteError(t *testing.T) {
	fl := &fakeLive{failFirst: true}
	_, base, cookie := liveServer(t, fl, &fakeClip{})
	hdr := map[string]string{"Origin": base}
	batch := `{"monitor":0,"events":[{"kind":"keydown","scan":30},{"kind":"keyup","scan":30}]}`
	_, _ = do(t, "POST", base+"/api/m/astrorig/input", cookie, batch, hdr)
	waitFor(t, "first stream ended by the node", func() bool { ins := fl.inputs(); return len(ins) == 1 && ins[0].isClosed() })
	// The break surfaces on a later write as an error reply...
	failed := false
	for i := 0; i < 50 && !failed; i++ {
		resp, _ := do(t, "POST", base+"/api/m/astrorig/input", cookie, batch, hdr)
		failed = resp.StatusCode == http.StatusBadGateway
		if !failed {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !failed {
		t.Fatal("a broken input stream never reported an error")
	}
	// ...and the next batch goes out on a fresh stream.
	if resp, body := do(t, "POST", base+"/api/m/astrorig/input", cookie, batch, hdr); resp.StatusCode != 200 {
		t.Fatalf("after reopen: %d %s", resp.StatusCode, body)
	}
	waitFor(t, "events on the second stream", func() bool { ins := fl.inputs(); return len(ins) == 2 && len(ins[1].events()) == 2 })
}

func TestSession_CloseEndsRemoteInput(t *testing.T) {
	fl := &fakeLive{}
	s, base, cookie := liveServer(t, fl, &fakeClip{})
	if resp, body := do(t, "POST", base+"/api/m/astrorig/input", cookie, `{"monitor":0,"events":[{"kind":"keydown","scan":42}]}`, map[string]string{"Origin": base}); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	waitFor(t, "keydown at the node", func() bool { ins := fl.inputs(); return len(ins) == 1 && len(ins[0].events()) == 1 })
	if ins := fl.inputs(); ins[0].isClosed() {
		t.Fatal("input stream closed before the server")
	}
	_ = s.Close()
	waitFor(t, "input stream closed by server Close", fl.inputs()[0].isClosed)
}

func TestSession_ClipboardPushPull(t *testing.T) {
	fl := &fakeLive{clip: "from the rig"}
	lc := &fakeClip{text: "from here"}
	_, base, cookie := liveServer(t, fl, lc)
	hdr := map[string]string{"Origin": base}
	if resp, body := do(t, "POST", base+"/api/m/astrorig/clipboard/push", cookie, "", hdr); resp.StatusCode != 200 {
		t.Fatalf("push: %d %s", resp.StatusCode, body)
	}
	if got := fl.clipText(); got != "from here" {
		t.Fatalf("rig clipboard %q", got)
	}
	_ = fl.ClipboardSet(context.Background(), "rig again")
	if resp, body := do(t, "POST", base+"/api/m/astrorig/clipboard/pull", cookie, "", hdr); resp.StatusCode != 200 {
		t.Fatalf("pull: %d %s", resp.StatusCode, body)
	}
	if got, _ := lc.Get(); got != "rig again" {
		t.Fatalf("local clipboard %q", got)
	}
	// An empty clipboard never wipes the other side.
	_ = lc.Set("")
	if resp, _ := do(t, "POST", base+"/api/m/astrorig/clipboard/push", cookie, "", hdr); resp.StatusCode != 200 {
		t.Fatalf("empty push: %d", resp.StatusCode)
	}
	if got := fl.clipText(); got != "rig again" {
		t.Fatalf("empty push changed the rig clipboard to %q", got)
	}
}

func TestSAS_NotServiceMessage(t *testing.T) {
	status, code, msg := sasError("astrorig", &peerapi.Error{Status: 503, Code: "not_service", Message: "x"})
	if status != 503 || code != "not_service" || msg != "Ctrl+Alt+Del needs the installed RigControl service on astrorig" {
		t.Fatalf("%d %s %q", status, code, msg)
	}
	if status, code, _ := sasError("astrorig", errors.New("pipe broke")); status != 502 || code != "node_down" {
		t.Fatalf("other error: %d %s", status, code)
	}
	if status, code, _ := sasError("astrorig", &peerapi.Error{Status: 503, Code: "unavailable", Message: "no console"}); status != 502 || code != "unavailable" {
		t.Fatalf("peer error: %d %s", status, code)
	}
}

func TestFrameTracker_SeesErrorEnd(t *testing.T) {
	var b bytes.Buffer
	w := screen.NewWriter(&b)
	_ = w.Header(screen.Header{Rect: image.Rect(0, 0, 8, 8)})
	_ = w.Frame(screen.Frame{Seq: 1, Tiles: []screen.Tile{{W: 1, H: 1, Format: screen.FormatJPEG, Data: []byte("EEEEE")}}})
	_ = w.Keepalive()
	whole := b.Bytes()
	_ = w.Error("capture_failed", "gone")
	withErr := b.Bytes()
	for _, step := range []int{1, 3, 7, 1000} {
		var tr frameTracker
		for p := whole; len(p) > 0; p = p[min(step, len(p)):] {
			tr.feed(p[:min(step, len(p))])
		}
		if tr.last != screen.TypeKeepalive {
			t.Fatalf("step %d: last %q", step, tr.last)
		}
		tr = frameTracker{}
		for p := withErr; len(p) > 0; p = p[min(step, len(p)):] {
			tr.feed(p[:min(step, len(p))])
		}
		if tr.last != screen.TypeError {
			t.Fatalf("step %d: last %q, want E", step, tr.last)
		}
	}
}

// countDesktop has a monitor layout that can change and counts Monitors calls
// (the node's SysInfo asks it once per call).
type countDesktop struct {
	fakeDesktop
	mu    sync.Mutex
	mons  []desktop.Monitor
	calls int
}

func (d *countDesktop) Monitors(context.Context) ([]desktop.Monitor, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	return append([]desktop.Monitor(nil), d.mons...), nil
}

func (d *countDesktop) set(mons []desktop.Monitor) { d.mu.Lock(); d.mons = mons; d.mu.Unlock() }
func (d *countDesktop) n() int                     { d.mu.Lock(); defer d.mu.Unlock(); return d.calls }

func TestSession_StreamErrorRefreshesRects(t *testing.T) {
	var b bytes.Buffer
	w := screen.NewWriter(&b)
	_ = w.Header(screen.Header{Rect: image.Rect(0, 0, 1920, 1080)})
	_ = w.Error("capture_failed", "the display layout changed")
	fl := &fakeLive{stream: b.Bytes()}
	cd := &countDesktop{mons: twoMonitors}
	n := testenv.StartNode(t, "astrorig", service.WithDesktop(cd), service.WithLive(fl))
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	hdr := map[string]string{"Origin": base}
	move := `{"monitor":0,"events":[{"kind":"move","nx":0,"ny":0}]}`

	c0 := cd.n()
	for i := 0; i < 2; i++ {
		if resp, body := do(t, "POST", base+"/api/m/astrorig/input", cookie, move, hdr); resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
	}
	if got := cd.n() - c0; got != 1 {
		t.Fatalf("%d SysInfo calls for two batches, want 1 (cached)", got)
	}
	cd.set([]desktop.Monitor{{Index: 0, Rect: desktop.Rect{X: 100, Y: 50, W: 1280, H: 720}, Primary: true}})
	if resp, body := do(t, "GET", base+"/api/m/astrorig/stream?monitor=0", cookie, "", nil); resp.StatusCode != 200 || body != b.String() {
		t.Fatalf("stream: %d %q", resp.StatusCode, body)
	}
	if resp, body := do(t, "POST", base+"/api/m/astrorig/input", cookie, move, hdr); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	waitFor(t, "third move", func() bool { ins := fl.inputs(); return len(ins) == 1 && len(ins[0].events()) == 3 })
	if ev := fl.inputs()[0].events()[2]; ev.X != 100 || ev.Y != 50 {
		t.Fatalf("after the stream's 'E' the old rect was still used: %+v", ev)
	}
}

func TestSession_KeyBatchesNeedNoRect(t *testing.T) {
	fl := &fakeLive{}
	_, base, cookie := liveServer(t, fl, &fakeClip{})
	hdr := map[string]string{"Origin": base}
	// Key events never depend on the monitor: a keyup must not get lost.
	if resp, body := do(t, "POST", base+"/api/m/astrorig/input", cookie, `{"monitor":99,"events":[{"kind":"keydown","scan":42},{"kind":"keyup","scan":42}]}`, hdr); resp.StatusCode != 200 {
		t.Fatalf("key-only batch: %d %s", resp.StatusCode, body)
	}
	// With a monitor that can't be resolved, the pointer events go but the keys still do.
	if resp, _ := do(t, "POST", base+"/api/m/astrorig/input", cookie, `{"monitor":99,"events":[{"kind":"move","nx":0,"ny":0},{"kind":"keyup","scan":30}]}`, hdr); resp.StatusCode != 400 {
		t.Fatalf("mixed batch on a missing monitor: %d", resp.StatusCode)
	}
	waitFor(t, "3 key events", func() bool { ins := fl.inputs(); return len(ins) == 1 && len(ins[0].events()) == 3 })
	want := []desktop.InputEvent{{Kind: "keydown", Scan: 42}, {Kind: "keyup", Scan: 42}, {Kind: "keyup", Scan: 30}}
	for i, ev := range fl.inputs()[0].events() {
		if ev != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, ev, want[i])
		}
	}
}

func TestSession_SASRoute(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	resp, body := do(t, "POST", base+"/api/m/astrorig/sas", cookie, "", map[string]string{"Origin": base})
	if resp.StatusCode != 503 || !strings.Contains(body, `"not_service"`) || !strings.Contains(body, "Ctrl+Alt+Del needs the installed RigControl service on astrorig") {
		t.Fatalf("not the service: %d %s", resp.StatusCode, body)
	}
	sent := make(chan struct{}, 1)
	n2 := testenv.StartNode(t, "svcrig", service.WithSAS(func() error { sent <- struct{}{}; return nil }))
	_, u2, _, _ := startServer(t, n2.Cfg, true)
	base2, cookie2 := session(t, u2)
	if resp, body := do(t, "POST", base2+"/api/m/svcrig/sas", cookie2, "", map[string]string{"Origin": base2}); resp.StatusCode != 200 {
		t.Fatalf("service: %d %s", resp.StatusCode, body)
	}
	select {
	case <-sent:
	default:
		t.Fatal("SAS not sent")
	}
}

package peerapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/clipboard"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/screen"
)

// fakeLive is a desktop.Live: Stream sends a header and one frame, then
// holds the stream open until finish is closed.
type fakeLive struct {
	finish chan struct{}

	mu      sync.Mutex
	gotOpts screen.Options
	clip    string
	clipErr error
	in      *fakeInput
	inErr   error
	// streamErr, when set, fails Stream.
	streamErr error
}

func newFakeLive() *fakeLive { return &fakeLive{finish: make(chan struct{})} }

func (f *fakeLive) Stream(ctx context.Context, o screen.Options) (io.ReadCloser, error) {
	f.mu.Lock()
	f.gotOpts = o
	err := f.streamErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		w := screen.NewWriter(pw)
		err := w.Header(screen.Header{Rect: image.Rect(0, 0, 64, 64), Monitor: o.Monitor})
		if err == nil {
			err = w.Frame(screen.Frame{Seq: 1, Tiles: []screen.Tile{{W: 1, H: 1, Format: screen.FormatJPEG, Data: []byte("tile")}}})
		}
		if err == nil {
			select {
			case <-f.finish:
			case <-ctx.Done():
			}
		}
		pw.CloseWithError(err)
	}()
	return pr, nil
}

type fakeInput struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed chan struct{}
}

func (i *fakeInput) Write(p []byte) (int, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.buf.Write(p)
}
func (i *fakeInput) Close() error { close(i.closed); return nil }
func (i *fakeInput) String() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.buf.String()
}

func (f *fakeLive) InputStream(context.Context) (io.WriteCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inErr != nil {
		return nil, f.inErr
	}
	f.in = &fakeInput{closed: make(chan struct{})}
	return f.in, nil
}

func (f *fakeLive) ClipboardGet(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clip, f.clipErr
}

func (f *fakeLive) ClipboardSet(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clip = text
	return f.clipErr
}

func (f *fakeLive) input() *fakeInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.in
}

func liveGroup(t *testing.T) (a, b *peertest.Node, live *fakeLive, l *audit.Log) {
	t.Helper()
	g := peertest.NewGroup(t, "a", "b")
	live = newFakeLive()
	g[1].Server.Live = live
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	g[1].Server.Audit = l
	return g[0], g[1], live, l
}

func nextMsg(t *testing.T, r *screen.Reader) screen.Msg {
	t.Helper()
	type res struct {
		m   screen.Msg
		err error
	}
	ch := make(chan res, 1)
	go func() { m, err := r.Next(); ch <- res{m, err} }()
	select {
	case x := <-ch:
		if x.err != nil {
			t.Fatal(x.err)
		}
		return x.m
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a stream message")
	}
	return screen.Msg{}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func auditActions(l *audit.Log) []audit.Event {
	evs, _ := l.Read(time.Time{})
	return evs
}

func TestScreenStream_OverPeer(t *testing.T) {
	a, b, live, l := liveGroup(t)
	rc, err := a.Client(b).ScreenStream(context.Background(), screen.Options{Monitor: 1, FPS: 20, Quality: screen.QualitySharp})
	if err != nil {
		t.Fatal(err)
	}
	r := screen.NewReader(rc)
	// The header and the first frame arrive while the fake is still streaming.
	if m := nextMsg(t, r); m.Type != screen.TypeHeader || m.Header.Monitor != 1 {
		t.Fatalf("first message: %+v", m)
	}
	if m := nextMsg(t, r); m.Type != screen.TypeFrame || m.Frame.Seq != 1 {
		t.Fatalf("second message: %+v", m)
	}
	live.mu.Lock()
	got := live.gotOpts
	live.mu.Unlock()
	if got.Monitor != 1 || got.FPS != 20 || got.Quality != screen.QualitySharp {
		t.Errorf("options reaching Live: %+v", got)
	}
	waitFor(t, "start audit entry", func() bool { return len(auditActions(l)) == 1 })
	if e := auditActions(l)[0]; e.Action != "screen stream start" || e.Peer != "a" {
		t.Errorf("start entry: %+v", e)
	}
	close(live.finish)
	if _, err := r.Next(); err != io.EOF {
		t.Errorf("after finish: %v, want EOF", err)
	}
	rc.Close()
	waitFor(t, "end audit entry", func() bool { return len(auditActions(l)) == 2 })
	e := auditActions(l)[1]
	if e.Action != "GET /v1/screen/stream" || e.Result != "200" {
		t.Errorf("end entry: %+v", e)
	}
	for _, k := range []string{"monitor", "fps", "quality", "duration_s", "bytes"} {
		if _, ok := e.Args[k]; !ok {
			t.Errorf("end entry lacks %q: %+v", k, e.Args)
		}
	}
	if n, _ := e.Args["bytes"].(float64); n <= 0 {
		t.Errorf("bytes = %v", e.Args["bytes"])
	}
}

func TestScreenStream_ClientCloseEndsStream(t *testing.T) {
	a, b, _, l := liveGroup(t)
	rc, err := a.Client(b).ScreenStream(context.Background(), screen.Options{})
	if err != nil {
		t.Fatal(err)
	}
	nextMsg(t, screen.NewReader(rc))
	rc.Close()
	waitFor(t, "end audit entry", func() bool { return len(auditActions(l)) == 2 })
}

func TestScreenStream_BadOptions400(t *testing.T) {
	a, b, _, _ := liveGroup(t)
	for _, q := range []string{"fps=0x", "fps=1000", "quality=ultra", "monitor=x", "monitor=-1"} {
		resp, err := a.Client(b).HTTP.Get(a.Client(b).Base + "/v1/screen/stream?" + q)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("?%s: status %d, want 400", q, resp.StatusCode)
		}
	}
}

func TestInputStream_OverPeerClosesFarEnd(t *testing.T) {
	a, b, live, l := liveGroup(t)
	w, err := a.Client(b).InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`{"type":"key"}` + "\n" + `{"type":"key"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "events at the far end", func() bool { return live.input() != nil && strings.Count(live.input().String(), "\n") == 2 })
	select {
	case <-live.input().closed:
		t.Fatal("far end closed before the client did")
	default:
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-live.input().closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the fake Live's writer was never closed")
	}
	evs := auditActions(l)
	if len(evs) != 2 || evs[0].Action != "input stream start" || evs[1].Action != "POST /v1/input/stream" {
		t.Fatalf("audit: %+v", evs)
	}
	if evs[0].Args["session"] == nil || evs[0].Args["session"] != evs[1].Args["session"] {
		t.Errorf("session ids: %v vs %v", evs[0].Args["session"], evs[1].Args["session"])
	}
	if n, _ := evs[1].Args["events"].(float64); n != 2 {
		t.Errorf("events = %v, want 2", evs[1].Args["events"])
	}
}

func TestInputStream_RequestErrorSurfaces(t *testing.T) {
	a, b, live, _ := liveGroup(t)
	live.inErr = desktop.ErrNoDesktop
	w, err := a.Client(b).InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a failing write", func() bool { _, err := w.Write([]byte("x\n")); return err != nil })
	if err := w.Close(); !errors.Is(err, desktop.ErrNoDesktop) {
		t.Errorf("Close = %v, want ErrNoDesktop", err)
	}
}

func TestClipboard_NotInAudit(t *testing.T) {
	a, b, live, l := liveGroup(t)
	c := a.Client(b)
	const secret = "hunter2-top-secret"
	if err := c.ClipboardSet(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	if live.clip != secret {
		t.Errorf("clipboard = %q", live.clip)
	}
	got, err := c.ClipboardGet(context.Background())
	if err != nil || got != secret {
		t.Fatalf("get = %q, %v", got, err)
	}
	evs := auditActions(l)
	if len(evs) != 2 {
		t.Fatalf("audit: %+v", evs)
	}
	for _, e := range evs {
		if n, _ := e.Args["text_len"].(float64); int(n) != len(secret) {
			t.Errorf("%s: text_len = %v", e.Action, e.Args["text_len"])
		}
		if s := e.Action + e.Result + argsString(e.Args); strings.Contains(s, "hunter2") {
			t.Errorf("clipboard text leaked into %+v", e)
		}
	}
}

func argsString(m map[string]any) string {
	var sb strings.Builder
	for k, v := range m {
		sb.WriteString(k)
		if s, ok := v.(string); ok {
			sb.WriteString(s)
		}
	}
	return sb.String()
}

func TestClipboardSet_TooLarge413(t *testing.T) {
	a, b, live, _ := liveGroup(t)
	err := a.Client(b).ClipboardSet(context.Background(), strings.Repeat("x", clipboard.MaxBytes+1))
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusRequestEntityTooLarge || !errors.Is(err, clipboard.ErrTooLarge) {
		t.Errorf("err = %v", err)
	}
	if live.clip != "" {
		t.Error("oversized text reached the clipboard")
	}
}

func TestNilLive503(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	check := func(what string, err error) {
		t.Helper()
		var pe *peerapi.Error
		if !errors.As(err, &pe) || pe.Status != http.StatusServiceUnavailable || pe.Code != peerapi.CodeUnavailable {
			t.Errorf("%s: %v, want 503 unavailable", what, err)
		}
	}
	_, err := c.ScreenStream(context.Background(), screen.Options{})
	check("stream", err)
	_, err = c.ClipboardGet(context.Background())
	check("clipboard get", err)
	check("clipboard set", c.ClipboardSet(context.Background(), "x"))
	w, err := c.InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	check("input", w.Close())
	_, _, err = c.Thumbnail(context.Background(), 0, 320)
	check("thumbnail", err)
}

type thumbDesktop struct {
	fakeDesktop
	monitor, maxw int
}

func (d *thumbDesktop) Thumbnail(_ context.Context, m, w int) ([]byte, desktop.Rect, error) {
	d.monitor, d.maxw = m, w
	return []byte("\xff\xd8\xff\xe0jpeg"), desktop.Rect{X: -1920, Y: 0, W: 1920, H: 1080}, nil
}

func TestThumbnail_OverPeer(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	d := &thumbDesktop{}
	g[1].Server.Desktop = d
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	g[1].Server.Audit = l
	c := g[0].Client(g[1])

	jpg, rect, err := c.Thumbnail(context.Background(), 1, 200)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(jpg, []byte("\xff\xd8")) || rect != (desktop.Rect{X: -1920, W: 1920, H: 1080}) || d.monitor != 1 || d.maxw != 200 {
		t.Errorf("jpg %q rect %+v monitor %d maxw %d", jpg, rect, d.monitor, d.maxw)
	}
	// Defaults: whole desktop, 320 wide.
	resp, err := c.HTTP.Get(c.Base + "/v1/thumbnail")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Content-Type") != "image/jpeg" || resp.Header.Get("X-RC-Rect") == "" || d.monitor != -1 || d.maxw != 320 {
		t.Errorf("defaults: %v monitor %d maxw %d", resp.Header, d.monitor, d.maxw)
	}
	for _, q := range []url.Values{{"maxw": {"63"}}, {"maxw": {"1921"}}, {"maxw": {"x"}}, {"monitor": {"-2"}}} {
		resp, err := c.HTTP.Get(c.Base + "/v1/thumbnail?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("?%s: status %d, want 400", q.Encode(), resp.StatusCode)
		}
	}
	if evs := auditActions(l); len(evs) != 0 {
		t.Errorf("thumbnail requests were audited: %+v", evs)
	}
}

func TestScreenStream_BadMonitorFromLive400(t *testing.T) {
	a, b, live, _ := liveGroup(t)
	live.streamErr = fmt.Errorf("monitor 9 does not exist: %w", desktop.ErrBadRequest)
	_, err := a.Client(b).ScreenStream(context.Background(), screen.Options{Monitor: 9})
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusBadRequest || pe.Code != peerapi.CodeBadRequest {
		t.Errorf("err = %v, want 400 bad_request", err)
	}
}

func TestClipboardGet_TooLarge(t *testing.T) {
	a, b, live, _ := liveGroup(t)
	live.clipErr = clipboard.ErrTooLarge
	_, err := a.Client(b).ClipboardGet(context.Background())
	if !errors.Is(err, clipboard.ErrTooLarge) {
		t.Errorf("err = %v", err)
	}
}

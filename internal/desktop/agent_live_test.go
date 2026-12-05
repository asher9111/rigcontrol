//go:build windows

package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/clipboard"
	"rigcontrol/internal/screen"
)

// startLiveAgent serves d with a fake capturer and clipboard.
func startLiveAgent(t *testing.T, d Desktop) (name string, op *fakeOpener, clip *fakeClipboard) {
	t.Helper()
	op, clip = &fakeOpener{}, &fakeClipboard{}
	name, _, _ = startAgentWith(t, d, AgentOptions{OpenCapturer: op.open, Clipboard: clip})
	return name, op, clip
}

// shortCallTimeout makes the per-call timeout short, so a test proves that
// streams outlive it.
func shortCallTimeout(t *testing.T) {
	old := agentCallTimeout
	agentCallTimeout = 200 * time.Millisecond
	t.Cleanup(func() { agentCallTimeout = old })
}

func TestAgentStream_RoundTrip(t *testing.T) {
	shortCallTimeout(t)
	d := &memDesktop{mons: twoMonitors}
	name, op, _ := startLiveAgent(t, d)
	c := NewAgentClient(pipeDialer(name))

	rc, err := c.Stream(context.Background(), screen.Options{Monitor: 1, FPS: 20, Quality: screen.QualitySharp})
	if err != nil {
		t.Fatal(err)
	}
	want := image.Rect(-1280, 0, 0, 1024)
	if fc := op.capturer(); fc == nil || op.monitor != 1 || op.rect != want {
		t.Fatalf("agent opened monitor %d rect %v, want 1 %v", op.monitor, op.rect, want)
	}
	// Tiles in different 256×256 blocks stay separate regions.
	dirty := []image.Rectangle{image.Rect(0, 0, 64, 64), image.Rect(384, 320, 448, 384)}
	op.capturer().frames <- fakeFrame{solid(1280, 1024, color.RGBA{200, 10, 10, 255}), dirty}
	rd := screen.NewReader(rc)
	checkStream(t, rd, want, 1, dirty)

	// The stream outlives the 10 s (here 200 ms) per-call timeout.
	time.Sleep(3 * agentCallTimeout)
	later := []image.Rectangle{image.Rect(64, 0, 128, 64)}
	op.capturer().frames <- fakeFrame{solid(1280, 1024, color.RGBA{0, 0, 255, 255}), later}
	m := nextMsg(t, rd)
	if m.Type != screen.TypeFrame || m.Frame.Seq != 2 || len(m.Frame.Tiles) != 1 || m.Frame.Tiles[0].X != 64 {
		t.Fatalf("later message = %q %+v, want frame 2 at x 64", m.Type, m.Frame)
	}

	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	op.capturer().waitClosed(t)
}

func TestAgentStream_BadRequests(t *testing.T) {
	d := &memDesktop{mons: twoMonitors}
	name, op, _ := startLiveAgent(t, d)
	c := NewAgentClient(pipeDialer(name))
	ctx := context.Background()

	if _, err := c.Stream(ctx, screen.Options{Monitor: 2, FPS: 10}); err == nil || errors.Is(err, ErrNoDesktop) || !strings.Contains(err.Error(), "monitor 2") {
		t.Fatalf("unknown monitor err = %v", err)
	}
	if _, err := c.Stream(ctx, screen.Options{Monitor: 0, FPS: 7}); err == nil || errors.Is(err, ErrNoDesktop) {
		t.Fatalf("fps 7 err = %v", err)
	}
	d.setMonitors(nil, fmt.Errorf("switch: %w", ErrNoDesktop))
	if _, err := c.Stream(ctx, screen.Options{Monitor: 0, FPS: 10}); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("no desktop err = %v", err)
	}
	if op.capturer() != nil {
		t.Fatal("a capturer was opened for a bad request")
	}
}

// recordingDialer remembers the connections it made.
type recordingDialer struct {
	name  string
	mu    sync.Mutex
	conns []net.Conn
}

func (r *recordingDialer) dial(ctx context.Context) (net.Conn, error) {
	c, err := pipeDialer(r.name)(ctx)
	if err == nil {
		r.mu.Lock()
		r.conns = append(r.conns, c)
		r.mu.Unlock()
	}
	return c, err
}

func (r *recordingDialer) closeAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		c.Close()
	}
}

func TestAgentInputStream_ReleasesOnDisconnect(t *testing.T) {
	d := &memDesktop{}
	name, _, _ := startLiveAgent(t, d)
	rd := &recordingDialer{name: name}
	c := NewAgentClient(rd.dial)

	w, err := c.InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, `{"kind":"keydown","scan":42}`+"\n")
	_, _ = io.WriteString(w, `{"kind":"mousedown","button":"left","x":5,"y":6}`+"\n")
	d.waitEvents(t, 2)

	rd.closeAll() // the viewer's side vanishes without Close
	got := d.waitEvents(t, 4)
	if got[2] != (InputEvent{Kind: "keyup", Scan: 42}) || got[3] != (InputEvent{Kind: "mouseup", Button: "left", X: 5, Y: 6}) {
		t.Fatalf("after disconnect got %+v, want keyup shift then mouseup left", got[2:])
	}
}

func TestAgentInputStream_CloseReleasesAndOutlivesCallTimeout(t *testing.T) {
	shortCallTimeout(t)
	d := &memDesktop{}
	name, _, _ := startLiveAgent(t, d)
	c := NewAgentClient(pipeDialer(name))

	w, err := c.InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, `{"kind":"keydown","scan":29}`+"\n")
	d.waitEvents(t, 1)
	time.Sleep(3 * agentCallTimeout)
	if _, err := io.WriteString(w, `{"kind":"keydown","scan":56}`+"\n"); err != nil {
		t.Fatalf("write after the call timeout: %v", err)
	}
	d.waitEvents(t, 2)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// Close returns after the agent released (reverse press order).
	got := d.events()
	if len(got) != 4 || got[2] != (InputEvent{Kind: "keyup", Scan: 56}) || got[3] != (InputEvent{Kind: "keyup", Scan: 29}) {
		t.Fatalf("events after Close = %+v", got)
	}
}

func TestAgentInputStream_OversizedLineEndsSession(t *testing.T) {
	d := &memDesktop{}
	name, _, _ := startLiveAgent(t, d)
	c := NewAgentClient(pipeDialer(name))

	w, err := c.InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, _ = io.WriteString(w, `{"kind":"keydown","scan":42}`+"\n")
	_, _ = io.WriteString(w, `{"kind":"type","text":"`+strings.Repeat("a", 65<<10)+"\"}\n")
	got := d.waitEvents(t, 2)
	if len(got) != 2 || got[1] != (InputEvent{Kind: "keyup", Scan: 42}) {
		t.Fatalf("events = %+v, want keydown then the release", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := io.WriteString(w, `{"kind":"move"}`+"\n"); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("writes still succeed after the agent ended the session")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := d.events(); len(got) != 2 {
		t.Fatalf("events after the session ended: %+v", got[2:])
	}
}

// When the agent is stopped (service stop or upgrade) it returns only after
// live input sessions have released what they held: the process exits right
// after, and a key left down by SendInput would stay down.
func TestAgentStop_WaitsForInputRelease(t *testing.T) {
	d := &memDesktop{releaseDelay: 300 * time.Millisecond}
	op, clip := &fakeOpener{}, &fakeClipboard{}
	name, done, cancel := startAgentWith(t, d, AgentOptions{OpenCapturer: op.open, Clipboard: clip})
	c := NewAgentClient(pipeDialer(name))

	w, err := c.InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, _ = io.WriteString(w, `{"kind":"keydown","scan":42}`+"\n")
	d.waitEvents(t, 1)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeAgent = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("agent did not stop")
	}
	if got := d.events(); len(got) != 2 || got[1] != (InputEvent{Kind: "keyup", Scan: 42}) {
		t.Fatalf("events when ServeAgent returned = %+v, want keydown and its release", got)
	}
}

func TestAgentClipboard_GetSet(t *testing.T) {
	name, _, clip := startLiveAgent(t, &memDesktop{})
	c := NewAgentClient(pipeDialer(name))
	ctx := context.Background()

	text := "héllo\r\nwörld 😀"
	if err := c.ClipboardSet(ctx, text); err != nil {
		t.Fatal(err)
	}
	if got, _ := clip.Get(); got != text {
		t.Fatalf("agent clipboard = %q, want %q", got, text)
	}
	clip.Set("from the rig")
	if got, err := c.ClipboardGet(ctx); err != nil || got != "from the rig" {
		t.Fatalf("ClipboardGet = %q, %v", got, err)
	}
	if got, err := c.ClipboardGet(ctx); err != nil || got != "from the rig" {
		t.Fatalf("second ClipboardGet = %q, %v", got, err)
	}

	big := strings.Repeat("a", clipboard.MaxBytes+1)
	if err := c.ClipboardSet(ctx, big); !errors.Is(err, clipboard.ErrTooLarge) {
		t.Fatalf("oversized ClipboardSet = %v, want ErrTooLarge", err)
	}
	clip.mu.Lock()
	clip.getErr = clipboard.ErrTooLarge
	clip.mu.Unlock()
	if _, err := c.ClipboardGet(ctx); !errors.Is(err, clipboard.ErrTooLarge) {
		t.Fatalf("oversized ClipboardGet = %v, want ErrTooLarge", err)
	}
	clip.mu.Lock()
	clip.getErr = errors.New("held by another program")
	clip.mu.Unlock()
	if _, err := c.ClipboardGet(ctx); err == nil || !strings.Contains(err.Error(), "held by another program") {
		t.Fatalf("ClipboardGet err = %v", err)
	}
}

func TestAgentThumbnail_MaxWidthJPEG(t *testing.T) {
	rect := Rect{X: -1920, Y: 0, W: 1920, H: 1080}
	d := &memDesktop{thumb: solid(1920, 1080, color.RGBA{20, 120, 220, 255}), thumbRect: rect}
	name, _, _ := startLiveAgent(t, d)
	c := NewAgentClient(pipeDialer(name))
	ctx := context.Background()

	b, got, err := c.Thumbnail(ctx, 1, 320)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width != 320 || cfg.Height != 180 {
		t.Fatalf("thumbnail = %+v, %v; want a 320×180 JPEG", cfg, err)
	}
	if got != rect || d.gotThumb != [2]int{1, 320} {
		t.Fatalf("rect %+v (want %+v), desktop asked for %v", got, rect, d.gotThumb)
	}
	if _, _, err := c.Thumbnail(ctx, -1, 64); err != nil {
		t.Fatalf("whole desktop at the minimum width: %v", err)
	}
	for _, tc := range [][2]int{{0, 63}, {0, 1921}, {-2, 320}} {
		if _, _, err := c.Thumbnail(ctx, tc[0], tc[1]); err == nil || errors.Is(err, ErrNoDesktop) {
			t.Errorf("Thumbnail(%d, %d) err = %v, want a bad request", tc[0], tc[1], err)
		}
	}
}

func TestAgent_LiveDialFailureIsNoDesktop(t *testing.T) {
	c := NewAgentClient(func(context.Context) (net.Conn, error) {
		return nil, errors.New("open pipe: The system cannot find the file specified.")
	})
	ctx := context.Background()
	if _, err := c.Stream(ctx, screen.Options{FPS: 10}); !errors.Is(err, ErrNoDesktop) {
		t.Errorf("Stream err = %v", err)
	}
	if _, err := c.InputStream(ctx); !errors.Is(err, ErrNoDesktop) {
		t.Errorf("InputStream err = %v", err)
	}
	if _, err := c.ClipboardGet(ctx); !errors.Is(err, ErrNoDesktop) {
		t.Errorf("ClipboardGet err = %v", err)
	}
	if err := c.ClipboardSet(ctx, "x"); !errors.Is(err, ErrNoDesktop) {
		t.Errorf("ClipboardSet err = %v", err)
	}
	if _, _, err := c.Thumbnail(ctx, 0, 320); !errors.Is(err, ErrNoDesktop) {
		t.Errorf("Thumbnail err = %v", err)
	}
}

// Losing the agent mid-stream (a session switch kills it) reads as
// ErrNoDesktop.
func TestAgentStream_AgentLostIsNoDesktop(t *testing.T) {
	d := &memDesktop{mons: twoMonitors}
	op, clip := &fakeOpener{}, &fakeClipboard{}
	name, _, cancel := startAgentWith(t, d, AgentOptions{OpenCapturer: op.open, Clipboard: clip})
	c := NewAgentClient(pipeDialer(name))
	rc, err := c.Stream(context.Background(), screen.Options{Monitor: 0, FPS: 20})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	rd := screen.NewReader(rc)
	if m := nextMsg(t, rd); m.Type != screen.TypeHeader {
		t.Fatalf("first message %q", m.Type)
	}
	cancel() // the agent goes away
	for {
		if _, err = rd.Next(); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("read after the agent left = %v, want ErrNoDesktop", err)
	}
}

// A stream waits at most agentCallTimeout for the agent's answer.
func TestAgentStream_HeaderTimeout(t *testing.T) {
	shortCallTimeout(t)
	ln, name := testPipe(t)
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // accept, never answer
		}
	}()
	c := NewAgentClient(pipeDialer(name))
	start := time.Now()
	_, err := c.Stream(context.Background(), screen.Options{FPS: 10})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stream err = %v, want a deadline error", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Stream took %s", d)
	}
}

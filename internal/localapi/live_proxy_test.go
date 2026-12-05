package localapi_test

import (
	"bytes"
	"context"
	"image"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rigcontrol/internal/screen"
	"rigcontrol/internal/service"
	"rigcontrol/internal/testenv"
)

// proxyLive streams a header and one frame, then holds the stream until
// finish is closed; input written to it is collected.
type proxyLive struct {
	finish chan struct{}
	// flood, when set, replaces Stream.
	flood func(ctx context.Context) (io.ReadCloser, error)

	mu     sync.Mutex
	input  bytes.Buffer
	closed chan struct{}
}

func (p *proxyLive) Stream(ctx context.Context, o screen.Options) (io.ReadCloser, error) {
	if p.flood != nil {
		return p.flood(ctx)
	}
	pr, pw := io.Pipe()
	go func() {
		w := screen.NewWriter(pw)
		err := w.Header(screen.Header{Rect: image.Rect(0, 0, 8, 8), Monitor: o.Monitor})
		if err == nil {
			err = w.Frame(screen.Frame{Seq: 1, Tiles: []screen.Tile{{W: 1, H: 1, Format: screen.FormatJPEG, Data: []byte("t")}}})
		}
		if err == nil {
			select {
			case <-p.finish:
			case <-ctx.Done():
			}
		}
		pw.CloseWithError(err)
	}()
	return pr, nil
}

func (p *proxyLive) InputStream(context.Context) (io.WriteCloser, error) {
	return proxyInput{p}, nil
}

type proxyInput struct{ p *proxyLive }

func (i proxyInput) Write(b []byte) (int, error) {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	return i.p.input.Write(b)
}
func (i proxyInput) Close() error { close(i.p.closed); return nil }

func (p *proxyLive) got() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.input.String()
}

func (p *proxyLive) ClipboardGet(context.Context) (string, error) { return "clip", nil }
func (p *proxyLive) ClipboardSet(context.Context, string) error   { return nil }

func liveNodes(t *testing.T) (a *testenv.Node, live *proxyLive) {
	t.Helper()
	live = &proxyLive{finish: make(chan struct{}), closed: make(chan struct{})}
	g := testenv.GroupWith(t, func(name string) []service.Option {
		if name == "work" {
			return []service.Option{service.WithLive(live)}
		}
		return nil
	}, "rig", "work")
	return g[0], live
}

// The first frame of a stream proxied to another machine arrives while the
// stream is still running: nothing in the proxy buffers it.
func TestLiveThroughLocalProxy(t *testing.T) {
	a, live := liveNodes(t)
	rc, err := a.Peer("work").ScreenStream(context.Background(), screen.Options{Monitor: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	r := screen.NewReader(rc)
	got := make(chan screen.Msg, 2)
	go func() {
		for i := 0; i < 2; i++ {
			m, err := r.Next()
			if err != nil {
				t.Error(err)
				return
			}
			got <- m
		}
	}()
	for i, typ := range []byte{screen.TypeHeader, screen.TypeFrame} {
		select {
		case m := <-got:
			if m.Type != typ {
				t.Errorf("message %d: type %q, want %q", i, m.Type, typ)
			}
			if i == 0 && m.Header.Monitor != 2 {
				t.Errorf("monitor = %d", m.Header.Monitor)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("message %d never arrived while the stream was open", i)
		}
	}
	close(live.finish)
}

// Input written through the proxy reaches the far end before the stream is
// closed (the request body is streamed, not buffered), and closing it closes
// the far end's writer.
func TestInputStreamThroughLocalProxy(t *testing.T) {
	a, live := liveNodes(t)
	w, err := a.Peer("work").InputStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("{\"type\":\"key\"}\n")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); live.got() == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("input never reached the far end while the stream was open")
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-live.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("far end's writer was never closed")
	}
}

// A stream to a reader that does not read pushes back on the sender after a
// bounded amount of data: the live connection's small HTTP/2 windows keep
// the rig from buffering seconds of stale frames.
func TestLiveStream_BackpressureReachesSender(t *testing.T) {
	a, live := liveNodes(t)
	var written atomic.Int64
	live.flood = func(ctx context.Context) (io.ReadCloser, error) {
		pr, pw := io.Pipe()
		go func() {
			chunk := make([]byte, 16<<10)
			for {
				n, err := pw.Write(chunk)
				written.Add(int64(n))
				if err != nil {
					return
				}
			}
		}()
		context.AfterFunc(ctx, func() { pr.Close() })
		return pr, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, err := a.Peer("work").ScreenStream(ctx, screen.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	// Never read. Wait for the writer to stall.
	last, stable := int64(-1), 0
	for deadline := time.Now().Add(20 * time.Second); stable < 10; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the sender never blocked; %d bytes written", written.Load())
		}
		if w := written.Load(); w == last && w > 0 {
			stable++
		} else {
			last, stable = w, 0
		}
	}
	// The receiving window is 256 KiB; the rest is the hops' own buffering.
	if got := written.Load(); got > 512<<10 {
		t.Errorf("%d bytes were in flight before the sender blocked; want a bounded backlog (default windows allow over 4 MiB)", got)
	} else {
		t.Logf("sender blocked after %d bytes", got)
	}
}

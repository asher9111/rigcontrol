//go:build windows

package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

// fakeDesktop records calls and answers with canned values or err.
type fakeDesktop struct {
	mu         sync.Mutex
	mons       []Monitor
	png        []byte
	rect       Rect
	err        error
	block      bool // Screenshot waits for ctx
	gotMonitor int
	inputs     []InputEvent
}

func (f *fakeDesktop) Monitors(context.Context) ([]Monitor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mons, f.err
}

func (f *fakeDesktop) Screenshot(ctx context.Context, monitor int) ([]byte, Rect, error) {
	f.mu.Lock()
	f.gotMonitor = monitor
	block := f.block
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, Rect{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.png, f.rect, f.err
}

func (f *fakeDesktop) Input(_ context.Context, ev InputEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.inputs = append(f.inputs, ev)
	return nil
}

func (f *fakeDesktop) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

var pipeSeq atomic.Int64

// testPipe listens on a fresh pipe with the default security (the test user
// can connect), unlike the SYSTEM-only pipe of the real agent.
func testPipe(t *testing.T) (net.Listener, string) {
	t.Helper()
	name := fmt.Sprintf(`\\.\pipe\rc-agent-test-%d-%d-%d`, os.Getpid(), time.Now().UnixNano(), pipeSeq.Add(1))
	ln, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ln, name
}

func pipeDialer(name string) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) { return winio.DialPipeContext(ctx, name) }
}

// startAgent serves d on a test pipe until the test ends.
func startAgent(t *testing.T, d Desktop, idle time.Duration) (string, <-chan error, context.CancelFunc) {
	t.Helper()
	ln, name := testPipe(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	stopped := make(chan struct{})
	go func() { done <- serveAgent(ctx, ln, d, idle); close(stopped) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Error("agent did not stop")
		}
	})
	return name, done, cancel
}

func TestAgent_RoundTripOverPipe(t *testing.T) {
	png := make([]byte, 3<<20) // larger than any single pipe buffer
	_, _ = rand.Read(png)
	fake := &fakeDesktop{
		mons: []Monitor{
			{Index: 0, Rect: Rect{X: 0, Y: 0, W: 3840, H: 2160}, Primary: true, Name: `\\.\DISPLAY1`},
			{Index: 1, Rect: Rect{X: -3840, Y: 0, W: 3840, H: 2160}, Name: `\\.\DISPLAY2`},
		},
		png:  png,
		rect: Rect{X: -3840, Y: 0, W: 7680, H: 2160},
	}
	name, _, _ := startAgent(t, fake, time.Hour)
	c := NewAgentClient(pipeDialer(name))
	ctx := context.Background()

	mons, err := c.Monitors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mons, fake.mons) {
		t.Fatalf("Monitors = %+v, want %+v", mons, fake.mons)
	}

	for _, m := range []int{-1, 1} {
		got, rect, err := c.Screenshot(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, png) || rect != fake.rect {
			t.Fatalf("Screenshot(%d) = %d bytes %+v, want %d bytes %+v", m, len(got), rect, len(png), fake.rect)
		}
		if fake.gotMonitor != m {
			t.Fatalf("agent captured monitor %d, want %d", fake.gotMonitor, m)
		}
	}

	ev := InputEvent{Kind: "type", Text: "héllo wörld"}
	click := InputEvent{Kind: "click", X: -100, Y: 20, Button: "right", Double: true}
	if err := c.Input(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := c.Input(ctx, click); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fake.inputs, []InputEvent{ev, click}) {
		t.Fatalf("inputs = %+v", fake.inputs)
	}

	// no_desktop crosses the pipe and maps back to ErrNoDesktop.
	fake.setErr(fmt.Errorf("switch to input desktop: %w", ErrNoDesktop))
	if _, err := c.Monitors(ctx); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("Monitors err = %v, want ErrNoDesktop", err)
	}
	if _, _, err := c.Screenshot(ctx, -1); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("Screenshot err = %v, want ErrNoDesktop", err)
	}
	if err := c.Input(ctx, ev); !errors.Is(err, ErrNoDesktop) || !strings.Contains(err.Error(), "switch to input desktop") {
		t.Fatalf("Input err = %v, want ErrNoDesktop with the agent's message", err)
	}

	// Other failures keep their message and are not ErrNoDesktop.
	fake.setErr(errors.New("capture failed: boom"))
	if _, _, err := c.Screenshot(ctx, 0); err == nil || errors.Is(err, ErrNoDesktop) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Screenshot err = %v, want the agent's error", err)
	}
}

func TestAgent_RejectsBadRequests(t *testing.T) {
	fake := &fakeDesktop{}
	name, _, _ := startAgent(t, fake, time.Hour)
	c := NewAgentClient(pipeDialer(name))
	ctx := context.Background()

	if _, _, err := c.Screenshot(ctx, -2); err == nil || errors.Is(err, ErrNoDesktop) {
		t.Fatalf("Screenshot(-2) err = %v, want a bad request", err)
	}
	big := InputEvent{Kind: "type", Text: strings.Repeat("a", 65<<10)}
	if err := c.Input(ctx, big); err == nil || errors.Is(err, ErrNoDesktop) {
		t.Fatalf("oversized Input err = %v, want a bad request", err)
	}
	if len(fake.inputs) != 0 {
		t.Fatalf("oversized input reached the desktop: %d events", len(fake.inputs))
	}
}

func TestAgent_DialFailureIsNoDesktop(t *testing.T) {
	c := NewAgentClient(func(context.Context) (net.Conn, error) {
		return nil, errors.New("open pipe: The system cannot find the file specified.")
	})
	ctx := context.Background()
	_, err := c.Monitors(ctx)
	if !errors.Is(err, ErrNoDesktop) || !strings.Contains(err.Error(), "the desktop helper isn't running yet") {
		t.Fatalf("Monitors err = %v, want ErrNoDesktop (helper not running)", err)
	}
	if _, _, err := c.Screenshot(ctx, -1); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("Screenshot err = %v", err)
	}
	if err := c.Input(ctx, InputEvent{Kind: "move"}); !errors.Is(err, ErrNoDesktop) {
		t.Fatalf("Input err = %v", err)
	}
}

func TestAgent_CallTimeout(t *testing.T) {
	defer func(old time.Duration) { agentCallTimeout = old }(agentCallTimeout)
	agentCallTimeout = 200 * time.Millisecond
	fake := &fakeDesktop{block: true}
	name, _, _ := startAgent(t, fake, time.Hour)
	c := NewAgentClient(pipeDialer(name))
	start := time.Now()
	_, _, err := c.Screenshot(context.Background(), -1)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("call took %s", d)
	}
}

// The agent exits once no client has been connected for the idle time; an
// open connection keeps it alive.
func TestAgent_ExitsWhenIdle(t *testing.T) {
	name, done, _ := startAgent(t, &fakeDesktop{}, 300*time.Millisecond)
	conn, err := winio.DialPipeContext(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("agent exited with a client connected: %v", err)
	case <-time.After(time.Second):
	}
	conn.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeAgent = %v, want nil after idle", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not exit when idle")
	}
}

func TestAgent_StopsOnCancel(t *testing.T) {
	_, done, cancel := startAgent(t, &fakeDesktop{}, time.Hour)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeAgent = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not stop")
	}
}

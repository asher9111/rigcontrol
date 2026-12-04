package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The session agent (`rc agent`) runs in the console session and serves its
// Desktop over HTTP/1.1 on a pipe; the service in session 0 reaches it with
// an AgentClient.
const (
	agentInputMax      = 64 << 10  // POST /input body
	agentScreenshotMax = 256 << 20 // a 4K × 2 PNG is far smaller
	agentErrorMax      = 64 << 10
	agentRectHeader    = "X-RC-Rect"
	agentCodeNoDesktop = "no_desktop"
	agentCodeBad       = "bad_request"
	agentCodeInternal  = "internal"
)

var (
	agentIdle        = 10 * time.Minute // ServeAgent exits after this long without a client
	agentCallTimeout = 10 * time.Second // per AgentClient call
)

// ServeAgent serves d on ln until ctx is done or no client has been connected
// for 10 minutes; either way it returns nil. It closes ln.
//
//	GET  /monitors            → []Monitor
//	GET  /screenshot?monitor= → PNG, X-RC-Rect: x,y,w,h
//	POST /input               ← InputEvent (at most 64 KiB)
//
// Errors are {"error":{"code","message"}}; code no_desktop is ErrNoDesktop.
func ServeAgent(ctx context.Context, ln net.Listener, d Desktop) error {
	return serveAgent(ctx, ln, d, agentIdle)
}

func serveAgent(ctx context.Context, ln net.Listener, d Desktop, idle time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := newIdleWatch(idle, cancel)
	defer w.stop()
	srv := &http.Server{
		Handler:           agentHandler(d),
		ReadHeaderTimeout: 10 * time.Second,
		ConnState:         w.connState,
	}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// idleWatch calls fire once no connection has been open for idle.
type idleWatch struct {
	mu     sync.Mutex
	open   int
	idle   time.Duration
	timer  *time.Timer
	closed bool
}

func newIdleWatch(idle time.Duration, fire func()) *idleWatch {
	return &idleWatch{idle: idle, timer: time.AfterFunc(idle, fire)}
}

func (w *idleWatch) connState(_ net.Conn, s http.ConnState) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch s {
	case http.StateNew:
		w.open++
		w.timer.Stop()
	case http.StateClosed, http.StateHijacked:
		w.open--
		if w.open == 0 && !w.closed {
			w.timer.Reset(w.idle)
		}
	}
}

func (w *idleWatch) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.timer.Stop()
}

func agentHandler(d Desktop) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /monitors", func(w http.ResponseWriter, r *http.Request) {
		mons, err := d.Monitors(r.Context())
		if err != nil {
			writeAgentError(w, err)
			return
		}
		if mons == nil {
			mons = []Monitor{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mons)
	})
	mux.HandleFunc("GET /screenshot", func(w http.ResponseWriter, r *http.Request) {
		monitor := -1
		if v := r.URL.Query().Get("monitor"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < -1 {
				writeAgentFailure(w, http.StatusBadRequest, agentCodeBad, "monitor must be -1 or a monitor index")
				return
			}
			monitor = n
		}
		png, rect, err := d.Screenshot(r.Context(), monitor)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "image/png")
		h.Set("Content-Length", strconv.Itoa(len(png)))
		h.Set(agentRectHeader, fmt.Sprintf("%d,%d,%d,%d", rect.X, rect.Y, rect.W, rect.H))
		_, _ = w.Write(png)
	})
	mux.HandleFunc("POST /input", func(w http.ResponseWriter, r *http.Request) {
		var ev InputEvent
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, agentInputMax)).Decode(&ev); err != nil {
			writeAgentFailure(w, http.StatusBadRequest, agentCodeBad, "invalid input event: "+err.Error())
			return
		}
		if err := d.Input(r.Context(), ev); err != nil {
			writeAgentError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

type agentErrorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeAgentError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNoDesktop) {
		writeAgentFailure(w, http.StatusConflict, agentCodeNoDesktop, err.Error())
		return
	}
	writeAgentFailure(w, http.StatusInternalServerError, agentCodeInternal, err.Error())
}

func writeAgentFailure(w http.ResponseWriter, status int, code, msg string) {
	var b agentErrorBody
	b.Error.Code, b.Error.Message = code, msg
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(b)
}

// AgentClient is the Desktop of a session agent, reached through dial.
type AgentClient struct {
	hc *http.Client
}

// NewAgentClient returns a Desktop that forwards every call to the agent
// reached by dial, each with a 10 s timeout. When dial fails (no agent yet)
// the calls return ErrNoDesktop.
func NewAgentClient(dial func(ctx context.Context) (net.Conn, error)) *AgentClient {
	return &AgentClient{hc: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := dial(ctx)
			if err != nil {
				return nil, &noHelperError{err}
			}
			return c, nil
		},
		// A fresh connection per call always reaches the current session's
		// agent, and lets an idle agent see that nobody is connected.
		DisableKeepAlives:  true,
		DisableCompression: true,
	}}}
}

// noHelperError is a failed dial: the agent is not running (yet).
type noHelperError struct{ cause error }

func (e *noHelperError) Error() string        { return "the desktop helper isn't running yet" }
func (e *noHelperError) Unwrap() error        { return e.cause }
func (e *noHelperError) Is(target error) bool { return target == ErrNoDesktop }

// agentError is an error answered by the agent.
type agentError struct {
	msg      string
	sentinel error // ErrNoDesktop for no_desktop, else nil
}

func (e *agentError) Error() string { return e.msg }
func (e *agentError) Unwrap() error { return e.sentinel }

// call sends one request; on success the caller reads and closes the body,
// then calls done.
func (c *AgentClient) call(ctx context.Context, method, path string, body []byte) (resp *http.Response, done func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, agentCallTimeout)
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, rd)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err = c.hc.Do(req)
	if err != nil {
		cancel()
		var nh *noHelperError
		if errors.As(err, &nh) {
			return nil, nil, nh
		}
		return nil, nil, fmt.Errorf("desktop helper: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		defer cancel()
		defer resp.Body.Close()
		return nil, nil, decodeAgentError(resp)
	}
	return resp, func() { resp.Body.Close(); cancel() }, nil
}

func decodeAgentError(resp *http.Response) error {
	var b agentErrorBody
	_ = json.NewDecoder(io.LimitReader(resp.Body, agentErrorMax)).Decode(&b)
	msg := b.Error.Message
	if msg == "" {
		msg = "desktop helper: " + resp.Status
	}
	if b.Error.Code == agentCodeNoDesktop {
		return &agentError{msg, ErrNoDesktop}
	}
	return &agentError{msg: msg}
}

// Monitors implements Desktop.
func (c *AgentClient) Monitors(ctx context.Context) ([]Monitor, error) {
	resp, done, err := c.call(ctx, http.MethodGet, "/monitors", nil)
	if err != nil {
		return nil, err
	}
	defer done()
	var mons []Monitor
	if err := json.NewDecoder(resp.Body).Decode(&mons); err != nil {
		return nil, fmt.Errorf("desktop helper: monitors: %w", err)
	}
	return mons, nil
}

// Screenshot implements Desktop.
func (c *AgentClient) Screenshot(ctx context.Context, monitor int) ([]byte, Rect, error) {
	resp, done, err := c.call(ctx, http.MethodGet, "/screenshot?monitor="+strconv.Itoa(monitor), nil)
	if err != nil {
		return nil, Rect{}, err
	}
	defer done()
	rect, err := parseAgentRect(resp.Header.Get(agentRectHeader))
	if err != nil {
		return nil, Rect{}, err
	}
	png, err := readBounded(resp.Body, resp.ContentLength, agentScreenshotMax)
	if err != nil {
		return nil, Rect{}, fmt.Errorf("desktop helper: screenshot: %w", err)
	}
	return png, rect, nil
}

// readBounded reads a body of at most max bytes into one buffer, sized up
// front when the length is known.
func readBounded(r io.Reader, n, max int64) ([]byte, error) {
	if n > max {
		return nil, fmt.Errorf("%d bytes is over the %d byte limit", n, max)
	}
	if n >= 0 {
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		return b, nil
	}
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("over the %d byte limit", max)
	}
	return b, nil
}

func parseAgentRect(s string) (Rect, error) {
	parts := strings.Split(s, ",")
	var v [4]int
	if len(parts) != 4 {
		return Rect{}, fmt.Errorf("desktop helper sent a bad %s header %q", agentRectHeader, s)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return Rect{}, fmt.Errorf("desktop helper sent a bad %s header %q", agentRectHeader, s)
		}
		v[i] = n
	}
	return Rect{X: v[0], Y: v[1], W: v[2], H: v[3]}, nil
}

// Input implements Desktop.
func (c *AgentClient) Input(ctx context.Context, ev InputEvent) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, done, err := c.call(ctx, http.MethodPost, "/input", body)
	if err != nil {
		return err
	}
	done()
	return nil
}

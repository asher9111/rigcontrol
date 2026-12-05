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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"rigcontrol/internal/clipboard"
	"rigcontrol/internal/screen"
)

// The session agent (`rc agent`) runs in the console session and serves its
// Desktop over HTTP/1.1 on a pipe; the service in session 0 reaches it with
// an AgentClient.
const (
	agentInputMax      = 64 << 10  // POST /input body
	agentScreenshotMax = 256 << 20 // a 4K × 2 PNG is far smaller
	agentThumbnailMax  = 16 << 20  // a 1920-wide JPEG is far smaller
	agentErrorMax      = 64 << 10
	// agentClipboardMax bounds a clipboard JSON body: MaxBytes of text, each
	// byte escaped to at most 6.
	agentClipboardMax  = 6*clipboard.MaxBytes + 1024
	agentRectHeader    = "X-RC-Rect"
	agentCodeNoDesktop = "no_desktop"
	agentCodeBad       = "bad_request"
	agentCodeTooLarge  = "too_large"
	agentCodeInternal  = "internal"
)

// AgentOptions are the agent's injectable backends; zero fields mean the
// real ones.
type AgentOptions struct {
	// OpenCapturer opens the capturer of each /stream (default
	// screen.OpenCapturer).
	OpenCapturer CaptureOpener
	// Clipboard backs /clipboard (default the system clipboard).
	Clipboard Clipboard
}

type clipboardBody struct {
	Text string `json:"text"`
}

// agentDrainTimeout bounds how long a stopping agent waits for its live
// handlers (input sessions releasing held input, streams closing their
// capturers).
var agentDrainTimeout = 5 * time.Second

// agentCallTimeout bounds each short AgentClient call, and the wait for the
// response headers of a stream.
var agentCallTimeout = 10 * time.Second

// ServeAgent serves d on ln until ctx is done, then returns nil. It closes
// ln. The agent lives as long as the service does (its parent watch), so it
// is always there when a screenshot is asked for.
//
//	GET  /monitors                     → []Monitor
//	GET  /screenshot?monitor=          → PNG, X-RC-Rect: x,y,w,h
//	GET  /thumbnail?monitor=&maxw=     → JPEG, X-RC-Rect: x,y,w,h
//	POST /input                        ← InputEvent (at most 64 KiB)
//	GET  /stream?monitor=&fps=&quality= → application/x-rc-frames, until the client leaves
//	POST /input/stream                 ← JSON lines of InputEvent; 200 at once, ends with the session
//	GET  /clipboard                    → {"text"}
//	PUT  /clipboard                    ← {"text"}
//
// Errors are {"error":{"code","message"}}; code no_desktop is ErrNoDesktop,
// too_large is clipboard.ErrTooLarge. The streams have no time limit.
//
// On return the live handlers have finished (at most agentDrainTimeout is
// spent waiting): the process exits right after, and an input session must
// first release what it holds, or a key pressed with SendInput stays down.
func ServeAgent(ctx context.Context, ln net.Listener, d Desktop, opts AgentOptions) error {
	var live handlerSet
	srv := &http.Server{
		Handler:           agentHandler(d, opts, &live),
		ReadHeaderTimeout: 10 * time.Second,
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			srv.Close()
		case <-stop:
		}
	}()
	err := srv.Serve(ln)
	// Closing the connections ends the live handlers: their request
	// contexts are cancelled and their reads and writes fail.
	srv.Close()
	live.wait(agentDrainTimeout)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// handlerSet counts the running long-lived handlers so a stopping agent can
// wait for them.
type handlerSet struct {
	mu   sync.Mutex
	n    int
	idle chan struct{} // closed when n drops to 0
}

func (h *handlerSet) add() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.n == 0 {
		h.idle = make(chan struct{})
	}
	h.n++
}

func (h *handlerSet) done() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n--
	if h.n == 0 {
		close(h.idle)
	}
}

// wait waits until no handler runs, or for at most timeout.
func (h *handlerSet) wait(timeout time.Duration) {
	h.mu.Lock()
	idle := h.idle
	busy := h.n > 0
	h.mu.Unlock()
	if !busy {
		return
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-idle:
	case <-t.C:
	}
}

func agentHandler(d Desktop, opts AgentOptions, live *handlerSet) http.Handler {
	open, clip := opts.OpenCapturer, opts.Clipboard
	if open == nil {
		open = screen.OpenCapturer
	}
	if clip == nil {
		clip = systemClipboard{}
	}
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
		monitor, err := queryMonitor(r)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		png, rect, err := d.Screenshot(r.Context(), monitor)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		writeImage(w, "image/png", png, rect)
	})
	mux.HandleFunc("GET /thumbnail", func(w http.ResponseWriter, r *http.Request) {
		monitor, err := queryMonitor(r)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		maxw := ThumbnailDefaultWidth
		if v := r.URL.Query().Get("maxw"); v != "" {
			if maxw, err = strconv.Atoi(v); err != nil {
				writeAgentFailure(w, http.StatusBadRequest, agentCodeBad, "maxw must be a number")
				return
			}
		}
		if err := checkThumbnailWidth(maxw); err != nil {
			writeAgentError(w, err)
			return
		}
		jpg, rect, err := d.Thumbnail(r.Context(), monitor, maxw)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		writeImage(w, "image/jpeg", jpg, rect)
	})
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		live.add()
		defer live.done()
		o, err := StreamOptionsFromQuery(r.URL.Query())
		if err != nil {
			writeAgentError(w, err)
			return
		}
		o, c, err := openStream(r.Context(), d, open, o)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		// Deferred: closed only after Stream has returned, never during Next.
		defer c.Close()
		w.Header().Set("Content-Type", FramesContentType)
		w.WriteHeader(http.StatusOK)
		// Stream flushes every message; it ends when the client leaves
		// (r.Context() is cancelled and writes fail) or capturing fails
		// (after an 'E' message).
		_ = screen.Stream(r.Context(), c, o, screen.NewWriter(w))
	})
	mux.HandleFunc("POST /input/stream", func(w http.ResponseWriter, r *http.Request) {
		live.add()
		defer live.done()
		rc := http.NewResponseController(w)
		if err := rc.EnableFullDuplex(); err != nil {
			writeAgentError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if err := rc.Flush(); err != nil {
			return
		}
		// runInput releases held input on every way out. A session that
		// ends on bad input says why in the response body.
		if err := runInput(r.Context(), d, r.Body); err != nil {
			var bad *badRequestError
			if errors.As(err, &bad) {
				_ = json.NewEncoder(w).Encode(errorBody(agentCodeBad, err.Error()))
			}
		}
	})
	mux.HandleFunc("GET /clipboard", func(w http.ResponseWriter, r *http.Request) {
		text, err := clip.Get()
		if err != nil {
			writeAgentError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(clipboardBody{text})
	})
	mux.HandleFunc("PUT /clipboard", func(w http.ResponseWriter, r *http.Request) {
		var b clipboardBody
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, agentClipboardMax)).Decode(&b); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeAgentError(w, clipboard.ErrTooLarge)
				return
			}
			writeAgentFailure(w, http.StatusBadRequest, agentCodeBad, "invalid clipboard body: "+err.Error())
			return
		}
		if len(b.Text) > clipboard.MaxBytes {
			writeAgentError(w, clipboard.ErrTooLarge)
			return
		}
		if err := clip.Set(b.Text); err != nil {
			writeAgentError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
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

// queryMonitor parses ?monitor= (default -1, the whole virtual desktop).
func queryMonitor(r *http.Request) (int, error) {
	v := r.URL.Query().Get("monitor")
	if v == "" {
		return -1, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < -1 {
		return 0, badRequest("monitor must be -1 or a monitor index")
	}
	return n, nil
}

func writeImage(w http.ResponseWriter, contentType string, data []byte, rect Rect) {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set(agentRectHeader, fmt.Sprintf("%d,%d,%d,%d", rect.X, rect.Y, rect.W, rect.H))
	_, _ = w.Write(data)
}

type agentErrorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func errorBody(code, msg string) agentErrorBody {
	var b agentErrorBody
	b.Error.Code, b.Error.Message = code, msg
	return b
}

func writeAgentError(w http.ResponseWriter, err error) {
	var bad *badRequestError
	switch {
	case errors.Is(err, ErrNoDesktop):
		writeAgentFailure(w, http.StatusConflict, agentCodeNoDesktop, err.Error())
	case errors.As(err, &bad):
		writeAgentFailure(w, http.StatusBadRequest, agentCodeBad, err.Error())
	case errors.Is(err, clipboard.ErrTooLarge):
		writeAgentFailure(w, http.StatusRequestEntityTooLarge, agentCodeTooLarge, err.Error())
	default:
		writeAgentFailure(w, http.StatusInternalServerError, agentCodeInternal, err.Error())
	}
}

func writeAgentFailure(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody(code, msg))
}

// AgentClient is the Desktop of a session agent, reached through dial.
type AgentClient struct {
	hc *http.Client
}

// NewAgentClient returns a Desktop and Live that forwards every call to the
// agent reached by dial, each on its own connection. Short calls have a 10 s
// timeout; streams only wait at most that long for the agent to answer and
// then live until their context ends or they are closed. When dial fails
// (no agent yet) the calls return ErrNoDesktop.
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
		// agent.
		DisableKeepAlives:  true,
		DisableCompression: true,
	}}}
}

// noHelperError is a failed dial: the agent is not running (yet).
type noHelperError struct{ cause error }

func (e *noHelperError) Error() string        { return "the desktop helper isn't running yet" }
func (e *noHelperError) Unwrap() error        { return e.cause }
func (e *noHelperError) Is(target error) bool { return target == ErrNoDesktop }

// lostError is a connection that broke in the middle of a call: the agent
// was killed or exited (typically a console session switch).
type lostError struct{ cause error }

func (e *lostError) Error() string {
	return "the desktop helper went away (the console session may have changed)"
}
func (e *lostError) Unwrap() error        { return e.cause }
func (e *lostError) Is(target error) bool { return target == ErrNoDesktop }

// connLost reports whether err means the agent's end of the connection
// closed: EOF, reset, or a broken Windows pipe.
func connLost(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	// ERROR_BROKEN_PIPE, ERROR_NO_DATA, ERROR_PIPE_NOT_CONNECTED.
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && (errno == 109 || errno == 232 || errno == 233)
}

// transportError wraps a failure while talking to the agent.
func transportError(what string, err error) error {
	if connLost(err) {
		return &lostError{err}
	}
	return fmt.Errorf("desktop helper: %s%w", what, err)
}

// agentError is an error answered by the agent.
type agentError struct {
	msg      string
	sentinel error // ErrNoDesktop, ErrBadRequest, clipboard.ErrTooLarge or nil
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
		return nil, nil, doError(err)
	}
	if resp.StatusCode/100 != 2 {
		defer cancel()
		defer resp.Body.Close()
		return nil, nil, decodeAgentError(resp)
	}
	return resp, func() { resp.Body.Close(); cancel() }, nil
}

// doError maps a failed request: a failed dial stays noHelperError.
func doError(err error) error {
	var nh *noHelperError
	if errors.As(err, &nh) {
		return nh
	}
	return transportError("", err)
}

// open starts a long-lived request on its own connection. Only the wait for
// the response headers is bounded (by agentCallTimeout); the body lives
// until ctx ends or the caller calls cancel, which also drops the
// connection.
func (c *AgentClient) open(ctx context.Context, method, path string, body io.Reader) (resp *http.Response, cancel context.CancelFunc, err error) {
	ctx, cancel = context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, body)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-ndjson")
	}
	timer := time.AfterFunc(agentCallTimeout, cancel)
	resp, err = c.hc.Do(req)
	if !timer.Stop() { // fired: ctx is cancelled
		if err == nil {
			resp.Body.Close()
		}
		cancel()
		return nil, nil, fmt.Errorf("desktop helper: no answer within %s: %w", agentCallTimeout, context.DeadlineExceeded)
	}
	if err != nil {
		cancel()
		return nil, nil, doError(err)
	}
	if resp.StatusCode/100 != 2 {
		defer cancel()
		defer resp.Body.Close()
		return nil, nil, decodeAgentError(resp)
	}
	return resp, cancel, nil
}

func decodeAgentError(resp *http.Response) error {
	var b agentErrorBody
	_ = json.NewDecoder(io.LimitReader(resp.Body, agentErrorMax)).Decode(&b)
	msg := b.Error.Message
	if msg == "" {
		msg = "desktop helper: " + resp.Status
	}
	switch b.Error.Code {
	case agentCodeNoDesktop:
		return &agentError{msg, ErrNoDesktop}
	case agentCodeTooLarge:
		return &agentError{msg, clipboard.ErrTooLarge}
	case agentCodeBad:
		return &agentError{msg, ErrBadRequest}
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
		return nil, transportError("monitors: ", err)
	}
	return mons, nil
}

// Screenshot implements Desktop.
func (c *AgentClient) Screenshot(ctx context.Context, monitor int) ([]byte, Rect, error) {
	return c.image(ctx, "/screenshot?monitor="+strconv.Itoa(monitor), "screenshot: ", agentScreenshotMax)
}

// Thumbnail implements Desktop.
func (c *AgentClient) Thumbnail(ctx context.Context, monitor, maxw int) ([]byte, Rect, error) {
	path := "/thumbnail?monitor=" + strconv.Itoa(monitor) + "&maxw=" + strconv.Itoa(maxw)
	return c.image(ctx, path, "thumbnail: ", agentThumbnailMax)
}

// image fetches an image answered with its X-RC-Rect.
func (c *AgentClient) image(ctx context.Context, path, what string, max int64) ([]byte, Rect, error) {
	resp, done, err := c.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, Rect{}, err
	}
	defer done()
	rect, err := parseAgentRect(resp.Header.Get(agentRectHeader))
	if err != nil {
		return nil, Rect{}, err
	}
	data, err := readBounded(resp.Body, resp.ContentLength, max)
	if err != nil {
		return nil, Rect{}, transportError(what, err)
	}
	return data, rect, nil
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

// Stream implements Live: the agent's /stream, on a dedicated connection.
func (c *AgentClient) Stream(ctx context.Context, o screen.Options) (io.ReadCloser, error) {
	resp, cancel, err := c.open(ctx, http.MethodGet, "/stream?"+StreamQuery(o).Encode(), nil)
	if err != nil {
		return nil, err
	}
	return &agentStream{body: resp.Body, cancel: cancel}, nil
}

// agentStream is a /stream body whose broken connection reads as
// ErrNoDesktop (the agent went away).
type agentStream struct {
	body   io.ReadCloser
	cancel context.CancelFunc
	closed atomic.Bool
}

func (s *agentStream) Read(p []byte) (int, error) {
	n, err := s.body.Read(p)
	if err != nil && err != io.EOF && !s.closed.Load() {
		err = transportError("stream: ", err)
	}
	return n, err
}

func (s *agentStream) Close() error {
	s.closed.Store(true)
	s.cancel()
	return s.body.Close()
}

// InputStream implements Live: the agent's /input/stream, on a dedicated
// connection. The agent answers at once and ends its response when the
// session ends; from then on writes fail.
func (c *AgentClient) InputStream(ctx context.Context) (io.WriteCloser, error) {
	pr, pw := io.Pipe()
	resp, cancel, err := c.open(ctx, http.MethodPost, "/input/stream", pr)
	if err != nil {
		pr.Close()
		return nil, err
	}
	in := &agentInput{pw: pw, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(in.done)
		ended := inputEnd(resp.Body)
		resp.Body.Close()
		pr.CloseWithError(ended) // unblocks and fails further writes
	}()
	return in, nil
}

// inputEnd waits for the end of an /input/stream response and returns why
// the session ended.
func inputEnd(body io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(body, agentErrorMax))
	if err != nil {
		return transportError("input: ", err)
	}
	var b agentErrorBody
	if json.Unmarshal(data, &b) == nil && b.Error.Message != "" {
		return &agentError{msg: "desktop helper: " + b.Error.Message}
	}
	return errInputEnded
}

type agentInput struct {
	pw     *io.PipeWriter
	cancel context.CancelFunc
	done   chan struct{}
}

func (in *agentInput) Write(p []byte) (int, error) { return in.pw.Write(p) }

// Close ends the session and waits (at most agentCallTimeout) for the agent
// to confirm it released held input; it drops the connection either way,
// which also makes the agent release.
func (in *agentInput) Close() error {
	_ = in.pw.Close()
	t := time.NewTimer(agentCallTimeout)
	select {
	case <-in.done:
	case <-t.C:
	}
	t.Stop()
	in.cancel()
	<-in.done
	return nil
}

// ClipboardGet implements Live.
func (c *AgentClient) ClipboardGet(ctx context.Context) (string, error) {
	resp, done, err := c.call(ctx, http.MethodGet, "/clipboard", nil)
	if err != nil {
		return "", err
	}
	defer done()
	var b clipboardBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, agentClipboardMax)).Decode(&b); err != nil {
		return "", transportError("clipboard: ", err)
	}
	if len(b.Text) > clipboard.MaxBytes {
		return "", clipboard.ErrTooLarge
	}
	return b.Text, nil
}

// ClipboardSet implements Live.
func (c *AgentClient) ClipboardSet(ctx context.Context, text string) error {
	if len(text) > clipboard.MaxBytes {
		return clipboard.ErrTooLarge
	}
	body, err := json.Marshal(clipboardBody{text})
	if err != nil {
		return err
	}
	_, done, err := c.call(ctx, http.MethodPut, "/clipboard", body)
	if err != nil {
		return err
	}
	done()
	return nil
}

var (
	_ Desktop = (*AgentClient)(nil)
	_ Live    = (*AgentClient)(nil)
)

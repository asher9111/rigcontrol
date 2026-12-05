package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net/url"
	"strconv"
	"time"

	"rigcontrol/internal/clipboard"
	"rigcontrol/internal/screen"
)

// FramesContentType is the media type of a Live.Stream body.
const FramesContentType = "application/x-rc-frames"

// Live is the live-session side of a desktop: a frame stream of one
// monitor, a long-lived input stream and the text clipboard.
type Live interface {
	// Stream streams monitor o.Monitor (index in Monitors order) in the
	// application/x-rc-frames format until ctx ends or the reader is
	// closed. Zero FPS and Quality mean 10 and balanced.
	Stream(ctx context.Context, o screen.Options) (io.ReadCloser, error)
	// InputStream starts an input session fed with JSON lines of
	// InputEvent. Close ends it; the far end then releases every key and
	// button still held, as it does when the stream breaks for any reason.
	InputStream(ctx context.Context) (io.WriteCloser, error)
	ClipboardGet(ctx context.Context) (string, error)
	ClipboardSet(ctx context.Context, text string) error
}

// Clipboard is the text clipboard behind Live (injectable for tests).
type Clipboard interface {
	Get() (string, error)
	Set(text string) error
}

// CaptureOpener opens a capturer of monitor, whose virtual-desktop rect the
// caller resolved (screen.OpenCapturer in production).
type CaptureOpener func(monitor int, rect image.Rectangle) (screen.Capturer, error)

type systemClipboard struct{}

func (systemClipboard) Get() (string, error) { return clipboard.Get() }
func (systemClipboard) Set(s string) error   { return clipboard.Set(s) }

const (
	defaultFPS = 10
	// inputLineMax bounds one JSON line of the input stream.
	inputLineMax = 64 << 10
)

// displayCheckEvery is how often a stream re-resolves its monitor's rect.
var displayCheckEvery = 3 * time.Second

// errDisplayChanged ends a stream whose monitor moved, resized or went away:
// the header told the viewer the old rect, so it has to reopen.
var errDisplayChanged = errors.New("the display layout changed; reopen the stream")

// errInputEnded fails writes to an input stream whose far end has ended.
var errInputEnded = errors.New("desktop: the input session ended")

// badRequestError is a request that can never succeed as asked (unknown
// monitor, option out of range); the agent answers it with 400.
type badRequestError struct{ msg string }

func (e *badRequestError) Error() string { return e.msg }

// Is makes a bad request match ErrBadRequest.
func (e *badRequestError) Is(target error) bool { return target == ErrBadRequest }

func badRequest(format string, a ...any) error {
	return &badRequestError{fmt.Sprintf(format, a...)}
}

// StreamOptionsFromQuery parses ?monitor&fps&quality (defaults 0, 10,
// balanced) and validates the result.
func StreamOptionsFromQuery(q url.Values) (screen.Options, error) {
	o := screen.Options{FPS: defaultFPS}
	var err error
	if v := q.Get("monitor"); v != "" {
		if o.Monitor, err = strconv.Atoi(v); err != nil {
			return screen.Options{}, badRequest("monitor must be a number, got %q", v)
		}
	}
	if v := q.Get("fps"); v != "" {
		if o.FPS, err = strconv.Atoi(v); err != nil {
			return screen.Options{}, badRequest("fps must be a number, got %q", v)
		}
	}
	if o.Quality, err = screen.ParseQuality(q.Get("quality")); err != nil {
		return screen.Options{}, badRequest("%s", err)
	}
	if err := o.Validate(); err != nil {
		return screen.Options{}, badRequest("%s", err)
	}
	return o, nil
}

// StreamQuery encodes o for StreamOptionsFromQuery (zero FPS and Quality
// are left out, i.e. defaulted).
func StreamQuery(o screen.Options) url.Values {
	q := url.Values{"monitor": {strconv.Itoa(o.Monitor)}}
	if o.FPS != 0 {
		q.Set("fps", strconv.Itoa(o.FPS))
	}
	if o.Quality != "" {
		q.Set("quality", string(o.Quality))
	}
	return q
}

// monitorRect resolves monitor (index in d.Monitors order).
func monitorRect(ctx context.Context, d Desktop, monitor int) (image.Rectangle, error) {
	mons, err := d.Monitors(ctx)
	if err != nil {
		return image.Rectangle{}, err
	}
	if monitor < 0 || monitor >= len(mons) {
		return image.Rectangle{}, badRequest("monitor %d does not exist (have %d)", monitor, len(mons))
	}
	r := mons[monitor].Rect
	return image.Rect(r.X, r.Y, r.X+r.W, r.Y+r.H), nil
}

// openStream defaults and validates o, resolves its monitor and opens a
// capturer for it. The caller closes the capturer after screen.Stream has
// returned (never while Next runs).
func openStream(ctx context.Context, d Desktop, open CaptureOpener, o screen.Options) (screen.Options, screen.Capturer, error) {
	if o.FPS == 0 {
		o.FPS = defaultFPS
	}
	if o.Quality == "" {
		o.Quality = screen.QualityBalanced
	}
	if err := o.Validate(); err != nil {
		return o, nil, badRequest("%s", err)
	}
	rect, err := monitorRect(ctx, d, o.Monitor)
	if err != nil {
		return o, nil, err
	}
	c, err := open(o.Monitor, rect)
	if err != nil {
		return o, nil, err
	}
	return o, &rectWatch{
		Capturer: c,
		rect:     rect,
		current:  func() (image.Rectangle, error) { return monitorRect(ctx, d, o.Monitor) },
		checked:  time.Now(),
	}, nil
}

// rectWatch ends a stream (Next fails with errDisplayChanged) when its
// monitor's rect changes or the monitor disappears, e.g. after a display
// mode change: a capturer's rect is fixed and the viewer was told it.
// Failures to enumerate (a desktop switch) are ignored.
type rectWatch struct {
	screen.Capturer
	rect    image.Rectangle
	current func() (image.Rectangle, error)
	checked time.Time
}

func (w *rectWatch) Next(timeout time.Duration) (*image.RGBA, []image.Rectangle, error) {
	if time.Since(w.checked) >= displayCheckEvery {
		w.checked = time.Now()
		r, err := w.current()
		var bad *badRequestError
		if (err == nil && r != w.rect) || errors.As(err, &bad) {
			return nil, nil, errDisplayChanged
		}
	}
	return w.Capturer.Next(timeout)
}

// runInput applies JSON lines of InputEvent from r to d until r ends (nil),
// a line is malformed or over 64 KiB, or reading fails (the connection
// broke, ctx ended). However it returns, panics included, every key and
// button still held is released first. An event the desktop rejects (UIPI,
// a desktop switch) is skipped: one failed event does not end the session.
func runInput(ctx context.Context, d Desktop, r io.Reader) error {
	s := NewInputSession(d)
	defer s.ReleaseAll(ctx)
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, inputLineMax+2) // a 64 KiB line plus CRLF
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev InputEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return badRequest("invalid input event: %s", err)
		}
		_ = s.Apply(ctx, ev)
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return badRequest("an input event line is over %d bytes", inputLineMax)
		}
		return err
	}
	return nil
}

// procLive implements Live in this process over d.
type procLive struct {
	d    Desktop
	open CaptureOpener
	clip Clipboard
}

func (l *procLive) Stream(ctx context.Context, o screen.Options) (io.ReadCloser, error) {
	o, c, err := openStream(ctx, l.d, l.open, o)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	// screen.Stream waits for a write in flight, so ending ctx must unblock
	// a write nobody reads.
	stop := context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := screen.Stream(ctx, c, o, screen.NewWriter(pw))
		_ = c.Close()
		stop()
		pw.CloseWithError(err) // nil: EOF
	}()
	return &procStream{PipeReader: pr, cancel: cancel, done: done}, nil
}

type procStream struct {
	*io.PipeReader
	cancel context.CancelFunc
	done   <-chan struct{}
}

// Close ends the stream and returns once the capturer is closed.
func (s *procStream) Close() error {
	s.cancel()
	_ = s.PipeReader.Close()
	<-s.done
	return nil
}

func (l *procLive) InputStream(ctx context.Context) (io.WriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	stop := context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stop()
		err := runInput(ctx, l.d, pr)
		if err == nil {
			err = errInputEnded
		}
		pr.CloseWithError(err) // fails further writes
	}()
	return &procInput{PipeWriter: pw, done: done}, nil
}

type procInput struct {
	*io.PipeWriter
	done <-chan struct{}
}

// Close ends the session and returns once held input is released.
func (w *procInput) Close() error {
	_ = w.PipeWriter.Close()
	<-w.done
	return nil
}

func (l *procLive) ClipboardGet(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return l.clip.Get()
}

func (l *procLive) ClipboardSet(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(text) > clipboard.MaxBytes {
		return clipboard.ErrTooLarge
	}
	return l.clip.Set(text)
}

// live is the in-process Live of the real screen, input and clipboard.
func (l *Local) live() *procLive {
	return &procLive{d: l, open: screen.OpenCapturer, clip: systemClipboard{}}
}

// Stream implements Live.
func (l *Local) Stream(ctx context.Context, o screen.Options) (io.ReadCloser, error) {
	return l.live().Stream(ctx, o)
}

// InputStream implements Live.
func (l *Local) InputStream(ctx context.Context) (io.WriteCloser, error) {
	return l.live().InputStream(ctx)
}

// ClipboardGet implements Live.
func (l *Local) ClipboardGet(ctx context.Context) (string, error) {
	return l.live().ClipboardGet(ctx)
}

// ClipboardSet implements Live.
func (l *Local) ClipboardSet(ctx context.Context, text string) error {
	return l.live().ClipboardSet(ctx, text)
}

var (
	_ Desktop = (*Local)(nil)
	_ Live    = (*Local)(nil)
)

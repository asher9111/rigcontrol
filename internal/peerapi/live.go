package peerapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/clipboard"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/sas"
	"rigcontrol/internal/screen"
)

const (
	// maxClipboardBody bounds a clipboard PUT: MaxBytes of text, JSON-escaped
	// (a control character takes 6 bytes), plus the envelope.
	maxClipboardBody = 6*clipboard.MaxBytes + 1024
	maxThumbnailSize = 16 << 20
	// inputCloseWait bounds how long InputStream.Close waits for the peer's
	// answer once the body has ended.
	inputCloseWait = 10 * time.Second
)

func (s *Server) registerLive() {
	s.Mux.Handle("GET /v1/screen/stream", s.Member(s.handleScreenStream))
	s.Mux.Handle("POST /v1/input/stream", s.Member(s.handleInputStream))
	s.Mux.Handle("GET /v1/clipboard", s.Member(s.handleClipboardGet))
	s.Mux.Handle("PUT /v1/clipboard", s.Member(s.handleClipboardSet))
	s.Mux.Handle("GET /v1/thumbnail", s.Member(s.handleThumbnail))
	s.Mux.Handle("POST /v1/sas", s.Member(s.handleSAS))
}

func (s *Server) liveOrFail(w http.ResponseWriter) desktop.Live {
	if s.Live == nil {
		WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, notAvailable)
		return nil
	}
	return s.Live
}

// writeLiveError maps live-session errors to peer API errors.
func writeLiveError(w http.ResponseWriter, err error) {
	if errors.Is(err, clipboard.ErrTooLarge) {
		WriteError(w, http.StatusRequestEntityTooLarge, CodeBadRequest, err.Error())
		return
	}
	writeSystemError(w, err)
}

// sessionID is a random id tying a stream's start entry to its end entry.
func sessionID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// auditStart records that a long-lived request began; the end entry is the
// ordinary one written when the handler returns.
func (s *Server) auditStart(r *http.Request, action string, args map[string]any) {
	if s.Audit == nil {
		return
	}
	p := PeerFrom(r.Context())
	s.Audit.Write(audit.Event{Time: time.Now().UTC(), Peer: p.Name, PeerFP: p.FP, Action: action, Args: args, Result: "started"})
}

func (s *Server) handleScreenStream(w http.ResponseWriter, r *http.Request) {
	live := s.liveOrFail(w)
	if live == nil {
		return
	}
	o, err := desktop.StreamOptionsFromQuery(r.URL.Query())
	if err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	args := map[string]any{"monitor": o.Monitor, "fps": o.FPS, "quality": string(o.Quality), "session": sessionID()}
	rc, err := live.Stream(r.Context(), o)
	if err != nil {
		writeLiveError(w, err)
		return
	}
	defer rc.Close()
	s.auditStart(r, "screen stream start", args)
	start := time.Now()
	var n int64
	defer func() {
		for k, v := range args {
			noteAudit(r, k, v)
		}
		noteAudit(r, "duration_s", int(time.Since(start).Seconds()))
		noteAudit(r, "bytes", n)
	}()

	w.Header().Set("Content-Type", desktop.FramesContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	rcw := http.NewResponseController(w)
	_ = rcw.Flush()
	buf := make([]byte, 64<<10)
	for {
		k, rerr := rc.Read(buf)
		if k > 0 {
			wn, werr := w.Write(buf[:k])
			n += int64(wn)
			if werr != nil {
				return
			}
			if rcw.Flush() != nil {
				return
			}
		}
		if rerr != nil {
			return
		}
	}
}

// lineCounter counts the newline-terminated JSON lines passing through.
type lineCounter struct {
	w io.Writer
	n int
}

func (c *lineCounter) Write(p []byte) (int, error) {
	k, err := c.w.Write(p)
	c.n += bytes.Count(p[:k], []byte{'\n'})
	return k, err
}

func (s *Server) handleInputStream(w http.ResponseWriter, r *http.Request) {
	live := s.liveOrFail(w)
	if live == nil {
		return
	}
	in, err := live.InputStream(r.Context())
	if err != nil {
		writeLiveError(w, err)
		return
	}
	// HTTP/1.1 (the control pipe) refuses to read the body once the response
	// has started unless told otherwise; HTTP/2 needs nothing.
	_ = http.NewResponseController(w).EnableFullDuplex()
	session := sessionID()
	s.auditStart(r, "input stream start", map[string]any{"session": session})
	noteAudit(r, "session", session)
	start := time.Now()
	lc := &lineCounter{w: in}
	_, copyErr := io.Copy(lc, r.Body)
	closeErr := in.Close()
	noteAudit(r, "events", lc.n)
	noteAudit(r, "duration_s", int(time.Since(start).Seconds()))
	switch {
	case closeErr != nil:
		writeLiveError(w, closeErr)
	case copyErr != nil && r.Context().Err() == nil:
		// The far end ended the session (or the body broke): say so.
		writeLiveError(w, copyErr)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

type clipboardBody struct {
	Text string `json:"text"`
}

func (s *Server) handleClipboardGet(w http.ResponseWriter, r *http.Request) {
	live := s.liveOrFail(w)
	if live == nil {
		return
	}
	text, err := live.ClipboardGet(r.Context())
	if err != nil {
		writeLiveError(w, err)
		return
	}
	noteAudit(r, "text_len", len(text))
	WriteJSON(w, http.StatusOK, clipboardBody{text})
}

func (s *Server) handleClipboardSet(w http.ResponseWriter, r *http.Request) {
	live := s.liveOrFail(w)
	if live == nil {
		return
	}
	var b clipboardBody
	if err := decodeLimited(w, r, maxClipboardBody, &b); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeLiveError(w, clipboard.ErrTooLarge)
			return
		}
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	noteAudit(r, "text_len", len(b.Text))
	if len(b.Text) > clipboard.MaxBytes {
		writeLiveError(w, clipboard.ErrTooLarge)
		return
	}
	if err := live.ClipboardSet(r.Context(), b.Text); err != nil {
		writeLiveError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleThumbnail is not audited per request: a viewer polls it.
func (s *Server) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	d := s.desktopOrFail(w)
	if d == nil {
		return
	}
	monitor, ok := queryMonitor(w, r)
	if !ok {
		return
	}
	maxw := desktop.ThumbnailDefaultWidth
	if v := r.URL.Query().Get("maxw"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			WriteError(w, http.StatusBadRequest, CodeBadRequest, "maxw must be a number")
			return
		}
		maxw = n
	}
	if maxw < desktop.ThumbnailMinWidth || maxw > desktop.ThumbnailMaxWidth {
		WriteError(w, http.StatusBadRequest, CodeBadRequest,
			fmt.Sprintf("maxw must be %d to %d", desktop.ThumbnailMinWidth, desktop.ThumbnailMaxWidth))
		return
	}
	jpg, rect, err := d.Thumbnail(r.Context(), monitor, maxw)
	if err != nil {
		writeLiveError(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set(rectHeader, fmt.Sprintf("%d,%d,%d,%d", rect.X, rect.Y, rect.W, rect.H))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(jpg)
}

// ScreenStream opens the peer's live frame stream (application/x-rc-frames,
// read it with screen.NewReader). Closing the result ends the stream. There
// is deliberately no timeout: ctx ends it.
func (c *Client) ScreenStream(ctx context.Context, o screen.Options) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/v1/screen/stream?"+desktop.StreamQuery(o).Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, mapRemote(decodeError(resp))
	}
	return resp.Body, nil
}

// InputStream opens the peer's input session: write JSON lines of
// desktop.InputEvent to the result. The request runs in the background; if
// it fails the error comes back from the next Write or from Close. Close
// ends the session, waits (bounded) for the peer's answer and returns its
// error, if any.
func (c *Client) InputStream(ctx context.Context) (io.WriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/v1/input/stream", pr)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	s := &inputStream{PipeWriter: pw, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		defer cancel()
		resp, err := c.HTTP.Do(req)
		if err == nil {
			if resp.StatusCode/100 != 2 {
				err = mapRemote(decodeError(resp))
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
		}
		s.err = err
		if err == nil {
			err = errInputEnded
		}
		pr.CloseWithError(err) // fails further writes with the reason
	}()
	return s, nil
}

var errInputEnded = errors.New("the peer ended the input session")

type inputStream struct {
	*io.PipeWriter
	cancel context.CancelFunc
	done   chan struct{}
	err    error // the request's result; valid after done is closed
	closed atomic.Bool
}

// Write sends p. When the request has already ended, it fails with the
// peer's answer rather than a pipe error.
func (s *inputStream) Write(p []byte) (int, error) {
	n, err := s.PipeWriter.Write(p)
	if err != nil && !s.closed.Load() {
		// The transport may close the pipe a moment before the result is
		// recorded; give it a short while.
		select {
		case <-s.done:
			if s.err != nil {
				return n, s.err
			}
			return n, errInputEnded
		case <-time.After(time.Second):
		}
	}
	return n, err
}

// Close ends the body, then returns the peer's answer (nil when it accepted
// the session's end).
func (s *inputStream) Close() error {
	s.closed.Store(true)
	_ = s.PipeWriter.Close()
	t := time.NewTimer(inputCloseWait)
	defer t.Stop()
	select {
	case <-s.done:
		return s.err
	case <-t.C:
		s.cancel()
		<-s.done
		return errors.New("timed out waiting for the peer to end the input session")
	}
}

// ClipboardGet reads the peer's clipboard text.
func (c *Client) ClipboardGet(ctx context.Context) (string, error) {
	var b clipboardBody
	if err := c.Do(ctx, http.MethodGet, "/v1/clipboard", nil, &b); err != nil {
		return "", mapClipboard(err)
	}
	return b.Text, nil
}

// ClipboardSet replaces the peer's clipboard text.
func (c *Client) ClipboardSet(ctx context.Context, text string) error {
	return mapClipboard(c.Do(ctx, http.MethodPut, "/v1/clipboard", clipboardBody{text}, nil))
}

// mapClipboard makes a 413 match clipboard.ErrTooLarge.
func mapClipboard(err error) error {
	var pe *Error
	if errors.As(err, &pe) && pe.Status == http.StatusRequestEntityTooLarge {
		return &remoteError{pe, clipboard.ErrTooLarge}
	}
	return mapRemote(err)
}

// Thumbnail fetches a JPEG of the peer's monitor (-1: the whole desktop)
// at most maxw wide, with the rectangle it covers.
func (c *Client) Thumbnail(ctx context.Context, monitor, maxw int) ([]byte, desktop.Rect, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.Base+"/v1/thumbnail?monitor="+strconv.Itoa(monitor)+"&maxw="+strconv.Itoa(maxw), nil)
	if err != nil {
		return nil, desktop.Rect{}, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, desktop.Rect{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, desktop.Rect{}, mapRemote(decodeError(resp))
	}
	rect, err := parseRect(resp.Header.Get(rectHeader))
	if err != nil {
		return nil, desktop.Rect{}, err
	}
	jpg, err := io.ReadAll(io.LimitReader(resp.Body, maxThumbnailSize))
	if err != nil {
		return nil, desktop.Rect{}, err
	}
	return jpg, rect, nil
}

// ErrNotService matches the error of a SAS call to a node that is not the
// installed service.
var ErrNotService = errors.New("Ctrl+Alt+Del needs the installed service")

// handleSAS sends Ctrl+Alt+Del to the console (Server.SAS is set in service
// mode only).
func (s *Server) handleSAS(w http.ResponseWriter, r *http.Request) {
	if s.SAS == nil {
		WriteError(w, http.StatusServiceUnavailable, CodeNotService, ErrNotService.Error())
		return
	}
	if err := s.SAS(); err != nil {
		if errors.Is(err, sas.ErrUnavailable) {
			WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, err.Error())
			return
		}
		WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SAS sends Ctrl+Alt+Del to the peer's console. The error matches
// ErrNotService when the peer is not the installed service.
func (c *Client) SAS(ctx context.Context) error {
	err := c.Do(ctx, http.MethodPost, "/v1/sas", nil, nil)
	var pe *Error
	if errors.As(err, &pe) && pe.Code == CodeNotService {
		err = &remoteError{pe, ErrNotService}
	}
	return err
}

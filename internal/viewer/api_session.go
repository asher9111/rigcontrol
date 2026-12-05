package viewer

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"rigcontrol/internal/desktop"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/screen"
)

const (
	// rectsMaxAge is how long a session trusts its cached monitor rects (R2)
	// before refreshing them in the background.
	rectsMaxAge = 30 * time.Second
	// rectsRetry spaces background refreshes after a failed one.
	rectsRetry = 5 * time.Second
	// sysInfoTimeout bounds the SysInfo call that refreshes them.
	sysInfoTimeout = 5 * time.Second
	// maxHeaderPayload bounds the 'H' payload getStream decodes.
	maxHeaderPayload = 4 << 10
	// maxInputBatch bounds one POST /input body.
	maxInputBatch = 1 << 20
)

// MapNormalized maps a position normalised to the monitor (0..1 each way,
// clamped) to virtual-desktop pixels of r: 0 is the first pixel, 1 the last.
func MapNormalized(nx, ny float64, r desktop.Rect) (x, y int) {
	return r.X + scaleUnit(nx, r.W), r.Y + scaleUnit(ny, r.H)
}

func scaleUnit(v float64, n int) int {
	if math.IsNaN(v) || v < 0 {
		v = 0
	} else if v > 1 {
		v = 1
	}
	return int(math.Round(v * float64(max(n-1, 0))))
}

// liveSession is the back end of one machine's session window: its
// persistent node input stream and its cache of monitor rects.
type liveSession struct {
	bg context.Context // parent of background rect refreshes; ends with the server

	// wmu serialises input batches, so events reach the node in order.
	wmu sync.Mutex
	// lastX, lastY are the last pointer position sent (hasPos: any sent);
	// guarded by wmu.
	lastX, lastY int
	hasPos       bool

	mu         sync.Mutex // guards the fields below
	in         io.WriteCloser
	mons       []desktop.Monitor
	monsAt     time.Time // zero: refresh soon
	refreshing bool      // a background refresh is running
	triedAt    time.Time // start of the last background refresh
	closing    bool      // the server is closing: open no more input streams
}

func (s *Server) registerSession() {
	s.mux.HandleFunc("/api/m/{m}/stream", methods(map[string]http.HandlerFunc{"GET": s.getStream}))
	s.mux.HandleFunc("/api/m/{m}/input", methods(map[string]http.HandlerFunc{"POST": s.postInput}))
	s.mux.HandleFunc("/api/m/{m}/input/close", methods(map[string]http.HandlerFunc{"POST": s.postInputClose}))
	s.mux.HandleFunc("/api/m/{m}/clipboard/push", methods(map[string]http.HandlerFunc{"POST": s.postClipPush}))
	s.mux.HandleFunc("/api/m/{m}/clipboard/pull", methods(map[string]http.HandlerFunc{"POST": s.postClipPull}))
	s.mux.HandleFunc("/api/m/{m}/sas", methods(map[string]http.HandlerFunc{"POST": s.postSAS}))
}

// liveFor returns machine m's session state, creating it.
func (s *Server) liveFor(m string) *liveSession {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	ls := s.live[m]
	if ls == nil {
		ls = &liveSession{bg: s.liveCtx}
		s.live[m] = ls
	}
	return ls
}

// closeLive ends every session's node input stream (the rig then releases
// whatever is still held) and waits for the node to confirm, bounded by the
// client's own wait.
func (s *Server) closeLive() {
	s.liveMu.Lock()
	all := make([]*liveSession, 0, len(s.live))
	for _, ls := range s.live {
		all = append(all, ls)
	}
	s.liveMu.Unlock()
	var wg sync.WaitGroup
	for _, ls := range all {
		ls.mu.Lock()
		ls.closing = true
		ls.mu.Unlock()
		wg.Add(1)
		go func() { defer wg.Done(); ls.closeInput() }()
	}
	wg.Wait()
	s.liveCancel()
}

// closeInput ends the current input stream, if any, and waits for it.
func (ls *liveSession) closeInput() {
	ls.mu.Lock()
	in := ls.in
	ls.in = nil
	ls.mu.Unlock()
	if in != nil {
		_ = in.Close()
	}
}

// drop forgets in (when it is still current) and closes it in the background.
func (ls *liveSession) drop(in io.WriteCloser) {
	ls.mu.Lock()
	if ls.in == in {
		ls.in = nil
	}
	ls.mu.Unlock()
	go func() { _ = in.Close() }()
}

// input returns the open input stream, opening one on c when there is none.
func (ls *liveSession) input(ctx context.Context, c *peerapi.Client) (io.WriteCloser, error) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closing {
		return nil, errors.New("the viewer is closing")
	}
	if ls.in == nil {
		in, err := c.InputStream(ctx)
		if err != nil {
			return nil, err
		}
		ls.in = in
	}
	return ls.in, nil
}

var errNoMonitor = errors.New("no such monitor")

// rect returns monitor's virtual-desktop rect (R2). A monitor in the cache
// is served from it at once — input never waits on the node — and a cache
// older than rectsMaxAge, or invalidated, is refreshed in the background.
// Only a monitor the cache does not know waits for the node's SysInfo.
func (ls *liveSession) rect(ctx context.Context, c *peerapi.Client, monitor int) (desktop.Rect, error) {
	ls.mu.Lock()
	cached, known := monitorAt(ls.mons, monitor)
	if known {
		if ls.monsAt.IsZero() || time.Since(ls.monsAt) >= rectsMaxAge {
			ls.refreshLocked(c, false)
		}
		ls.mu.Unlock()
		return cached, nil
	}
	ls.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, sysInfoTimeout)
	defer cancel()
	info, err := c.SysInfo(ctx)
	if err != nil {
		return desktop.Rect{}, err
	}
	ls.mu.Lock()
	ls.mons, ls.monsAt = info.Monitors, time.Now()
	ls.mu.Unlock()
	if r, ok := monitorAt(info.Monitors, monitor); ok {
		return r, nil
	}
	return desktop.Rect{}, fmt.Errorf("%w: monitor %d (the PC has %d)", errNoMonitor, monitor, len(info.Monitors))
}

// refreshLocked starts a background SysInfo that replaces the cached rects,
// unless one is running or (without force) the last one started less than
// rectsRetry ago. ls.mu must be held.
func (ls *liveSession) refreshLocked(c *peerapi.Client, force bool) {
	if ls.refreshing || ls.closing || (!force && time.Since(ls.triedAt) < rectsRetry) {
		return
	}
	ls.refreshing, ls.triedAt = true, time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(ls.bg, sysInfoTimeout)
		defer cancel()
		info, err := c.SysInfo(ctx)
		ls.mu.Lock()
		defer ls.mu.Unlock()
		ls.refreshing = false
		if err == nil {
			ls.mons, ls.monsAt = info.Monitors, time.Now()
		}
	}()
}

// invalidateRects marks the cached rects stale and refreshes them now, in
// the background.
func (ls *liveSession) invalidateRects(c *peerapi.Client) {
	ls.mu.Lock()
	ls.monsAt = time.Time{}
	ls.refreshLocked(c, true)
	ls.mu.Unlock()
}

// setRect records the rect a stream header reported for monitor: the exact
// area the rig's capturer uses. The rest of the cache is left as it is.
func (ls *liveSession) setRect(monitor int, r desktop.Rect) {
	if monitor < 0 || monitor > 63 || r.W <= 0 || r.H <= 0 {
		return
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	mons := make([]desktop.Monitor, max(len(ls.mons), monitor+1))
	copy(mons, ls.mons) // never modify a slice SysInfo returned in place
	mons[monitor].Index, mons[monitor].Rect = monitor, r
	ls.mons = mons
}

// monitorAt looks monitor up by its index in Monitors order (R1).
func monitorAt(mons []desktop.Monitor, monitor int) (desktop.Rect, bool) {
	if monitor < 0 || monitor >= len(mons) || mons[monitor].Rect.W <= 0 || mons[monitor].Rect.H <= 0 {
		return desktop.Rect{}, false
	}
	return mons[monitor].Rect, true
}

// frameTracker follows message boundaries of an x-rc-frames byte stream to
// know the type of the last message that started, and hands every decoded
// 'H' header to onHeader (when set).
type frameTracker struct {
	hdr      [5]byte
	hn       int    // header bytes collected
	left     uint32 // payload bytes still to skip
	last     byte
	onHeader func(screen.Header)
	collect  bool   // the current payload is an 'H' being collected
	payload  []byte // the 'H' payload so far
}

func (t *frameTracker) feed(p []byte) {
	for len(p) > 0 {
		if t.left > 0 {
			k := uint32(min(uint64(len(p)), uint64(t.left)))
			if t.collect {
				t.payload = append(t.payload, p[:k]...)
			}
			p = p[k:]
			t.left -= k
			if t.left == 0 {
				t.endPayload()
			}
			continue
		}
		k := copy(t.hdr[t.hn:], p)
		t.hn += k
		p = p[k:]
		if t.hn == len(t.hdr) {
			t.last = t.hdr[0]
			t.left = binary.BigEndian.Uint32(t.hdr[1:])
			t.hn = 0
			t.collect = t.onHeader != nil && t.last == screen.TypeHeader && t.left <= maxHeaderPayload
			t.payload = t.payload[:0]
			if t.left == 0 {
				t.endPayload()
			}
		}
	}
}

func (t *frameTracker) endPayload() {
	if !t.collect {
		return
	}
	t.collect = false
	var h screen.Header
	if json.Unmarshal(t.payload, &h) == nil {
		t.onHeader(h)
	}
}

// getStream passes the node's frame stream through unchanged, flushing as
// bytes arrive. It ends with the node's stream, the browser's request or the
// server.
func (s *Server) getStream(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	o, err := desktop.StreamOptionsFromQuery(r.URL.Query())
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.liveCtx, cancel)()
	rc, err := s.node.Client(m).ScreenStream(ctx, o)
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	defer rc.Close()
	ls := s.liveFor(m)
	tr := frameTracker{onHeader: func(h screen.Header) {
		ls.setRect(h.Monitor, desktop.Rect{X: h.Rect.Min.X, Y: h.Rect.Min.Y, W: h.Rect.Dx(), H: h.Rect.Dy()})
	}}
	defer func() {
		if tr.last == screen.TypeError {
			// capture failed or the display changed: re-read the rects.
			ls.invalidateRects(s.node.Client(m))
		}
	}()
	w.Header().Set("Content-Type", desktop.FramesContentType)
	w.WriteHeader(http.StatusOK)
	rcw := http.NewResponseController(w)
	_ = rcw.Flush()
	buf := make([]byte, 64<<10)
	for {
		n, rerr := rc.Read(buf)
		if n > 0 {
			tr.feed(buf[:n])
			if _, err := w.Write(buf[:n]); err != nil {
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

// pageEvent is one input event from the session page, positioned in
// normalised monitor coordinates.
type pageEvent struct {
	Kind   string  `json:"kind"`
	NX     float64 `json:"nx"`
	NY     float64 `json:"ny"`
	Button string  `json:"button"`
	Scan   uint16  `json:"scan"`
	Ext    bool    `json:"ext"`
	Delta  int     `json:"delta"`
}

// pointer reports whether e is positioned (needs the monitor rect).
func (e pageEvent) pointer() bool { return e.Kind != "keydown" && e.Kind != "keyup" }

// validate checks e without needing the monitor.
func (e pageEvent) validate() error {
	switch e.Kind {
	case "move":
	case "mousedown", "mouseup":
		switch e.Button {
		case "left", "right", "middle":
		default:
			return fmt.Errorf("button must be left, right or middle, got %q", e.Button)
		}
	case "scroll":
		if e.Delta == 0 || e.Delta < -100 || e.Delta > 100 {
			return fmt.Errorf("scroll delta must be -100..100 and not 0, got %d", e.Delta)
		}
	case "keydown", "keyup":
		if e.Scan == 0 {
			return fmt.Errorf("%s needs a scan code", e.Kind)
		}
	default:
		return fmt.Errorf("unknown event kind %q", e.Kind)
	}
	return nil
}

// toInput maps a validated e onto rect (ignored for key events).
func (e pageEvent) toInput(rect desktop.Rect) desktop.InputEvent {
	if !e.pointer() {
		return desktop.InputEvent{Kind: e.Kind, Scan: e.Scan, Ext: e.Ext}
	}
	x, y := MapNormalized(e.NX, e.NY, rect)
	return desktop.InputEvent{Kind: e.Kind, X: x, Y: y, Button: e.Button, Delta: e.Delta}
}

// postInput maps a batch of page events to absolute input events and writes
// them to the session's persistent node input stream (opened on first use).
// A failed write closes that stream; the next batch opens a new one. Key
// events never wait on the monitor rect: when it can't be resolved, the
// batch's keys still go and so do its mouseups, at the last pointer
// position sent (a lost keyup or mouseup would leave a key or button held
// on the rig); its other pointer events are dropped.
func (s *Server) postInput(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	var in struct {
		Monitor int         `json:"monitor"`
		Events  []pageEvent `json:"events"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxInputBatch)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	pointers := false
	for _, e := range in.Events {
		if err := e.validate(); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		pointers = pointers || e.pointer()
	}
	ls := s.liveFor(m)
	c := s.node.Client(m)
	ls.wmu.Lock()
	defer ls.wmu.Unlock()
	if r.Context().Err() != nil {
		return // the page gave up on this batch: writing it now would reorder input
	}
	var rect desktop.Rect
	var rectErr error
	if pointers {
		rect, rectErr = ls.rect(r.Context(), c, in.Monitor)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range in.Events {
		ev := e.toInput(rect)
		switch {
		case !e.pointer():
		case rectErr == nil:
			ls.lastX, ls.lastY, ls.hasPos = ev.X, ev.Y, true
		case e.Kind == "mouseup" && ls.hasPos:
			ev.X, ev.Y = ls.lastX, ls.lastY
		default:
			continue
		}
		_ = enc.Encode(ev) // one JSON line each
	}
	if buf.Len() > 0 {
		stream, err := ls.input(s.liveCtx, c)
		if err != nil {
			WriteNodeErr(w, err)
			return
		}
		// A write stuck on a dead link is abandoned with the request.
		stop := context.AfterFunc(r.Context(), func() { ls.drop(stream) })
		_, err = stream.Write(buf.Bytes())
		stop()
		if err != nil {
			ls.drop(stream)
			WriteNodeErr(w, err)
			return
		}
	}
	switch {
	case errors.Is(rectErr, errNoMonitor):
		writeErr(w, http.StatusBadRequest, "bad_request", rectErr.Error())
	case rectErr != nil:
		WriteNodeErr(w, rectErr)
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// postInputClose ends the session's input stream; the rig releases every
// key and button still held.
func (s *Server) postInputClose(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	s.liveFor(m).closeInput()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// postClipPush copies this PC's clipboard text to the machine's. An empty
// clipboard (or one without text) is not pushed, so it never wipes the rig's.
func (s *Server) postClipPush(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	text, err := s.o.Clipboard.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "clipboard_failed", "this PC's clipboard: "+err.Error())
		return
	}
	if text != "" {
		if err := s.node.Client(m).ClipboardSet(r.Context(), text); err != nil {
			WriteNodeErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"text_len": len(text)})
}

// postClipPull copies the machine's clipboard text to this PC's; an empty
// one leaves this PC's clipboard alone.
func (s *Server) postClipPull(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	text, err := s.node.Client(m).ClipboardGet(r.Context())
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	if text != "" {
		if err := s.o.Clipboard.Set(text); err != nil {
			writeErr(w, http.StatusInternalServerError, "clipboard_failed", "this PC's clipboard: "+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"text_len": len(text)})
}

// postSAS sends Ctrl+Alt+Del to the machine's console.
func (s *Server) postSAS(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	if err := s.node.Client(m).Do(r.Context(), http.MethodPost, "/v1/sas", nil, nil); err != nil {
		status, code, msg := sasError(m, err)
		writeErr(w, status, code, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// sasError maps a failed SAS call to the reply: a node that is not the
// installed service gets its own message.
func sasError(m string, err error) (status int, code, msg string) {
	var pe *peerapi.Error
	switch {
	case errors.As(err, &pe) && pe.Code == "not_service":
		return http.StatusServiceUnavailable, "not_service", "Ctrl+Alt+Del needs the installed RigControl service on " + m
	case errors.As(err, &pe):
		return http.StatusBadGateway, pe.Code, pe.Message
	}
	return http.StatusBadGateway, "node_down", "RigControl isn't running on this PC: " + err.Error()
}

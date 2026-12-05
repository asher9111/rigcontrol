package peerapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"rigcontrol/internal/desktop"
)

const (
	maxInputBody      = 64 << 10
	maxScreenshotSize = 256 << 20
	rectHeader        = "X-RC-Rect"
)

func (s *Server) registerDesktop() {
	s.Mux.Handle("GET /v1/screenshot", s.Member(s.handleScreenshot))
	s.Mux.Handle("POST /v1/input", s.Member(s.handleInput))
}

func (s *Server) desktopOrFail(w http.ResponseWriter) desktop.Desktop {
	if s.Desktop == nil {
		WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, notAvailable)
		return nil
	}
	return s.Desktop
}

func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	d := s.desktopOrFail(w)
	if d == nil {
		return
	}
	monitor, ok := queryMonitor(w, r)
	if !ok {
		return
	}
	png, rect, err := d.Screenshot(r.Context(), monitor)
	if err != nil {
		writeSystemError(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set(rectHeader, fmt.Sprintf("%d,%d,%d,%d", rect.X, rect.Y, rect.W, rect.H))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}

// queryMonitor parses ?monitor (default -1: the whole desktop), answering 400
// when it is not -1 or an index.
func queryMonitor(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("monitor")
	if v == "" {
		return -1, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < -1 {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "monitor must be -1 or a monitor index")
		return 0, false
	}
	return n, true
}

func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	d := s.desktopOrFail(w)
	if d == nil {
		return
	}
	var ev desktop.InputEvent
	if err := decodeLimited(w, r, maxInputBody, &ev); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if err := d.Input(r.Context(), ev); err != nil {
		writeSystemError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Screenshot captures the peer's desktop (monitor -1) or one monitor and
// returns the PNG with the virtual-desktop rectangle it covers.
func (c *Client) Screenshot(ctx context.Context, monitor int) ([]byte, desktop.Rect, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/v1/screenshot?monitor="+strconv.Itoa(monitor), nil)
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
	png, err := io.ReadAll(io.LimitReader(resp.Body, maxScreenshotSize))
	if err != nil {
		return nil, desktop.Rect{}, err
	}
	return png, rect, nil
}

func parseRect(s string) (desktop.Rect, error) {
	parts := strings.Split(s, ",")
	var v [4]int
	if len(parts) != 4 {
		return desktop.Rect{}, fmt.Errorf("peer sent a bad %s header %q", rectHeader, s)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return desktop.Rect{}, fmt.Errorf("peer sent a bad %s header %q", rectHeader, s)
		}
		v[i] = n
	}
	return desktop.Rect{X: v[0], Y: v[1], W: v[2], H: v[3]}, nil
}

// Input sends one synthetic input event to the peer's desktop. A peer without
// an interactive desktop answers an error matching desktop.ErrNoDesktop.
func (c *Client) Input(ctx context.Context, ev desktop.InputEvent) error {
	return mapRemote(c.Do(ctx, http.MethodPost, "/v1/input", ev, nil))
}

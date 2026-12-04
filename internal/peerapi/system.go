package peerapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"rigcontrol/internal/desktop"
	"rigcontrol/internal/sysinfo"
)

// CodeNoDesktop: there is no interactive desktop to capture or drive (nobody
// is logged in, or the session is locked).
const CodeNoDesktop = "no_desktop"

const notAvailable = "not available on this machine"

func (s *Server) registerSystem() {
	s.Mux.Handle("GET /v1/sysinfo", s.Member(s.handleSysInfo))
	s.Mux.Handle("GET /v1/ps", s.Member(s.handlePs))
	s.Mux.Handle("POST /v1/kill", s.Member(s.handleKill))
}

// systemOrFail returns the System, or answers 503 when the node has none.
func (s *Server) systemOrFail(w http.ResponseWriter) sysinfo.System {
	if s.System == nil {
		WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, notAvailable)
		return nil
	}
	return s.System
}

// writeSystemError maps sysinfo and desktop errors to peer API errors.
func writeSystemError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sysinfo.ErrNotFound):
		WriteError(w, http.StatusNotFound, CodeNotFound, err.Error())
	case errors.Is(err, sysinfo.ErrProtected):
		WriteError(w, http.StatusForbidden, CodeForbidden, err.Error())
	case errors.Is(err, desktop.ErrNoDesktop):
		WriteError(w, http.StatusConflict, CodeNoDesktop, err.Error())
	case errors.Is(err, desktop.ErrUnsupported):
		WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, err.Error())
	default:
		WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
	}
}

func (s *Server) handleSysInfo(w http.ResponseWriter, r *http.Request) {
	sys := s.systemOrFail(w)
	if sys == nil {
		return
	}
	info, err := sys.Info(r.Context())
	if err != nil {
		writeSystemError(w, err)
		return
	}
	info.Monitors = []desktop.Monitor{}
	if s.Desktop != nil {
		if mons, err := s.Desktop.Monitors(r.Context()); err == nil && mons != nil {
			info.Monitors = mons
		}
	}
	info.RCVersion = Version
	WriteJSON(w, http.StatusOK, info)
}

func (s *Server) handlePs(w http.ResponseWriter, r *http.Request) {
	sys := s.systemOrFail(w)
	if sys == nil {
		return
	}
	ps, err := sys.Processes(r.Context(), r.URL.Query().Get("name"))
	if err != nil {
		writeSystemError(w, err)
		return
	}
	if ps == nil {
		ps = []sysinfo.Process{}
	}
	WriteJSON(w, http.StatusOK, ps)
}

func (s *Server) handleKill(w http.ResponseWriter, r *http.Request) {
	sys := s.systemOrFail(w)
	if sys == nil {
		return
	}
	var req struct {
		PID int `json:"pid"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.PID < 0 {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "pid must not be negative")
		return
	}
	if err := sys.Kill(r.Context(), req.PID); err != nil {
		writeSystemError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// remoteError is a peer *Error that also matches a sentinel error, so callers
// can write errors.Is(err, sysinfo.ErrNotFound) and still errors.As to *Error.
type remoteError struct {
	peer     *Error
	sentinel error
}

func (e *remoteError) Error() string   { return e.peer.Error() }
func (e *remoteError) Unwrap() []error { return []error{e.peer, e.sentinel} }

// mapRemote makes err match desktop.ErrNoDesktop for the no_desktop peer
// error code; other errors pass through.
func mapRemote(err error) error {
	var pe *Error
	if errors.As(err, &pe) && pe.Code == CodeNoDesktop {
		return &remoteError{pe, desktop.ErrNoDesktop}
	}
	return err
}

// mapKill makes a Kill error match sysinfo.ErrNotFound / ErrProtected. Only
// Kill maps these: elsewhere a 403 means "not a group member", not "protected".
func mapKill(err error) error {
	var pe *Error
	if !errors.As(err, &pe) {
		return err
	}
	switch pe.Code {
	case CodeNotFound:
		return &remoteError{pe, sysinfo.ErrNotFound}
	case CodeForbidden:
		return &remoteError{pe, sysinfo.ErrProtected}
	}
	return err
}

// SysInfo fetches the peer's host facts.
func (c *Client) SysInfo(ctx context.Context) (sysinfo.Info, error) {
	var info sysinfo.Info
	err := c.Do(ctx, http.MethodGet, "/v1/sysinfo", nil, &info)
	return info, err
}

// Processes lists the peer's processes whose name contains name (all when empty).
func (c *Client) Processes(ctx context.Context, name string) ([]sysinfo.Process, error) {
	q := ""
	if name != "" {
		q = "?name=" + url.QueryEscape(name)
	}
	var ps []sysinfo.Process
	err := c.Do(ctx, http.MethodGet, "/v1/ps"+q, nil, &ps)
	return ps, err
}

// Kill terminates a process on the peer. The error matches sysinfo.ErrNotFound
// (no such PID) or sysinfo.ErrProtected via errors.Is, and is also a *Error.
func (c *Client) Kill(ctx context.Context, pid int) error {
	return mapKill(c.Do(ctx, http.MethodPost, "/v1/kill", map[string]int{"pid": pid}, nil))
}

package peerapi

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os/exec"

	"rigcontrol/internal/desktop"
	"rigcontrol/internal/session"
)

// CodeNoUserSession: nobody is logged in at the console, so there is no user
// to start the program as.
const CodeNoUserSession = "no_user_session"

func (s *Server) registerStart() {
	s.Mux.Handle("POST /v1/start", s.Member(s.handleStart))
}

func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Argv []string `json:"argv"`
		Cwd  string   `json:"cwd"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if len(req.Argv) == 0 || req.Argv[0] == "" {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "argv must name a program")
		return
	}
	var pid int
	var err error
	if s.Launcher != nil {
		pid, err = s.Launcher.StartAsUser(req.Argv, req.Cwd)
	} else {
		pid, err = startDetached(req.Argv, req.Cwd)
	}
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, map[string]int{"pid": pid})
	case errors.Is(err, session.ErrNoUserSession):
		WriteError(w, http.StatusConflict, CodeNoUserSession, err.Error())
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
	case errors.Is(err, session.ErrNotService), errors.Is(err, desktop.ErrUnsupported):
		WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, err.Error())
	default:
		WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
	}
}

// Start starts a program on the peer in the logged-in user's desktop session,
// without waiting for it, and returns its PID. The error matches
// session.ErrNoUserSession when nobody is logged in there.
func (c *Client) Start(ctx context.Context, argv []string, cwd string) (int, error) {
	var resp struct {
		PID int `json:"pid"`
	}
	err := c.Do(ctx, http.MethodPost, "/v1/start", map[string]any{"argv": argv, "cwd": cwd}, &resp)
	var pe *Error
	if errors.As(err, &pe) && pe.Code == CodeNoUserSession {
		err = &remoteError{pe, session.ErrNoUserSession}
	}
	return resp.PID, err
}

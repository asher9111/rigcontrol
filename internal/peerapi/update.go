package peerapi

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"rigcontrol/internal/update"
)

// Error codes of the update routes.
const (
	CodeNotService       = "not_service"
	CodeUpdateInProgress = "update_in_progress"
	CodeShaMismatch      = "sha_mismatch"
	CodeTooLarge         = "too_large"
)

// Headers of POST /v1/update.
const (
	HeaderSHA256  = "X-RC-SHA256"  // hex SHA-256 of the body
	HeaderVersion = "X-RC-Version" // the pushed exe's version
)

// Updater stages a pushed rc.exe and has it swapped in (update.Stager).
type Updater interface {
	// Stage reads size bytes of body, verifies them against sha256hex and
	// starts the swap without waiting for it; upToDate means the body is the
	// exe already running and nothing was done. Errors: update.ErrNotService,
	// ErrShaMismatch, ErrTooLarge, ErrInProgress.
	Stage(ctx context.Context, body io.Reader, size int64, sha256hex, version string) (upToDate bool, err error)
	// Updating reports whether an update is staged or still being swapped
	// in (the new version may yet be rolled back).
	Updating() bool
}

// ViewerUpdater is an Updater that also replaces the viewer
// (update.Stager); without it POST /v1/update/viewer answers 503.
type ViewerUpdater interface {
	// UpdateViewer reads size bytes of body (an rc-viewer.exe), verifies them
	// against sha256hex and puts them in place of the installed viewer.
	// Errors as Stage's.
	UpdateViewer(ctx context.Context, body io.Reader, size int64, sha256hex string) (update.ViewerResult, error)
}

// ErrViewerUnsupported: the peer runs a RigControl from before 0.3.6, which
// cannot take a viewer update.
var ErrViewerUnsupported = errors.New("this RigControl is too old to take a viewer update")

// VersionInfo identifies the build a node runs.
type VersionInfo struct {
	Version   string `json:"version"`
	ExeSHA256 string `json:"exe_sha256"` // hex SHA-256 of the running exe
	// Updating: an update is in progress; the running exe may still be
	// rolled back.
	Updating bool `json:"updating"`
}

// validVersion keeps the version (passed on the helper's command line and
// logged) to a plain token.
var validVersion = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)

func (s *Server) registerUpdate() {
	s.Mux.Handle("POST /v1/update", s.Member(s.handleUpdate))
	s.Mux.Handle("POST /v1/update/viewer", s.Member(s.handleUpdateViewer))
	s.Mux.Handle("GET /v1/version", s.Member(s.handleVersion))
}

// ExeSHA256 is the hex SHA-256 of the exe this node runs.
func (s *Server) ExeSHA256() string {
	if s.ExeSHA != nil {
		return s.ExeSHA()
	}
	return update.OwnSHA()
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	v := VersionInfo{Version: s.Self.Version, ExeSHA256: s.ExeSHA256()}
	v.Updating = s.Update != nil && s.Update.Updating()
	WriteJSON(w, http.StatusOK, v)
}

// handleUpdate receives a new rc.exe. It answers 200 {"up_to_date":true} when
// the node already runs it, 202 {"staged":true} once it is staged and the
// swap helper started (the service restarts a moment later).
func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if s.Update == nil {
		WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, notAvailable)
		return
	}
	sha := strings.ToLower(r.Header.Get(HeaderSHA256))
	version := r.Header.Get(HeaderVersion)
	if b, err := hex.DecodeString(sha); err != nil || len(b) != 32 {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, HeaderSHA256+" must be a hex SHA-256")
		return
	}
	if !validVersion.MatchString(version) {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, HeaderVersion+" must be 1-64 letters, digits or ._+-")
		return
	}
	noteAudit(r, "sha256", sha)
	noteAudit(r, "version", version)
	noteAudit(r, "size", r.ContentLength)
	switch {
	case r.ContentLength < 0:
		WriteError(w, http.StatusLengthRequired, CodeBadRequest, "Content-Length is required")
		return
	case r.ContentLength > update.MaxSize:
		WriteError(w, http.StatusRequestEntityTooLarge, CodeTooLarge, update.ErrTooLarge.Error())
		return
	}
	body := http.MaxBytesReader(w, r.Body, update.MaxSize)
	upToDate, err := s.Update.Stage(r.Context(), body, r.ContentLength, sha, version)
	// Read what Stage left (all of it when it refused before reading), so
	// the client sees this answer rather than a connection broken mid-upload.
	_, _ = io.Copy(io.Discard, body)
	switch {
	case err == nil && upToDate:
		WriteJSON(w, http.StatusOK, map[string]bool{"up_to_date": true})
	case err == nil:
		WriteJSON(w, http.StatusAccepted, map[string]bool{"staged": true})
	default:
		writeUpdateErr(w, err)
	}
}

// handleUpdateViewer receives a new rc-viewer.exe and puts it in place at
// once (nothing restarts): 200 with update.ViewerResult.
func (s *Server) handleUpdateViewer(w http.ResponseWriter, r *http.Request) {
	vu, ok := s.Update.(ViewerUpdater)
	if s.Update == nil || !ok {
		WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, notAvailable)
		return
	}
	sha := strings.ToLower(r.Header.Get(HeaderSHA256))
	if b, err := hex.DecodeString(sha); err != nil || len(b) != 32 {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, HeaderSHA256+" must be a hex SHA-256")
		return
	}
	noteAudit(r, "sha256", sha)
	noteAudit(r, "size", r.ContentLength)
	switch {
	case r.ContentLength < 0:
		WriteError(w, http.StatusLengthRequired, CodeBadRequest, "Content-Length is required")
		return
	case r.ContentLength > update.MaxSize:
		WriteError(w, http.StatusRequestEntityTooLarge, CodeTooLarge, update.ErrTooLarge.Error())
		return
	}
	body := http.MaxBytesReader(w, r.Body, update.MaxSize)
	res, err := vu.UpdateViewer(r.Context(), body, r.ContentLength, sha)
	_, _ = io.Copy(io.Discard, body) // as handleUpdate
	if err != nil {
		writeUpdateErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

// writeUpdateErr answers a failed update of rc.exe or the viewer.
func writeUpdateErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, update.ErrNotService):
		WriteError(w, http.StatusConflict, CodeNotService, err.Error())
	case errors.Is(err, update.ErrInProgress):
		WriteError(w, http.StatusConflict, CodeUpdateInProgress, err.Error())
	case errors.Is(err, update.ErrShaMismatch):
		WriteError(w, http.StatusBadRequest, CodeShaMismatch, err.Error())
	case errors.Is(err, update.ErrTooLarge):
		WriteError(w, http.StatusRequestEntityTooLarge, CodeTooLarge, err.Error())
	default:
		WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
	}
}

// Version asks the peer which build it runs.
func (c *Client) Version(ctx context.Context) (VersionInfo, error) {
	var v VersionInfo
	err := c.Do(ctx, http.MethodGet, "/v1/version", nil, &v)
	return v, err
}

// Update pushes size bytes of body (an rc.exe with hex SHA-256 sha and
// version) to the peer. upToDate means the peer already runs it; otherwise
// the peer restarts with it shortly (and rolls back if it does not come up).
// The error matches update.ErrNotService, ErrInProgress, ErrShaMismatch or
// ErrTooLarge via errors.Is, and is also a *Error.
func (c *Client) Update(ctx context.Context, body io.Reader, size int64, sha, version string) (upToDate bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/v1/update", body)
	if err != nil {
		return false, err
	}
	req.ContentLength = size
	if size == 0 {
		req.Body = http.NoBody
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(HeaderSHA256, sha)
	req.Header.Set(HeaderVersion, version)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return false, mapUpdate(decodeError(resp))
	}
	var res struct {
		UpToDate bool `json:"up_to_date"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return false, err
	}
	return res.UpToDate, nil
}

// UpdateViewer pushes size bytes of body (an rc-viewer.exe with hex SHA-256
// sha) to the peer, which puts it in place of its viewer. Errors as Update's,
// and ErrViewerUnsupported from a peer before 0.3.6.
func (c *Client) UpdateViewer(ctx context.Context, body io.Reader, size int64, sha string) (update.ViewerResult, error) {
	var res update.ViewerResult
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/v1/update/viewer", body)
	if err != nil {
		return res, err
	}
	req.ContentLength = size
	if size == 0 {
		req.Body = http.NoBody
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(HeaderSHA256, sha)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return res, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		err := decodeError(resp)
		var pe *Error
		if errors.As(err, &pe) && pe.Status == http.StatusNotFound && pe.Code == CodeInternal {
			// The route itself is missing (a plain 404, not a JSON error).
			return res, &remoteError{pe, ErrViewerUnsupported}
		}
		return res, mapUpdate(err)
	}
	err = json.NewDecoder(resp.Body).Decode(&res)
	return res, err
}

// mapUpdate makes an update error match the update package's sentinels.
func mapUpdate(err error) error {
	var pe *Error
	if !errors.As(err, &pe) {
		return err
	}
	switch pe.Code {
	case CodeNotService:
		return &remoteError{pe, update.ErrNotService}
	case CodeUpdateInProgress:
		return &remoteError{pe, update.ErrInProgress}
	case CodeShaMismatch:
		return &remoteError{pe, update.ErrShaMismatch}
	case CodeTooLarge:
		return &remoteError{pe, update.ErrTooLarge}
	}
	return err
}

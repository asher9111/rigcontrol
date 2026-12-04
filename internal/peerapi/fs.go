package peerapi

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"rigcontrol/internal/disks"
	"rigcontrol/internal/fsops"
)

func (s *Server) registerFS() {
	s.Mux.Handle("GET /v1/disks", s.Member(s.handleDisks))
	s.Mux.Handle("GET /v1/fs/list", s.Member(s.handleFSList))
	s.Mux.Handle("GET /v1/fs/stat", s.Member(s.handleFSStat))
	s.Mux.Handle("POST /v1/fs/mkdir", s.Member(s.handleFSMkdir))
	s.Mux.Handle("POST /v1/fs/move", s.Member(s.handleFSMove))
	s.Mux.Handle("POST /v1/fs/remove", s.Member(s.handleFSRemove))
}

// writeFSError maps a file operation error to a peer API error response.
func writeFSError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		WriteError(w, http.StatusNotFound, CodeNotFound, err.Error())
	case errors.Is(err, fsops.ErrExists):
		WriteError(w, http.StatusConflict, CodeExists, err.Error())
	case errors.Is(err, fsops.ErrVolumeRoot):
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
	case errors.Is(err, fs.ErrPermission):
		WriteError(w, http.StatusForbidden, CodeForbidden, err.Error())
	default:
		WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
	}
}

// requireAbs writes a 400 and returns false unless every path is absolute.
func requireAbs(w http.ResponseWriter, paths ...string) bool {
	for _, p := range paths {
		if !filepath.IsAbs(p) {
			WriteError(w, http.StatusBadRequest, CodeBadRequest, "path must be absolute: "+p)
			return false
		}
	}
	return true
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := decodeLimited(w, r, 1<<20, v); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// decodeLimited decodes a JSON body of at most max bytes into v.
func decodeLimited(w http.ResponseWriter, r *http.Request, max int64, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, max)).Decode(v)
}

func (s *Server) handleDisks(w http.ResponseWriter, r *http.Request) {
	ds, err := disks.List()
	if err != nil {
		writeFSError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ds)
}

func (s *Server) handleFSList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	path := q.Get("path")
	if !requireAbs(w, path) {
		return
	}
	o := fsops.ListOptions{Glob: q.Get("glob"), Recursive: q.Get("recursive") == "1"}
	if v := q.Get("newer"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			WriteError(w, http.StatusBadRequest, CodeBadRequest, "invalid newer duration: "+v)
			return
		}
		o.Newer = d
	}
	es, err := fsops.List(path, o)
	if err != nil {
		writeFSError(w, err)
		return
	}
	if es == nil {
		es = []fsops.Entry{}
	}
	WriteJSON(w, http.StatusOK, es)
}

func (s *Server) handleFSStat(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if !requireAbs(w, path) {
		return
	}
	e, err := fsops.Stat(path)
	if err != nil {
		writeFSError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, e)
}

type pathReq struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

type moveReq struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

func (s *Server) handleFSMkdir(w http.ResponseWriter, r *http.Request) {
	var req pathReq
	if !decodeBody(w, r, &req) || !requireAbs(w, req.Path) {
		return
	}
	if err := fsops.Mkdir(req.Path); err != nil {
		writeFSError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct{}{})
}

func (s *Server) handleFSMove(w http.ResponseWriter, r *http.Request) {
	var req moveReq
	if !decodeBody(w, r, &req) || !requireAbs(w, req.Src, req.Dst) {
		return
	}
	if err := fsops.Move(req.Src, req.Dst); err != nil {
		writeFSError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct{}{})
}

func (s *Server) handleFSRemove(w http.ResponseWriter, r *http.Request) {
	var req pathReq
	if !decodeBody(w, r, &req) || !requireAbs(w, req.Path) {
		return
	}
	if err := fsops.Remove(req.Path, req.Recursive); err != nil {
		writeFSError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct{}{})
}

// Disks lists the peer's volumes.
func (c *Client) Disks(ctx context.Context) ([]disks.Disk, error) {
	var out []disks.Disk
	err := c.Do(ctx, http.MethodGet, "/v1/disks", nil, &out)
	return out, err
}

// List lists files under path on the peer.
func (c *Client) List(ctx context.Context, path string, o fsops.ListOptions) ([]fsops.Entry, error) {
	q := url.Values{"path": {path}}
	if o.Glob != "" {
		q.Set("glob", o.Glob)
	}
	if o.Newer > 0 {
		q.Set("newer", o.Newer.String())
	}
	if o.Recursive {
		q.Set("recursive", "1")
	}
	var out []fsops.Entry
	err := c.Do(ctx, http.MethodGet, "/v1/fs/list?"+q.Encode(), nil, &out)
	return out, err
}

// Stat describes one path on the peer.
func (c *Client) Stat(ctx context.Context, path string) (fsops.Entry, error) {
	var e fsops.Entry
	err := c.Do(ctx, http.MethodGet, "/v1/fs/stat?"+url.Values{"path": {path}}.Encode(), nil, &e)
	return e, err
}

// Mkdir creates a directory (and parents) on the peer.
func (c *Client) Mkdir(ctx context.Context, path string) error {
	return c.Do(ctx, http.MethodPost, "/v1/fs/mkdir", pathReq{Path: path}, nil)
}

// Move renames src to dst on the peer; an existing dst is a 409 exists error.
func (c *Client) Move(ctx context.Context, src, dst string) error {
	return c.Do(ctx, http.MethodPost, "/v1/fs/move", moveReq{Src: src, Dst: dst}, nil)
}

// Remove deletes path on the peer.
func (c *Client) Remove(ctx context.Context, path string, recursive bool) error {
	return c.Do(ctx, http.MethodPost, "/v1/fs/remove", pathReq{Path: path, Recursive: recursive}, nil)
}

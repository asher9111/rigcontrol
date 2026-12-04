package peerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"rigcontrol/internal/audit"
)

const maxAuditBody = 64 << 10

// secretKeys are argument names whose values are never logged.
var secretKeys = map[string]bool{
	"code": true, "proof": true, "ca_key": true, "key": true,
	"msg_a": true, "msg_b": true, "joiner_confirm": true,
}

// noBodyRoutes never have their request body logged.
var noBodyRoutes = map[string]bool{"GET /v1/fs/file": true}

// statusWriter records the status and byte count. It delegates Header (so
// trailers work) and exposes Unwrap for http.ResponseController.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// auditArgs collects query parameters and (small JSON) body fields, leaving
// r.Body readable for the handler.
func auditArgs(r *http.Request) map[string]any {
	args := map[string]any{}
	for k, v := range r.URL.Query() {
		if len(v) == 1 {
			args[k] = v[0]
		} else {
			args[k] = v
		}
	}
	if r.Method == http.MethodPost && !noBodyRoutes[r.Pattern] && r.Body != nil &&
		strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		orig := r.Body
		head, _ := io.ReadAll(io.LimitReader(orig, maxAuditBody+1))
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), orig), orig}
		if len(head) <= maxAuditBody {
			var m map[string]any
			if json.Unmarshal(head, &m) == nil {
				for k, v := range m {
					args[k] = v
				}
			}
		}
	}
	redact(args)
	if len(args) == 0 {
		return nil
	}
	return args
}

func redact(v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if secretKeys[strings.ToLower(k)] {
				t[k] = "[redacted]"
			} else {
				redact(x)
			}
		}
	case []any:
		for _, x := range t {
			redact(x)
		}
	}
}

// audited runs h and records the request in s.Audit.
func (s *Server) audited(p Peer, h http.HandlerFunc, w http.ResponseWriter, r *http.Request) {
	if s.Audit == nil {
		h(w, r)
		return
	}
	args := auditArgs(r)
	sw := &statusWriter{ResponseWriter: w}
	done := false
	defer func() {
		res := "aborted"
		if done {
			res = strconv.Itoa(sw.status)
			if sw.status == 0 {
				res = "200"
			}
		}
		s.Audit.Write(audit.Event{Time: time.Now().UTC(), Peer: p.Name, PeerFP: p.FP, Action: r.Pattern, Args: args, Result: res})
	}()
	h(sw, r)
	done = true
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			WriteError(w, http.StatusBadRequest, CodeBadRequest, "since must be RFC 3339")
			return
		}
		since = t
	}
	evs, err := s.Audit.Read(since)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
		return
	}
	if evs == nil {
		evs = []audit.Event{}
	}
	WriteJSON(w, http.StatusOK, evs)
}

// Audit fetches the peer's audit events at or after since (all when zero).
func (c *Client) Audit(ctx context.Context, since time.Time) ([]audit.Event, error) {
	q := ""
	if !since.IsZero() {
		q = "?since=" + url.QueryEscape(since.UTC().Format(time.RFC3339Nano))
	}
	var out []audit.Event
	err := c.Do(ctx, http.MethodGet, "/v1/audit"+q, nil, &out)
	return out, err
}

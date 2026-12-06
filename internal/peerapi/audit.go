package peerapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"rigcontrol/internal/identity"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"rigcontrol/internal/audit"
)

const maxAuditBody = 64 << 10

// secretKeys are argument names whose values are never logged.
var secretKeys = map[string]bool{
	"code": true, "proof": true, "ca_key": true, "key": true,
	"text": true, "msg_a": true, "msg_b": true, "joiner_confirm": true,
}

// noBodyRoutes never have their request body logged.
var noBodyRoutes = map[string]bool{"GET /v1/fs/file": true, "POST /v1/update": true, "POST /v1/update/viewer": true, "POST /v1/input/stream": true, "POST /v1/pair/request": true}

// unauditedRoutes are served without a per-request audit entry because they
// are polled (the viewer's thumbnails); rejected callers are still logged.
var unauditedRoutes = map[string]bool{"GET /v1/thumbnail": true}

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
	if r.Method == http.MethodPost && !noBodyRoutes[r.Pattern] && r.Body != nil && r.Body != http.NoBody {
		orig := r.Body
		head, rerr := io.ReadAll(io.LimitReader(orig, maxAuditBody+1))
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), orig), orig}
		switch {
		case rerr != nil:
			args["body"] = "[not captured: read error]"
		case len(head) > maxAuditBody:
			args["body"] = "[not captured: >64KiB]"
		case len(head) == 0:
		case !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json"):
			args["body"] = "[not captured: non-JSON]"
		default:
			var v any
			if err := json.Unmarshal(head, &v); err != nil {
				args["body"] = "[not captured: invalid JSON]"
			} else if m, ok := v.(map[string]any); ok {
				for k, x := range m {
					args[k] = x
				}
			} else {
				args["body"] = v
			}
		}
	}
	if r.Pattern == "POST /v1/input" {
		scrubInput(args)
	}
	redact(args)
	if len(args) == 0 {
		return nil
	}
	return args
}

// scrubInput replaces typed text by its length and drops any non-object body,
// so what was typed never reaches the log (it may be a password).
func scrubInput(args map[string]any) {
	// Go's JSON decoding matches keys case-insensitively ("Text" is text).
	for k, v := range args {
		if !strings.EqualFold(k, "text") {
			continue
		}
		if t, ok := v.(string); ok {
			if n := utf8.RuneCountInString(t); n > 0 || args["text_len"] == nil {
				args["text_len"] = n
			}
		}
		delete(args, k)
	}
	if b, ok := args["body"].(string); !ok || !strings.HasPrefix(b, "[not captured") {
		delete(args, "body")
	}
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
	if s.Audit == nil || unauditedRoutes[r.Pattern] {
		h(w, r)
		return
	}
	args := auditArgs(r)
	notes := map[string]any{}
	r = r.WithContext(context.WithValue(r.Context(), auditNotesKey{}, notes))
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
		if len(notes) > 0 && args == nil {
			args = map[string]any{}
		}
		for k, v := range notes {
			args[k] = v
		}
		s.Audit.Write(audit.Event{Time: time.Now().UTC(), Peer: p.Name, PeerFP: p.FP, Action: r.Pattern, Args: args, Result: res})
	}()
	h(sw, r)
	done = true
}

type auditNotesKey struct{}

// noteAudit adds k=v to the audit event of the request being served, e.g. the
// reason a request was refused. It is a no-op when the request is not audited.
// Never pass secrets.
func noteAudit(r *http.Request, k string, v any) {
	if m, ok := r.Context().Value(auditNotesKey{}).(map[string]any); ok {
		m[k] = v
	}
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

// auditReject records a rejected request (cert is nil when none was offered).
func (s *Server) auditReject(r *http.Request, cert *x509.Certificate, code string) {
	if s.Audit == nil {
		return
	}
	e := audit.Event{Time: time.Now().UTC(), Action: r.Pattern, Args: map[string]any{"error": code}, Result: "403"}
	if cert != nil {
		e.Peer = cert.Subject.CommonName
		if pk, ok := cert.PublicKey.(ed25519.PublicKey); ok {
			e.PeerFP = identity.Fingerprint(pk)
		}
	}
	s.Audit.Write(e)
}

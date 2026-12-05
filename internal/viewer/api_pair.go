package viewer

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"rigcontrol/internal/rpath"
)

// registerPair adds the easy-pairing routes (spec 7.2): PCs nearby, joining
// one of them, and the join requests other PCs have made of this one.
func (s *Server) registerPair() {
	s.mux.HandleFunc("/api/nearby", methods(map[string]http.HandlerFunc{"GET": s.getNearby}))
	s.mux.HandleFunc("/api/pair/join", methods(map[string]http.HandlerFunc{"POST": s.postPairJoin}))
	s.mux.HandleFunc("/api/pair/requests", methods(map[string]http.HandlerFunc{"GET": s.getPairRequests}))
	s.mux.HandleFunc("/api/pair/join/{id}/confirm", methods(map[string]http.HandlerFunc{"POST": s.postJoinAnswer}))
	s.mux.HandleFunc("/api/pair/join/{id}/decline", methods(map[string]http.HandlerFunc{"POST": s.postJoinAnswer}))
	s.mux.HandleFunc("/api/pair/requests/{id}/allow", methods(map[string]http.HandlerFunc{"POST": s.postPairDecide}))
	s.mux.HandleFunc("/api/pair/requests/{id}/deny", methods(map[string]http.HandlerFunc{"POST": s.postPairDecide}))
}

// passthrough sends method path (with body) to this PC's node and copies the
// reply back unchanged: status, content type and body, flushed as it comes, so
// the join's event stream reaches the page line by line. The node's own error
// bodies are kept (the 409 not_ca_holder carries the main PC's name). Only a
// node that cannot be reached becomes the usual 502.
func (s *Server) passthrough(w http.ResponseWriter, r *http.Request, method, path string, body []byte) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	// r.Context() ends when the page goes away, which withdraws a pending join.
	req, err := http.NewRequestWithContext(r.Context(), method, "http://local"+path, rd)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.node.hc.Do(req)
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	rc := http.NewResponseController(w)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

func (s *Server) getNearby(w http.ResponseWriter, r *http.Request) {
	s.passthrough(w, r, http.MethodGet, "/local/nearby", nil)
}

func (s *Server) getPairRequests(w http.ResponseWriter, r *http.Request) {
	s.passthrough(w, r, http.MethodGet, "/local/pair/requests", nil)
}

// postPairJoin asks the named nearby PC to let this PC in. Only the PC's name
// is passed on, never the node's force flag: the page must not discard a main
// PC's group key.
func (s *Server) postPairJoin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Machine string `json:"machine"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	if !rpath.ValidName(in.Machine) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid machine name")
		return
	}
	b, _ := json.Marshal(map[string]string{"machine": in.Machine})
	s.passthrough(w, r, http.MethodPost, "/local/pair/join", b)
}

// validID reports whether id can be put in a node path.
func validID(id string) bool {
	return id != "" && len(id) <= 64 && !strings.ContainsAny(id, "/?#% ")
}

// postPairDecide answers a waiting join request: allow or deny, by the last
// element of the URL. Allow carries the code the owner saw on this PC
// ({"code":"482913"}), which the node checks against the request's.
func (s *Server) postPairDecide(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid request id")
		return
	}
	action := "deny"
	if strings.HasSuffix(r.URL.Path, "/allow") {
		action = "allow"
	}
	var in struct {
		Code string `json:"code"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
			return
		}
	}
	b, _ := json.Marshal(map[string]string{"code": in.Code})
	s.passthrough(w, r, http.MethodPost, "/local/pair/requests/"+id+"/"+action, b)
}

// postJoinAnswer is this PC's answer to the host's approval: confirm (the
// code still matches) or decline.
func (s *Server) postJoinAnswer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid request id")
		return
	}
	action := "decline"
	if strings.HasSuffix(r.URL.Path, "/confirm") {
		action = "confirm"
	}
	s.passthrough(w, r, http.MethodPost, "/local/pair/join/"+id+"/"+action, []byte("{}"))
}

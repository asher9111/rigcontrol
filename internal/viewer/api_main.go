package viewer

import (
	"encoding/json"
	"net/http"
	"strconv"

	"rigcontrol/internal/rpath"
)

// thumbWidth is the width of the main window's live thumbnail.
const thumbWidth = 320

// registerMain adds the main window's per-machine routes.
func (s *Server) registerMain() {
	s.mux.HandleFunc("/api/m/{m}/info", methods(map[string]http.HandlerFunc{"GET": s.getInfo}))
	s.mux.HandleFunc("/api/m/{m}/disks", methods(map[string]http.HandlerFunc{"GET": s.getDisks}))
	s.mux.HandleFunc("/api/m/{m}/jobs", methods(map[string]http.HandlerFunc{"GET": s.getJobs}))
	s.mux.HandleFunc("/api/m/{m}/thumb", methods(map[string]http.HandlerFunc{"GET": s.getThumb}))
	s.mux.HandleFunc("/api/m/{m}/power", methods(map[string]http.HandlerFunc{"POST": s.postPower}))
}

// machineParam returns the validated {m} path value, or answers 400.
func machineParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	m := r.PathValue("m")
	if !rpath.ValidName(m) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid machine name")
		return "", false
	}
	return m, true
}

func (s *Server) getInfo(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	info, err := s.node.Client(m).SysInfo(r.Context())
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) getDisks(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	ds, err := s.node.Client(m).Disks(r.Context())
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	if ds == nil {
		writeJSON(w, http.StatusOK, []struct{}{})
		return
	}
	writeJSON(w, http.StatusOK, ds)
}

func (s *Server) getJobs(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	js, err := s.node.Client(m).Jobs(r.Context())
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	if js == nil {
		writeJSON(w, http.StatusOK, []struct{}{})
		return
	}
	writeJSON(w, http.StatusOK, js)
}

func (s *Server) getThumb(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	jpg, _, err := s.node.Client(m).Thumbnail(r.Context(), -1, thumbWidth)
	if err != nil {
		WriteNodeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(jpg)))
	_, _ = w.Write(jpg)
}

func (s *Server) postPower(w http.ResponseWriter, r *http.Request) {
	m, ok := machineParam(w, r)
	if !ok {
		return
	}
	var in struct {
		Action  string `json:"action"`
		Confirm bool   `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	switch in.Action {
	case "reboot", "shutdown", "logoff":
	default:
		writeErr(w, http.StatusBadRequest, "bad_request", "action must be reboot, shutdown or logoff")
		return
	}
	if !in.Confirm {
		writeErr(w, http.StatusBadRequest, "confirm_required", `power actions need "confirm": true`)
		return
	}
	if err := s.node.Client(m).Power(r.Context(), in.Action); err != nil {
		WriteNodeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

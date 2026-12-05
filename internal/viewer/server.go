// Package viewer is the RigControl viewer's back end: a loopback-only HTTP
// server for the WebView2 page that talks to the local node over its pipe.
package viewer

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"time"

	"rigcontrol/internal/config"
	"rigcontrol/internal/peerapi"
)

//go:embed ui
var uiFS embed.FS

const cookieName = "rcv"

// Options configures a Server.
type Options struct {
	Cfg         config.Config
	Settings    *Settings
	Launch      Launcher
	ThemeReader func() (light bool, err error) // nil = SystemThemeLight
}

// Server serves the viewer pages and API on 127.0.0.1.
type Server struct {
	o     Options
	node  *Node
	token string
	host  string // 127.0.0.1:<port>, set by Start
	ln    net.Listener
	srv   *http.Server
	mux   *http.ServeMux
}

// NewServer builds a server; call Start to listen.
func NewServer(o Options) (*Server, error) {
	if o.Settings == nil {
		s, err := LoadSettings(DefaultSettingsPath())
		if err != nil {
			return nil, err
		}
		o.Settings = s
	}
	if o.ThemeReader == nil {
		o.ThemeReader = SystemThemeLight
	}
	if o.Launch == nil {
		o.Launch = NewLauncher()
	}
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	sub, err := fs.Sub(uiFS, "ui")
	if err != nil {
		return nil, err
	}
	s := &Server{o: o, node: NewNode(o.Cfg), token: hex.EncodeToString(tok), mux: http.NewServeMux()}
	s.mux.Handle("/", http.FileServer(http.FS(sub)))
	s.mux.HandleFunc("GET /api/settings", s.getSettings)
	s.mux.HandleFunc("PUT /api/settings", s.putSettings)
	s.mux.HandleFunc("GET /api/theme", s.getTheme)
	s.mux.HandleFunc("GET /api/machines", s.getMachines)
	s.mux.HandleFunc("POST /api/open", s.postOpen)
	return s, nil
}

// Node is the pipe client (for the windows' own APIs).
func (s *Server) Node() *Node { return s.node }

// Mux lets later windows register their routes (before Start).
func (s *Server) Mux() *http.ServeMux { return s.mux }

// Handler is the full handler chain (auth included), for tests.
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serve) }

// Start listens on a random loopback port and returns the start URL.
func (s *Server) Start() (string, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	s.ln = ln
	s.host = ln.Addr().String()
	s.srv = &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.srv.Serve(ln) }()
	return "http://" + s.host + "/?t=" + s.token, nil
}

// Close stops the server and the node client.
func (s *Server) Close() error {
	s.node.Close()
	if s.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.srv.Shutdown(ctx); err != nil {
		return s.srv.Close()
	}
	return nil
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if s.host == "" || r.Host != s.host {
		writeErr(w, http.StatusForbidden, "forbidden", "unexpected host")
		return
	}
	if t := r.URL.Query().Get("t"); t != "" {
		if !tokenEq(t, s.token) {
			writeErr(w, http.StatusForbidden, "forbidden", "bad token")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		q := r.URL.Query()
		q.Del("t")
		u := url.URL{Path: r.URL.Path, RawQuery: q.Encode()}
		http.Redirect(w, r, u.String(), http.StatusFound)
		return
	}
	c, err := r.Cookie(cookieName)
	if err != nil || !tokenEq(c.Value, s.token) {
		writeErr(w, http.StatusForbidden, "forbidden", "missing or wrong session cookie")
		return
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+s.host {
		writeErr(w, http.StatusForbidden, "forbidden", "foreign origin")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.mux.ServeHTTP(w, r)
}

func tokenEq(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

type errBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]errBody{"error": {Code: code, Message: msg}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteNodeErr maps a node call failure to a JSON error reply.
func WriteNodeErr(w http.ResponseWriter, err error) {
	var pe *peerapi.Error
	if errors.As(err, &pe) {
		writeErr(w, http.StatusBadGateway, pe.Code, pe.Message)
		return
	}
	writeErr(w, http.StatusBadGateway, "node_down", "RigControl isn't running on this PC: "+err.Error())
}

func (s *Server) getSettings(w http.ResponseWriter, _ *http.Request) {
	snap := s.o.Settings.Snapshot()
	writeJSON(w, http.StatusOK, &snap)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Theme   string `json:"theme"`
		Quality string `json:"quality"`
		FPS     int    `json:"fps"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	s.o.Settings.Apply(in.Theme, in.Quality, in.FPS)
	if err := s.o.Settings.Save(); err != nil {
		writeErr(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	s.getSettings(w, r)
}

func (s *Server) getTheme(w http.ResponseWriter, _ *http.Request) {
	theme := s.o.Settings.Snapshot().Theme
	if theme != "light" && theme != "dark" {
		light, err := s.o.ThemeReader()
		if err != nil || light {
			theme = "light"
		} else {
			theme = "dark"
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"theme": theme})
}

type machineRow struct {
	Name   string `json:"name"`
	Online bool   `json:"online"`
	Self   bool   `json:"self"`
}

func (s *Server) getMachines(w http.ResponseWriter, r *http.Request) {
	var ms []machineRow
	if err := s.node.Client("").Do(r.Context(), http.MethodGet, "/local/machines", nil, &ms); err != nil {
		WriteNodeErr(w, err)
		return
	}
	if ms == nil {
		ms = []machineRow{}
	}
	writeJSON(w, http.StatusOK, ms)
}

func (s *Server) postOpen(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Window  string `json:"window"`
		Machine string `json:"machine"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	var args []string
	switch {
	case in.Window == "session" && in.Machine != "":
		args = []string{"--session", in.Machine}
	case in.Window == "files":
		args = []string{"--files"}
	default:
		writeErr(w, http.StatusBadRequest, "bad_request", `window must be "session" (with machine) or "files"`)
		return
	}
	// The child must reach the same node as this viewer.
	args = append(args, "--data-dir", s.o.Cfg.DataDir, "--pipe", s.o.Cfg.Pipe)
	if err := s.o.Launch.Open(args...); err != nil {
		writeErr(w, http.StatusInternalServerError, "launch_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

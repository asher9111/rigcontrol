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
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"rigcontrol/internal/clipboard"
	"rigcontrol/internal/config"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/rpath"
)

//go:embed ui
var uiFS embed.FS

// Options configures a Server.
type Options struct {
	Cfg         config.Config
	Settings    *Settings
	Launch      Launcher
	ThemeReader func() (light bool, err error) // nil = SystemThemeLight
	Clipboard   clipboard.Text                 // nil = this PC's clipboard
	Attention   func() error                   // flashes the taskbar button; nil = the real window's
}

// Server serves the viewer pages and API on 127.0.0.1.
type Server struct {
	o      Options
	node   *Node
	token  string
	host   string      // 127.0.0.1:<port>, set by Start
	cookie string      // rcv_<port>: one name per server, since windows share a cookie jar
	used   atomic.Bool // the start token has been exchanged
	ln     net.Listener
	srv    *http.Server
	mux    *http.ServeMux

	liveMu     sync.Mutex
	live       map[string]*liveSession // machine -> session window state
	liveCtx    context.Context         // parent of live streams; ends with Close
	liveCancel context.CancelFunc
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
	if o.Attention == nil {
		o.Attention = flashTaskbar
	}
	if o.Clipboard == nil {
		o.Clipboard = clipboard.System{}
	}
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	sub, err := fs.Sub(uiFS, "ui")
	if err != nil {
		return nil, err
	}
	s := &Server{o: o, node: NewNode(o.Cfg), token: hex.EncodeToString(tok), mux: http.NewServeMux(), live: map[string]*liveSession{}}
	s.liveCtx, s.liveCancel = context.WithCancel(context.Background())
	s.mux.Handle("/", http.FileServer(http.FS(sub)))
	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "unknown API route")
	})
	s.mux.HandleFunc("/api/settings", methods(map[string]http.HandlerFunc{"GET": s.getSettings, "PUT": s.putSettings}))
	s.mux.HandleFunc("/api/theme", methods(map[string]http.HandlerFunc{"GET": s.getTheme}))
	s.mux.HandleFunc("/api/machines", methods(map[string]http.HandlerFunc{"GET": s.getMachines}))
	s.mux.HandleFunc("/api/attention", methods(map[string]http.HandlerFunc{"POST": s.postAttention}))
	s.mux.HandleFunc("/api/open", methods(map[string]http.HandlerFunc{"POST": s.postOpen}))
	s.registerMain()
	s.registerSession()
	s.registerFiles()
	s.registerPair()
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
	s.cookie = "rcv_" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	s.srv = &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.srv.Serve(ln) }()
	return "http://" + s.host + "/?t=" + s.token, nil
}

// Close ends the live sessions' input streams (the rigs release held keys),
// then stops the server and the node client.
func (s *Server) Close() error {
	s.closeLive()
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
		if !tokenEq(t, s.token) || !s.used.CompareAndSwap(false, true) {
			writeErr(w, http.StatusForbidden, "forbidden", "bad or already used token")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.SetCookie(w, &http.Cookie{Name: s.cookie, Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		q := r.URL.Query()
		q.Del("t")
		u := url.URL{Path: r.URL.Path, RawQuery: q.Encode()}
		http.Redirect(w, r, u.String(), http.StatusFound)
		return
	}
	c, err := r.Cookie(s.cookie)
	if err != nil || !tokenEq(c.Value, s.token) {
		writeErr(w, http.StatusForbidden, "forbidden", "missing or wrong session cookie")
		return
	}
	o := r.Header.Get("Origin")
	if (o != "" || (r.Method != http.MethodGet && r.Method != http.MethodHead)) && o != "http://"+s.host {
		writeErr(w, http.StatusForbidden, "forbidden", "foreign origin")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.mux.ServeHTTP(w, r)
}

// methods dispatches by HTTP method; others get a JSON 405.
func methods(m map[string]http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h, ok := m[r.Method]; ok {
			h(w, r)
			return
		}
		allow := ""
		for k := range m {
			if allow != "" {
				allow += ", "
			}
			allow += k
		}
		w.Header().Set("Allow", allow)
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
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
		Mode    string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	var args []string
	switch {
	case in.Window == "session" && !rpath.ValidName(in.Machine):
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid machine name")
		return
	case in.Window == "session" && in.Mode != "" && in.Mode != "control" && in.Mode != "view":
		writeErr(w, http.StatusBadRequest, "bad_request", `mode must be "control" or "view"`)
		return
	case in.Window == "session":
		args = []string{"--session", in.Machine}
		if in.Mode == "view" {
			args = append(args, "--view-only")
		}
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

// postAttention flashes the window's taskbar button (a join request came in
// while the window is minimised).
func (s *Server) postAttention(w http.ResponseWriter, _ *http.Request) {
	if err := s.o.Attention(); err != nil {
		writeErr(w, http.StatusInternalServerError, "attention_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

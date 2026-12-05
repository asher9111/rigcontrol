package viewer

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"rigcontrol/internal/config"
)

type fakeLauncher struct {
	mu   sync.Mutex
	args [][]string
}

func (f *fakeLauncher) Open(args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.args = append(f.args, args)
	return nil
}

// startServer starts a server on loopback with injected settings, theme and
// launcher; cfg may be zero when no node is needed.
func startServer(t *testing.T, cfg config.Config, light bool) (*Server, string, *fakeLauncher, *Settings) {
	t.Helper()
	return startServerWith(t, cfg, func(o *Options) { o.ThemeReader = func() (bool, error) { return light, nil } })
}

// startServerWith is startServer with further options set by mod.
func startServerWith(t *testing.T, cfg config.Config, mod func(*Options)) (*Server, string, *fakeLauncher, *Settings) {
	t.Helper()
	st, err := LoadSettings(filepath.Join(t.TempDir(), "viewer.json"))
	if err != nil {
		t.Fatal(err)
	}
	fl := &fakeLauncher{}
	o := Options{Cfg: cfg, Settings: st, Launch: fl, ThemeReader: func() (bool, error) { return true, nil }}
	mod(&o)
	s, err := NewServer(o)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, u, fl, st
}

// noRedirect keeps the 302 visible; the jar-less client carries cookies by hand.
func noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// session performs the token handshake and returns a client base URL and cookie.
func session(t *testing.T, startURL string) (base string, cookie *http.Cookie) {
	t.Helper()
	resp, err := noRedirect().Get(startURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, "rcv_") {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("no cookie, status %d", resp.StatusCode)
	}
	u, _ := url.Parse(startURL)
	return u.Scheme + "://" + u.Host, cookie
}

func do(t *testing.T, method, target string, cookie *http.Cookie, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := noRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestServer_RejectsWithoutToken(t *testing.T) {
	_, u, _, _ := startServer(t, config.Config{}, true)
	base, cookie := session(t, u)
	for _, p := range []string{"/", "/api/theme", "/api/settings"} {
		resp, body := do(t, "GET", base+p, nil, "", nil)
		if resp.StatusCode != 403 || !strings.Contains(body, `"error"`) || !strings.Contains(body, `"code"`) {
			t.Fatalf("%s without cookie: %d %s", p, resp.StatusCode, body)
		}
	}
	bad := &http.Cookie{Name: "rcv", Value: strings.Repeat("0", 64)}
	if resp, _ := do(t, "GET", base+"/api/theme", bad, "", nil); resp.StatusCode != 403 {
		t.Fatalf("wrong cookie: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", base+"/?t=wrong", nil, "", nil); resp.StatusCode != 403 {
		t.Fatalf("wrong token: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", base+"/api/theme", cookie, "", nil); resp.StatusCode != 200 {
		t.Fatalf("with cookie: %d", resp.StatusCode)
	}
}

func TestServer_TokenURLSetsCookie(t *testing.T) {
	_, u, _, _ := startServer(t, config.Config{}, true)
	if !strings.HasPrefix(u, "http://127.0.0.1:") || !strings.Contains(u, "/?t=") {
		t.Fatalf("start URL %q", u)
	}
	pu, _ := url.Parse(u)
	resp, err := noRedirect().Get(u + "&x=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d cache %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	if loc := resp.Header.Get("Location"); loc != "/?x=1" {
		t.Fatalf("Location %q", loc)
	}
	var c *http.Cookie
	for _, k := range resp.Cookies() {
		c = k
	}
	if c == nil || c.Name != "rcv_"+pu.Port() || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || len(c.Value) != 64 {
		t.Fatalf("cookie %+v", c)
	}
	// The token is consumed by the first exchange.
	if r2, _ := do(t, "GET", u, nil, "", nil); r2.StatusCode != 403 {
		t.Fatalf("token reuse: %d", r2.StatusCode)
	}
	resp2, body := do(t, "GET", "http://"+pu.Host+"/", c, "", nil)
	if resp2.StatusCode != 200 || !strings.Contains(body, "RigControl") {
		t.Fatalf("index: %d %s", resp2.StatusCode, body)
	}
}

func TestServer_TwoServersShareCookieJar(t *testing.T) {
	_, u1, _, _ := startServer(t, config.Config{}, true)
	_, u2, _, _ := startServer(t, config.Config{}, true)
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar}
	for _, u := range []string{u1, u2} {
		resp, err := hc.Get(u) // follows the 302 with the cookie
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d", u, resp.StatusCode)
		}
	}
	for _, u := range []string{u1, u2} {
		pu, _ := url.Parse(u)
		resp, err := hc.Get("http://" + pu.Host + "/api/theme")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("after both handshakes %s: %d", pu.Host, resp.StatusCode)
		}
	}
}

func TestServer_APIErrorsAreJSON(t *testing.T) {
	_, u, _, _ := startServer(t, config.Config{}, true)
	base, cookie := session(t, u)
	resp, body := do(t, "GET", base+"/api/nope", cookie, "", nil)
	if resp.StatusCode != 404 || !strings.Contains(body, `"error"`) {
		t.Fatalf("unknown route: %d %s", resp.StatusCode, body)
	}
	resp, body = do(t, "DELETE", base+"/api/theme", cookie, "", map[string]string{"Origin": base})
	if resp.StatusCode != 405 || !strings.Contains(body, `"error"`) {
		t.Fatalf("wrong method: %d %s", resp.StatusCode, body)
	}
}

func TestServer_RejectsForeignHost(t *testing.T) {
	_, u, _, _ := startServer(t, config.Config{}, true)
	base, cookie := session(t, u)
	port := strings.TrimPrefix(base, "http://127.0.0.1:")
	for _, h := range []string{"localhost:" + port, "evil.test", "127.0.0.1"} {
		resp, _ := do(t, "GET", base+"/api/theme", cookie, "", map[string]string{"Host": h})
		if resp.StatusCode != 403 {
			t.Fatalf("Host %q: %d", h, resp.StatusCode)
		}
	}
	resp, _ := do(t, "PUT", base+"/api/settings", cookie, `{"theme":"dark"}`, map[string]string{"Origin": "http://evil.test"})
	if resp.StatusCode != 403 {
		t.Fatalf("foreign origin: %d", resp.StatusCode)
	}
}

func TestTheme_FollowsSystem(t *testing.T) {
	for _, light := range []bool{true, false} {
		_, u, _, st := startServer(t, config.Config{}, light)
		base, cookie := session(t, u)
		want := map[bool]string{true: "light", false: "dark"}[light]
		get := func() string {
			_, body := do(t, "GET", base+"/api/theme", cookie, "", nil)
			var r struct{ Theme string }
			if err := json.Unmarshal([]byte(body), &r); err != nil {
				t.Fatal(err)
			}
			return r.Theme
		}
		if g := get(); g != want {
			t.Fatalf("system light=%v: got %s", light, g)
		}
		st.Apply("dark", "", 0)
		if g := get(); g != "dark" {
			t.Fatalf("explicit dark: got %s", g)
		}
		st.Apply("light", "", 0)
		if g := get(); g != "light" {
			t.Fatalf("explicit light: got %s", g)
		}
	}
}

func TestAPI_SettingsPut(t *testing.T) {
	_, u, _, st := startServer(t, config.Config{}, true)
	base, cookie := session(t, u)
	resp, body := do(t, "PUT", base+"/api/settings", cookie, `{"theme":"dark","quality":"fast","fps":5}`, map[string]string{"Origin": base})
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if g := st.Snapshot(); g.Theme != "dark" || g.Quality != "fast" || g.FPS != 5 {
		t.Fatalf("%+v", g)
	}
	if _, body := do(t, "GET", base+"/api/settings", cookie, "", nil); !strings.Contains(body, `"fps":5`) {
		t.Fatalf("GET: %s", body)
	}
}

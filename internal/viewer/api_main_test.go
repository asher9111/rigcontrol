package viewer

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/config"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/service"
	"rigcontrol/internal/testenv"
)

// fakeDesktop answers thumbnails with a small JPEG and touches no real screen.
type fakeDesktop struct{}

func (fakeDesktop) Monitors(context.Context) ([]desktop.Monitor, error) {
	return []desktop.Monitor{{Index: 0, Rect: desktop.Rect{W: 640, H: 480}, Primary: true}}, nil
}
func (fakeDesktop) Screenshot(context.Context, int) ([]byte, desktop.Rect, error) {
	return nil, desktop.Rect{}, desktop.ErrNoDesktop
}
func (fakeDesktop) Thumbnail(_ context.Context, monitor, maxw int) ([]byte, desktop.Rect, error) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, maxw, maxw/2)), nil); err != nil {
		return nil, desktop.Rect{}, err
	}
	return b.Bytes(), desktop.Rect{W: 640, H: 480}, nil
}
func (fakeDesktop) Input(context.Context, desktop.InputEvent) error { return nil }

type recPower struct {
	mu    sync.Mutex
	calls []string
	ch    chan string
}

func (p *recPower) rec(s string)                         { p.mu.Lock(); p.calls = append(p.calls, s); p.mu.Unlock(); p.ch <- s }
func (p *recPower) Reboot(time.Duration, string) error   { p.rec("reboot"); return nil }
func (p *recPower) Shutdown(time.Duration, string) error { p.rec("shutdown"); return nil }
func (p *recPower) Logoff() error                        { p.rec("logoff"); return nil }
func (p *recPower) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

func TestAPI_ThumbIsSmallJPEG(t *testing.T) {
	n := testenv.StartNode(t, "astrorig", service.WithDesktop(fakeDesktop{}))
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	resp, body := do(t, "GET", base+"/api/m/astrorig/thumb", cookie, "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("%d %s %.60q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q", cc)
	}
	img, err := jpeg.Decode(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if w := img.Bounds().Dx(); w > 320 || len(body) > 64<<10 {
		t.Fatalf("thumbnail %dpx wide, %d bytes", w, len(body))
	}
	// No desktop on the node: a JSON error, not an image.
	n2 := testenv.StartNode(t, "plainrig")
	_, u2, _, _ := startServer(t, n2.Cfg, true)
	base2, cookie2 := session(t, u2)
	if resp, body := do(t, "GET", base2+"/api/m/plainrig/thumb", cookie2, "", nil); resp.StatusCode != 502 || !strings.Contains(body, `"error"`) {
		t.Fatalf("no desktop: %d %s", resp.StatusCode, body)
	}
	if resp, _ := do(t, "GET", base+"/api/m/..%2fx/thumb", cookie, "", nil); resp.StatusCode != 400 {
		t.Fatalf("bad machine: %d", resp.StatusCode)
	}
}

func TestAPI_PowerNeedsConfirm(t *testing.T) {
	fp := &recPower{ch: make(chan string, 4)}
	n := testenv.StartNode(t, "astrorig", service.WithPower(fp))
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	hdr := map[string]string{"Origin": base}
	for _, b := range []string{`{"action":"reboot"}`, `{"action":"reboot","confirm":false}`, `{"confirm":true}`, `{"action":"format","confirm":true}`, `nope`} {
		if resp, body := do(t, "POST", base+"/api/m/astrorig/power", cookie, b, hdr); resp.StatusCode != 400 {
			t.Fatalf("%s: %d %s", b, resp.StatusCode, body)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if c := fp.got(); len(c) != 0 {
		t.Fatalf("power called without confirm: %v", c)
	}
	if resp, body := do(t, "POST", base+"/api/m/astrorig/power", cookie, `{"action":"reboot","confirm":true}`, hdr); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	select {
	case a := <-fp.ch:
		if a != "reboot" {
			t.Fatalf("got %s", a)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("power backend not called after confirm")
	}
}

func TestAPI_InfoDisksJobs(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	_, body := do(t, "GET", base+"/api/m/astrorig/info", cookie, "", nil)
	var info struct {
		OS        string  `json:"os"`
		Hostname  string  `json:"hostname"`
		UptimeS   float64 `json:"uptime_s"`
		RCVersion string  `json:"rc_version"`
	}
	if err := json.Unmarshal([]byte(body), &info); err != nil || info.OS == "" || info.Hostname == "" {
		t.Fatalf("info: %v %s", err, body)
	}
	resp, body := do(t, "GET", base+"/api/m/astrorig/disks", cookie, "", nil)
	var ds []struct {
		Root  string `json:"root"`
		Total uint64 `json:"total"`
	}
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &ds) != nil {
		t.Fatalf("disks: %d %s", resp.StatusCode, body)
	}
	resp, body = do(t, "GET", base+"/api/m/astrorig/jobs", cookie, "", nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(strings.TrimSpace(body), "[") {
		t.Fatalf("jobs: %d %s", resp.StatusCode, body)
	}
	if resp, _ := do(t, "GET", base+"/api/m/nosuchpc/info", cookie, "", nil); resp.StatusCode != 502 {
		t.Fatalf("unknown machine: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", base+"/api/m/astrorig/info", cookie, "", map[string]string{"Origin": base}); resp.StatusCode != 405 {
		t.Fatalf("POST info: %d", resp.StatusCode)
	}
}

func TestAPI_OpenViewMode(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, fl, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	hdr := map[string]string{"Origin": base}
	for _, mode := range []string{"control", "view"} {
		if resp, body := do(t, "POST", base+"/api/open", cookie, `{"window":"session","machine":"astrorig","mode":"`+mode+`"}`, hdr); resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", mode, resp.StatusCode, body)
		}
	}
	if resp, _ := do(t, "POST", base+"/api/open", cookie, `{"window":"session","machine":"astrorig","mode":"x"}`, hdr); resp.StatusCode != 400 {
		t.Fatalf("bad mode: %d", resp.StatusCode)
	}
	if len(fl.args) != 2 || strings.Contains(strings.Join(fl.args[0], " "), "--view-only") || !strings.Contains(strings.Join(fl.args[1], " "), "--view-only") {
		t.Fatalf("launches: %v", fl.args)
	}
}

func TestUI_AssetsServed(t *testing.T) {
	_, u, _, _ := startServer(t, config.Config{}, true)
	base, cookie := session(t, u)
	want := map[string]string{"/main.html": "text/html", "/theme.css": "text/css", "/main.js": "javascript", "/common.js": "javascript",
		"/session.html": "text/html", "/session.js": "javascript", "/frames.js": "javascript", "/keys.js": "javascript", "/input.js": "javascript"}
	for p, ct := range want {
		resp, body := do(t, "GET", base+p, cookie, "", nil)
		if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), ct) || body == "" {
			t.Fatalf("%s: %d %q", p, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	_, css := do(t, "GET", base+"/theme.css", cookie, "", nil)
	for _, w := range []string{"[data-theme=light]", "[data-theme=dark]"} {
		if !strings.Contains(css, w) {
			t.Fatalf("theme.css lacks %s", w)
		}
	}
}

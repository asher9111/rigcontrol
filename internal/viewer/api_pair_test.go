package viewer

import (
	"bufio"
	"io"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/testenv"
)

type pairRow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	Code        string `json:"code"`
}

func getJSON(t *testing.T, base string, cookie *http.Cookie, path string, out any) {
	t.Helper()
	resp, body := do(t, "GET", base+path, cookie, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: %d %s", path, resp.StatusCode, body)
	}
	if err := json.Unmarshal([]byte(body), out); err != nil {
		t.Fatalf("%s: %v: %s", path, err, body)
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(25 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

type pairEv struct {
	Phase   string `json:"phase"`
	ID      string `json:"id"`
	Code    string `json:"code"`
	Host    string `json:"host"`
	Outcome string `json:"outcome"`
}

// pairPCs is two fresh PCs with a viewer each; the laptop has started a join to the desk.
type pairPCs struct {
	t                    *testing.T
	lbase, dbase         string
	lcookie, dcookie     *http.Cookie
	sc                   *bufio.Scanner
	first                pairEv
	req                  pairRow // the request as the desk's viewer lists it
	deskNode, laptopNode *testenv.Node
}

func startPairing(t *testing.T) *pairPCs {
	t.Helper()
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	lap.Sees(desk)
	desk.Sees(lap)
	_, lu, _, _ := startServer(t, lap.Cfg, true)
	_, du, _, _ := startServer(t, desk.Cfg, true)
	p := &pairPCs{t: t, deskNode: desk, laptopNode: lap}
	p.lbase, p.lcookie = session(t, lu)
	p.dbase, p.dcookie = session(t, du)
	// The page joins by the fingerprint of the row it clicked.
	var near []struct {
		Name        string `json:"name"`
		Fingerprint string `json:"fingerprint"`
	}
	getJSON(t, p.lbase, p.lcookie, "/api/nearby", &near)
	if len(near) != 1 || near[0].Name != "desk" || near[0].Fingerprint == "" {
		t.Fatalf("nearby: %+v", near)
	}
	req, _ := http.NewRequest("POST", p.lbase+"/api/pair/join", strings.NewReader(`{"fingerprint":"`+near[0].Fingerprint+`"}`))
	req.AddCookie(p.lcookie)
	req.Header.Set("Origin", p.lbase)
	resp, err := noRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 {
		t.Fatalf("join: %d", resp.StatusCode)
	}
	p.sc = bufio.NewScanner(resp.Body)
	p.first = p.next()
	if p.first.Phase != "code" || p.first.Code == "" || p.first.Host != "desk" || p.first.ID == "" {
		t.Fatalf("first line: %+v", p.first)
	}
	var reqs []pairRow
	waitUntil(t, "request on desk", func() bool { getJSON(t, p.dbase, p.dcookie, "/api/pair/requests", &reqs); return len(reqs) == 1 })
	if reqs[0].Name != "laptop" || reqs[0].Code != p.first.Code {
		t.Fatalf("requests %+v vs code %q", reqs, p.first.Code)
	}
	p.req = reqs[0]
	return p
}

func (p *pairPCs) next() (ev pairEv) {
	p.t.Helper()
	if !p.sc.Scan() {
		p.t.Fatalf("stream ended: %v", p.sc.Err())
	}
	if err := json.Unmarshal(p.sc.Bytes(), &ev); err != nil {
		p.t.Fatal(err)
	}
	return ev
}

func (p *pairPCs) allow(code string) (int, string) {
	r, body := do(p.t, "POST", p.dbase+"/api/pair/requests/"+p.req.ID+"/allow", p.dcookie, `{"code":"`+code+`"}`, map[string]string{"Origin": p.dbase})
	return r.StatusCode, body
}

func (p *pairPCs) answer(action string) (int, string) {
	r, body := do(p.t, "POST", p.lbase+"/api/pair/join/"+p.first.ID+"/"+action, p.lcookie, "", map[string]string{"Origin": p.lbase})
	return r.StatusCode, body
}

func (p *pairPCs) lists(base string, c *http.Cookie, name string) bool {
	var ms []machineRow
	getJSON(p.t, base, c, "/api/machines", &ms)
	for _, m := range ms {
		if m.Name == name {
			return true
		}
	}
	return false
}

// Allow on the desk, then Yes on the laptop: both end up in one group.
func TestPair_AllowConfirm(t *testing.T) {
	p := startPairing(t)
	if r, _ := do(t, "POST", p.dbase+"/api/pair/requests/"+p.req.ID+"/allow", p.dcookie, "", nil); r.StatusCode != 403 {
		t.Fatalf("allow without Origin: %d", r.StatusCode)
	}
	if c, body := p.allow(p.req.Code); c != 200 {
		t.Fatalf("allow: %d %s", c, body)
	}
	if ev := p.next(); ev.Phase != "approved" {
		t.Fatalf("after Allow: %+v", ev)
	}
	// Approved on the desk, not yet joined: the request is still listed.
	var reqs []struct {
		State string `json:"state"`
	}
	getJSON(t, p.dbase, p.dcookie, "/api/pair/requests", &reqs)
	if len(reqs) != 1 || reqs[0].State != "approved" {
		t.Fatalf("requests after Allow: %+v", reqs)
	}
	if p.lists(p.lbase, p.lcookie, "desk") {
		t.Fatal("joined before confirming")
	}
	if c, body := p.answer("confirm"); c != 200 {
		t.Fatalf("confirm: %d %s", c, body)
	}
	if ev := p.next(); ev.Outcome != "allowed" {
		t.Fatalf("outcome: %+v", ev)
	}
	waitUntil(t, "desk lists laptop", func() bool { return p.lists(p.dbase, p.dcookie, "laptop") })
	waitUntil(t, "laptop lists desk", func() bool { return p.lists(p.lbase, p.lcookie, "desk") })
	waitUntil(t, "request gone", func() bool { getJSON(t, p.dbase, p.dcookie, "/api/pair/requests", &reqs); return len(reqs) == 0 })
}

// No on the laptop after the desk allowed: nothing is admitted.
func TestPair_AllowThenDecline(t *testing.T) {
	p := startPairing(t)
	if c, body := p.allow(p.req.Code); c != 200 {
		t.Fatalf("allow: %d %s", c, body)
	}
	if ev := p.next(); ev.Phase != "approved" {
		t.Fatalf("after Allow: %+v", ev)
	}
	if c, body := p.answer("decline"); c != 200 {
		t.Fatalf("decline: %d %s", c, body)
	}
	if ev := p.next(); ev.Outcome != "declined" {
		t.Fatalf("outcome: %+v", ev)
	}
	var reqs []pairRow
	waitUntil(t, "request gone", func() bool { getJSON(t, p.dbase, p.dcookie, "/api/pair/requests", &reqs); return len(reqs) == 0 })
	time.Sleep(200 * time.Millisecond)
	if p.lists(p.dbase, p.dcookie, "laptop") || p.lists(p.lbase, p.lcookie, "desk") {
		t.Fatal("a PC was admitted after the decline")
	}
}

// Allow with a code that is not the request's is refused with an error the page can show.
func TestPair_AllowWrongCode(t *testing.T) {
	p := startPairing(t)
	wrong := "000000"
	if p.req.Code == wrong {
		wrong = "111111"
	}
	c, body := p.allow(wrong)
	if c < 400 || !strings.Contains(body, "wrong_code") || !strings.Contains(body, `"message"`) {
		t.Fatalf("wrong code: %d %s", c, body)
	}
	var reqs []struct {
		State string `json:"state"`
	}
	getJSON(t, p.dbase, p.dcookie, "/api/pair/requests", &reqs)
	if len(reqs) != 1 || reqs[0].State == "approved" {
		t.Fatalf("request after a wrong code: %+v", reqs)
	}
	if p.lists(p.dbase, p.dcookie, "laptop") {
		t.Fatal("admitted on a wrong code")
	}
}

func TestPair_Deny(t *testing.T) {
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	lap.Sees(desk)
	_, lu, _, _ := startServer(t, lap.Cfg, true)
	_, du, _, _ := startServer(t, desk.Cfg, true)
	lbase, lcookie := session(t, lu)
	dbase, dcookie := session(t, du)

	req, _ := http.NewRequest("POST", lbase+"/api/pair/join", strings.NewReader(`{"machine":"desk"}`))
	req.AddCookie(lcookie)
	req.Header.Set("Origin", lbase)
	resp, err := noRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	if !sc.Scan() {
		t.Fatal("no first line")
	}
	var reqs []pairRow
	waitUntil(t, "request on desk", func() bool { getJSON(t, dbase, dcookie, "/api/pair/requests", &reqs); return len(reqs) == 1 })
	if r, body := do(t, "POST", dbase+"/api/pair/requests/"+reqs[0].ID+"/deny", dcookie, "", map[string]string{"Origin": dbase}); r.StatusCode != 200 {
		t.Fatalf("deny: %d %s", r.StatusCode, body)
	}
	if !sc.Scan() || !strings.Contains(sc.Text(), `"denied"`) {
		t.Fatalf("outcome line: %q", sc.Text())
	}
}

// Closing the page's request withdraws the join request on the host.
func TestPair_DisconnectWithdraws(t *testing.T) {
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	lap.Sees(desk)
	_, lu, _, _ := startServer(t, lap.Cfg, true)
	_, du, _, _ := startServer(t, desk.Cfg, true)
	lbase, lcookie := session(t, lu)
	dbase, dcookie := session(t, du)

	req, _ := http.NewRequest("POST", lbase+"/api/pair/join", strings.NewReader(`{"machine":"desk"}`))
	req.AddCookie(lcookie)
	req.Header.Set("Origin", lbase)
	resp, err := noRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if !bufio.NewScanner(resp.Body).Scan() {
		t.Fatal("no first line")
	}
	var reqs []pairRow
	waitUntil(t, "request on desk", func() bool { getJSON(t, dbase, dcookie, "/api/pair/requests", &reqs); return len(reqs) == 1 })
	resp.Body.Close() // the join dialog was cancelled
	waitUntil(t, "request withdrawn", func() bool { getJSON(t, dbase, dcookie, "/api/pair/requests", &reqs); return len(reqs) == 0 })
}

func TestPair_Validation(t *testing.T) {
	n := testenv.StartNode(t, "desk")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	hdr := map[string]string{"Origin": base}
	for _, body := range []string{`{}`, `{"machine":"../x"}`, `nope`, `{"fingerprint":"a b"}`, `{"fingerprint":"../../x00000000"}`, `{"fingerprint":"ab"}`} {
		if r, _ := do(t, "POST", base+"/api/pair/join", cookie, body, hdr); r.StatusCode != 400 {
			t.Fatalf("join %s: %d", body, r.StatusCode)
		}
	}
	if r, _ := do(t, "POST", base+"/api/pair/join", cookie, `{"machine":"desk"}`, map[string]string{"Origin": "http://evil.test"}); r.StatusCode != 403 {
		t.Fatalf("foreign origin: %d", r.StatusCode)
	}
	// An unknown request id is the node's own 404, body kept.
	r, body := do(t, "POST", base+"/api/pair/requests/nope/allow", cookie, "", hdr)
	if r.StatusCode != 404 || !strings.Contains(body, `"error"`) {
		t.Fatalf("unknown id: %d %s", r.StatusCode, body)
	}
	for _, a := range []string{"confirm", "decline"} {
		if r, _ := do(t, "POST", base+"/api/pair/join/x/"+a, cookie, "", map[string]string{"Origin": "http://evil.test"}); r.StatusCode != 403 {
			t.Fatalf("%s foreign origin: %d", a, r.StatusCode)
		}
		if r, _ := do(t, "GET", base+"/api/pair/join/x/"+a, cookie, "", nil); r.StatusCode != 405 {
			t.Fatalf("GET %s: %d", a, r.StatusCode)
		}
		// Unknown id: the node's own answer comes through (never a viewer 2xx).
		if r, body := do(t, "POST", base+"/api/pair/join/nope/"+a, cookie, "", hdr); r.StatusCode < 400 {
			t.Fatalf("%s unknown id: %d %s", a, r.StatusCode, body)
		}
	}
	if r, _ := do(t, "GET", base+"/api/pair/requests/x/allow", cookie, "", nil); r.StatusCode != 405 {
		t.Fatalf("GET allow: %d", r.StatusCode)
	}
}

func TestPair_NodeDown(t *testing.T) {
	n := testenv.StartNode(t, "desk")
	cfg := n.Cfg
	n.Stop()
	_, u, _, _ := startServer(t, cfg, true)
	base, cookie := session(t, u)
	if r, body := do(t, "GET", base+"/api/nearby", cookie, "", nil); r.StatusCode != 502 || !strings.Contains(body, "node_down") {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
}

func TestAttention(t *testing.T) {
	n := testenv.StartNode(t, "desk")
	flashes := 0
	_, u, _, _ := startServerWith(t, n.Cfg, func(o *Options) { o.Attention = func() error { flashes++; return nil } })
	base, cookie := session(t, u)
	if r, _ := do(t, "POST", base+"/api/attention", cookie, "", nil); r.StatusCode != 403 {
		t.Fatalf("without Origin: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", base+"/api/attention", cookie, "", nil); r.StatusCode != 405 {
		t.Fatalf("GET: %d", r.StatusCode)
	}
	if r, body := do(t, "POST", base+"/api/attention", cookie, "", map[string]string{"Origin": base}); r.StatusCode != 200 {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	if flashes != 1 {
		t.Fatalf("flashes %d", flashes)
	}
}

func TestSelfGroupMember(t *testing.T) {
	n := testenv.StartNode(t, "desk")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	var self struct {
		Group struct {
			Member bool `json:"member"`
		} `json:"group"`
	}
	getJSON(t, base, cookie, "/api/self", &self)
	if self.Group.Member {
		t.Fatal("a fresh PC is in a group")
	}
}

// roundTripFunc is a node that answers from a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The pause header of the node's request list reaches the page (the node's
// pause hook is not reachable from here).
func TestPair_PausedHeaderPassesThrough(t *testing.T) {
	n := testenv.StartNode(t, "desk")
	s, u, _, _ := startServer(t, n.Cfg, true)
	until := "2026-12-05T10:05:00Z"
	s.node.hc = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		h := http.Header{"Content-Type": {"application/json"}, "X-Pair-Paused-Until": {until}}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("[]
")), Request: r}, nil
	})}
	base, cookie := session(t, u)
	r, body := do(t, "GET", base+"/api/pair/requests", cookie, "", nil)
	if r.StatusCode != 200 || r.Header.Get("X-Pair-Paused-Until") != until || body != "[]
" {
		t.Fatalf("%d %v %q", r.StatusCode, r.Header, body)
	}
}

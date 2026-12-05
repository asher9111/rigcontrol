package viewer

import (
	"bufio"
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

// Nearby lists the other PC; a join shows up as a request on the other PC's
// viewer; Allow puts both in one group.
func TestPair_JoinAllow(t *testing.T) {
	desk := testenv.StartNode(t, "desk")
	lap := testenv.StartNode(t, "laptop")
	lap.Sees(desk)
	desk.Sees(lap)
	_, lu, _, _ := startServer(t, lap.Cfg, true)
	_, du, _, _ := startServer(t, desk.Cfg, true)
	lbase, lcookie := session(t, lu)
	dbase, dcookie := session(t, du)

	var near []struct {
		Name        string `json:"name"`
		Fingerprint string `json:"fingerprint"`
	}
	getJSON(t, lbase, lcookie, "/api/nearby", &near)
	if len(near) != 1 || near[0].Name != "desk" {
		t.Fatalf("nearby: %+v", near)
	}

	// Start the join: the first stream line carries the code to compare.
	req, _ := http.NewRequest("POST", lbase+"/api/pair/join", strings.NewReader(`{"machine":"desk"}`))
	req.AddCookie(lcookie)
	req.Header.Set("Origin", lbase)
	resp, err := noRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("join: %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	next := func() (ev struct {
		Code    string `json:"code"`
		Outcome string `json:"outcome"`
		Host    string `json:"host"`
	}) {
		t.Helper()
		if !sc.Scan() {
			t.Fatalf("stream ended: %v", sc.Err())
		}
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	first := next()
	if first.Code == "" || first.Host != "desk" {
		t.Fatalf("first line: %+v", first)
	}

	var reqs []pairRow
	waitUntil(t, "request on desk", func() bool { getJSON(t, dbase, dcookie, "/api/pair/requests", &reqs); return len(reqs) == 1 })
	if reqs[0].Name != "laptop" || reqs[0].Code != first.Code {
		t.Fatalf("requests %+v vs code %q", reqs, first.Code)
	}

	hdr := map[string]string{"Origin": dbase}
	if resp, _ := do(t, "POST", dbase+"/api/pair/requests/"+reqs[0].ID+"/allow", dcookie, "", nil); resp.StatusCode != 403 {
		t.Fatalf("allow without Origin: %d", resp.StatusCode)
	}
	if resp, body := do(t, "POST", dbase+"/api/pair/requests/"+reqs[0].ID+"/allow", dcookie, `{"code":"`+reqs[0].Code+`"}`, hdr); resp.StatusCode != 200 {
		t.Fatalf("allow: %d %s", resp.StatusCode, body)
	}
	if ev := next(); ev.Outcome != "allowed" {
		t.Fatalf("outcome: %+v", ev)
	}

	has := func(base string, c *http.Cookie, name string) func() bool {
		return func() bool {
			var ms []machineRow
			getJSON(t, base, c, "/api/machines", &ms)
			for _, m := range ms {
				if m.Name == name {
					return true
				}
			}
			return false
		}
	}
	waitUntil(t, "desk lists laptop", has(dbase, dcookie, "laptop"))
	waitUntil(t, "laptop lists desk", has(lbase, lcookie, "desk"))
	getJSON(t, dbase, dcookie, "/api/pair/requests", &reqs)
	if len(reqs) != 0 {
		t.Fatalf("request left over: %+v", reqs)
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
	for _, body := range []string{`{}`, `{"machine":"../x"}`, `nope`} {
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

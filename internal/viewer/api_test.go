package viewer

import (
	"encoding/json"
	"strings"
	"testing"

	"rigcontrol/internal/testenv"
)

func TestAPI_Machines(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, _, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	resp, body := do(t, "GET", base+"/api/machines", cookie, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	var ms []struct {
		Name   string `json:"name"`
		Online bool   `json:"online"`
		Self   bool   `json:"self"`
	}
	if err := json.Unmarshal([]byte(body), &ms); err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || ms[0].Name != "astrorig" || !ms[0].Online || !ms[0].Self {
		t.Fatalf("machines: %s", body)
	}
}

func TestAPI_MachinesNodeDown(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	cfg := n.Cfg
	n.Stop()
	_, u, _, _ := startServer(t, cfg, true)
	base, cookie := session(t, u)
	resp, body := do(t, "GET", base+"/api/machines", cookie, "", nil)
	if resp.StatusCode != 502 || !strings.Contains(body, `"error"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestAPI_OpenLaunches(t *testing.T) {
	n := testenv.StartNode(t, "astrorig")
	_, u, fl, _ := startServer(t, n.Cfg, true)
	base, cookie := session(t, u)
	hdr := map[string]string{"Origin": base}
	if resp, body := do(t, "POST", base+"/api/open", cookie, `{"window":"session","machine":"astrorig"}`, hdr); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if resp, _ := do(t, "POST", base+"/api/open", cookie, `{"window":"files"}`, hdr); resp.StatusCode != 200 {
		t.Fatalf("files: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", base+"/api/open", cookie, `{"window":"session"}`, hdr); resp.StatusCode != 400 {
		t.Fatalf("session without machine: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", base+"/api/open", cookie, `{"window":"session","machine":"../x"}`, hdr); resp.StatusCode != 400 {
		t.Fatalf("bad machine: %d", resp.StatusCode)
	}
	for _, h := range []map[string]string{nil, {"Origin": "http://evil.test"}} {
		if resp, _ := do(t, "POST", base+"/api/open", cookie, `{"window":"files"}`, h); resp.StatusCode != 403 {
			t.Fatalf("origin %v: %d", h, resp.StatusCode)
		}
	}
	if len(fl.args) != 2 {
		t.Fatalf("launches: %v", fl.args)
	}
	if a := fl.args[0]; len(a) < 2 || a[0] != "--session" || a[1] != "astrorig" {
		t.Fatalf("args %v", a)
	} else if strings.Join(a[2:], " ") != "--data-dir "+n.Cfg.DataDir+" --pipe "+n.Cfg.Pipe {
		t.Fatalf("data-dir/pipe not passed through: %v", a)
	}
	if a := fl.args[1]; a[0] != "--files" {
		t.Fatalf("args %v", a)
	}
}

package peerapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/fsops"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
)

func auditedGroup(t *testing.T) (*peertest.Node, *peertest.Node, *audit.Log) {
	t.Helper()
	g := peertest.NewGroup(t, "a", "b")
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	g[1].Server.Audit = l
	return g[0], g[1], l
}

func TestPeerRequestIsAudited(t *testing.T) {
	a, b, l := auditedGroup(t)
	root := t.TempDir()
	if _, err := a.Client(b).List(context.Background(), root, fsops.ListOptions{}); err != nil {
		t.Fatal(err)
	}
	evs, _ := l.Read(time.Time{})
	if len(evs) != 1 {
		t.Fatalf("events: %+v", evs)
	}
	e := evs[0]
	if e.Peer != "a" || e.PeerFP != a.Trust.Fingerprint() || e.Action != "GET /v1/fs/list" || e.Result != "200" || e.Args["path"] != root {
		t.Errorf("event: %+v", e)
	}
}

func TestAudit_BodyLoggedHandlerStillSeesIt_SecretsRedacted(t *testing.T) {
	a, b, l := auditedGroup(t)
	d := filepath.Join(t.TempDir(), "made")
	if err := a.Client(b).Mkdir(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	evs, _ := l.Read(time.Time{})
	if len(evs) != 1 || evs[0].Action != "POST /v1/fs/mkdir" || evs[0].Args["path"] != d {
		t.Fatalf("events: %+v", evs)
	}

	b.Server.Mux.Handle("POST /v1/test/secret", b.Server.Member(func(w http.ResponseWriter, r *http.Request) {
		peerapi.WriteJSON(w, http.StatusTeapot, map[string]string{})
	}))
	err := a.Client(b).Do(context.Background(), http.MethodPost, "/v1/test/secret", map[string]any{"code": "ABCD1234", "name": "x", "nested": map[string]any{"Proof": "p"}}, nil)
	if err == nil {
		t.Fatal("want teapot error")
	}
	evs, _ = l.Read(time.Time{})
	e := evs[len(evs)-1]
	if e.Result != "418" || e.Args["code"] != "[redacted]" || e.Args["name"] != "x" || e.Args["nested"].(map[string]any)["Proof"] != "[redacted]" {
		t.Errorf("event: %+v", e)
	}
}

func TestAudit_Route(t *testing.T) {
	a, b, _ := auditedGroup(t)
	c := a.Client(b)
	ctx := context.Background()
	if _, err := c.Info(ctx); err != nil {
		t.Fatal(err)
	}
	evs, err := c.Audit(ctx, time.Time{})
	if err != nil || len(evs) < 1 || evs[0].Action != "GET /v1/info" {
		t.Fatalf("audit: %v %+v", err, evs)
	}
	evs, err = c.Audit(ctx, time.Now().Add(time.Hour))
	if err != nil || len(evs) != 0 {
		t.Fatalf("future since: %v %+v", err, evs)
	}
	err = c.Do(ctx, http.MethodGet, "/v1/audit?since=garbage", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "since") {
		t.Fatalf("bad since: %v", err)
	}
}

func TestAudit_NilIsNoop(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	if _, err := g[0].Client(g[1]).Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	evs, err := g[0].Client(g[1]).Audit(context.Background(), time.Time{})
	if err != nil || len(evs) != 0 {
		t.Fatalf("%v %+v", err, evs)
	}
}

func TestAudit_FileStreamKeepsTrailersAndIsLogged(t *testing.T) {
	a, b, l := auditedGroup(t)
	p, data := writeRand(t, 1<<20+7)
	fs, err := a.Client(b).OpenFile(context.Background(), p, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Body.Close()
	if _, err := io.Copy(io.Discard, fs.Body); err != nil {
		t.Fatal(err)
	}
	if sha, changed := fs.Trailer(); sha != sum(data) || changed {
		t.Fatalf("trailer sha=%q changed=%v", sha, changed)
	}
	evs, _ := l.Read(time.Time{})
	if len(evs) != 1 || evs[0].Action != "GET /v1/fs/file" || evs[0].Result != "200" || evs[0].Args["path"] != p {
		t.Fatalf("events: %+v", evs)
	}
}

func TestAudit_RejectionsAreLogged(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	a, b := g[0], g[1]
	l, _ := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	defer l.Close()
	a.Server.Audit = l

	out := peertest.Outsider(t, "mallory")
	out.RawClient(a).Info(context.Background())
	if _, err := a.Trust.Revoke(b.Trust.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	b.Client(a).Info(context.Background())

	evs, _ := l.Read(time.Time{})
	if len(evs) != 2 {
		t.Fatalf("events: %+v", evs)
	}
	for _, e := range evs {
		if e.Result != "403" || e.Action != "GET /v1/info" {
			t.Errorf("event: %+v", e)
		}
	}
	if evs[0].Peer != "mallory" || evs[0].Args["error"] != "not_member" || evs[0].PeerFP != out.Trust.Fingerprint() {
		t.Errorf("outsider: %+v", evs[0])
	}
	if evs[1].Peer != "b" || evs[1].Args["error"] != "revoked" || evs[1].PeerFP != b.Trust.Fingerprint() {
		t.Errorf("revoked: %+v", evs[1])
	}
}

func TestAudit_UncapturedBodiesAreMarked(t *testing.T) {
	a, b, l := auditedGroup(t)
	b.Server.Mux.Handle("POST /v1/test/body", b.Server.Member(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		peerapi.WriteJSON(w, http.StatusOK, map[string]int64{"n": n})
	}))
	post := func(ct string, body []byte) {
		req, _ := http.NewRequest(http.MethodPost, a.Client(b).Base+"/v1/test/body", bytes.NewReader(body))
		req.Header.Set("Content-Type", ct)
		resp, err := a.Client(b).HTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]int64
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if out["n"] != int64(len(body)) {
			t.Fatalf("handler saw %d of %d bytes", out["n"], len(body))
		}
	}
	big := append([]byte(`["`), bytes.Repeat([]byte("x"), 70<<10)...)
	big = append(big, '"', ']')
	post("application/json", big)
	post("text/plain", []byte("hello"))
	post("application/json", []byte(`[1,2]`))
	evs, _ := l.Read(time.Time{})
	if len(evs) != 3 {
		t.Fatalf("events: %+v", evs)
	}
	if evs[0].Args["body"] != "[not captured: >64KiB]" || evs[1].Args["body"] != "[not captured: non-JSON]" {
		t.Errorf("markers: %+v %+v", evs[0].Args, evs[1].Args)
	}
	if arr, ok := evs[2].Args["body"].([]any); !ok || len(arr) != 2 {
		t.Errorf("array body: %+v", evs[2].Args)
	}
}

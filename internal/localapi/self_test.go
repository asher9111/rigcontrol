package localapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/peers"
)

// /local/self and the self row of /local/machines report the addresses other
// PCs reach this node at, not the wildcard listen address.
func TestSelf_ReportsReachableAddrs(t *testing.T) {
	g := peertest.NewGroup(t, "rig")
	reg, err := peers.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := NewPool(g[0].Trust)
	lan := []string{"192.168.1.20:47800", "10.0.0.5:47800"}
	a := New(Options{Name: "rig", Trust: g[0].Trust, Peers: reg, Server: g[0].Server, Pool: pool,
		Addr: "[::]:47800", Addrs: func() []string { return lan }})
	t.Cleanup(func() { a.Close(); pool.Close() })

	get := func(path string, v any) {
		t.Helper()
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			t.Fatal(err)
		}
	}
	var self struct {
		Addr  string   `json:"addr"`
		Addrs []string `json:"addrs"`
	}
	get("/local/self", &self)
	if self.Addr != lan[0] || len(self.Addrs) != 2 || self.Addrs[1] != lan[1] {
		t.Fatalf("self = %+v", self)
	}
	var ms []Machine
	get("/local/machines", &ms)
	if len(ms) != 1 || !ms[0].Self || ms[0].Addr != lan[0] || len(ms[0].Addrs) != 2 {
		t.Fatalf("machines = %+v", ms)
	}
}

// /local/self reports the running exe's SHA-256 (the update helper's health
// check compares it with the pushed exe).
func TestSelf_ReportsExeSHA(t *testing.T) {
	g := peertest.NewGroup(t, "rig")
	reg, err := peers.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := NewPool(g[0].Trust)
	g[0].Server.ExeSHA = func() string { return "abc123" }
	a := New(Options{Name: "rig", Trust: g[0].Trust, Peers: reg, Server: g[0].Server, Pool: pool})
	t.Cleanup(func() { a.Close(); pool.Close() })
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/local/self", nil))
	var self struct {
		Version   string `json:"version"`
		ExeSHA256 string `json:"exe_sha256"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &self); err != nil || self.ExeSHA256 != "abc123" || self.Version == "" {
		t.Fatalf("self = %+v, %v (%s)", self, err, rec.Body)
	}
}

package localapi

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"rigcontrol/internal/discovery"
	"rigcontrol/internal/identity"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peerapi/peertest"
)

// sightingOf records n's discovery reply as a querier in no group gets it.
// The group claimed is groupCA's (a liar outside the group may claim it).
func sightingOf(a *API, n *peertest.Node, addr string, ca bool, groupCA *x509.Certificate) {
	id := n.Trust.Identity()
	b := discovery.Beacon{
		Kind: discovery.KindAnnounce, Name: n.Name, Fingerprint: n.Trust.Fingerprint(), Port: 47800, Time: time.Now(),
		Cert: id.Cert.Raw, CA: ca, GroupCA: groupCA.Raw, Group: identity.Fingerprint(groupCA.PublicKey.(ed25519.PublicKey)),
	}
	a.record(b, addr, false)
}

func target(t *testing.T, a *API, machine, fp string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	n, ok := a.joinTarget(rec, machine, fp)
	if !ok {
		t.Fatalf("joinTarget(%q, %q): %d %s", machine, fp, rec.Code, rec.Body)
	}
	return n.Name
}

// A name pick is redirected only to a CA claimant whose certificate chains
// to the group's CA, never away from a PC that itself claims the CA key, and
// a fingerprint pick never.
func TestJoinTarget_RedirectOnlyToProvenMainPC(t *testing.T) {
	g := peertest.NewGroup(t, "desk", "laptop", "work")
	desk, lap, work := g[0], g[1], g[2]
	nas := peertest.Outsider(t, "nas")
	evil := peertest.Outsider(t, "evil")
	a := newTestAPI(t, nas)
	ca := desk.Trust.CACert()

	sightingOf(a, lap, "192.168.0.2:47800", false, ca)
	sightingOf(a, evil, "192.168.0.66:47800", true, ca) // claims the CA key; not in the group
	if got := target(t, a, "laptop", ""); got != "laptop" {
		t.Fatalf("redirected to %q by an unproven claim", got)
	}
	for _, n := range a.nearby() {
		if n.Name == "laptop" && n.Main != "" {
			t.Fatalf("unproven main PC shown: %+v", n)
		}
	}

	sightingOf(a, work, "192.168.0.3:47800", true, ca) // claims too (a promoted holder)
	time.Sleep(10 * time.Millisecond)
	sightingOf(a, desk, "192.168.0.1:47800", true, ca)
	if got := target(t, a, "laptop", ""); got != "desk" {
		t.Fatalf("name pick of a member went to %q, want its proven main PC", got)
	}
	if got := target(t, a, "", lap.Trust.Fingerprint()); got != "laptop" {
		t.Fatalf("fingerprint pick redirected to %q", got)
	}
	if got := target(t, a, "work", ""); got != "work" {
		t.Fatalf("a PC claiming the CA key was replaced by %q", got)
	}
}

func TestPairPaused_Exposed(t *testing.T) {
	n := peertest.Outsider(t, "desk")
	a := newTestAPI(t, n)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	var self struct {
		PairPausedUntil *time.Time `json:"pair_paused_until"`
	}
	if json.Unmarshal(get("/local/self").Body.Bytes(), &self); self.PairPausedUntil != nil {
		t.Fatal("paused from the start")
	}
	for i := 0; i < pairing.MaxAbandoned; i++ {
		n.Server.PairRequests.Abandoned()
	}
	if json.Unmarshal(get("/local/self").Body.Bytes(), &self); self.PairPausedUntil == nil || time.Until(*self.PairPausedUntil) <= 0 {
		t.Fatalf("self: %+v", self)
	}
	rec := get("/local/pair/requests")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Pair-Paused-Until") == "" || rec.Body.String() != "[]\n" {
		t.Fatalf("requests: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

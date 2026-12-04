package peerapi_test

import (
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/identity"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/trust"
)

// openPairing gives n a peer registry and an open pairing window; it returns
// the code and the registry.
func openPairing(t *testing.T, n *peertest.Node) (string, *peers.Registry) {
	t.Helper()
	reg, err := peers.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := pairing.NewWindow(time.Now)
	code := w.Open(10*time.Minute, 3)
	n.Server.Peers = reg
	n.Server.Pairing = w
	return code, reg
}

func wrongCode(code string) string {
	for {
		if c := pairing.NewCode(); c != code {
			return c
		}
	}
}

func asPeerError(t *testing.T, err error) *peerapi.Error {
	t.Helper()
	var e *peerapi.Error
	if !errors.As(err, &e) {
		t.Fatalf("want *peerapi.Error, got %v", err)
	}
	return e
}

func wantForbidden(t *testing.T, err error, msg string) {
	t.Helper()
	e := asPeerError(t, err)
	if e.Status != http.StatusForbidden || e.Code != peerapi.CodeForbidden || !strings.Contains(e.Message, msg) {
		t.Fatalf("want 403 forbidden containing %q, got %+v", msg, e)
	}
}

func peerOf(n *peertest.Node) peers.Peer {
	return peers.Peer{Name: n.Name, Fingerprint: n.Trust.Fingerprint(), Addr: n.Addr}
}

func TestJoin_EndToEnd(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	code, reg := openPairing(t, h)
	j := peertest.Outsider(t, "joiner")

	host, err := peerapi.Join(ctx(t), j.Trust, h.Addr, "joiner", code)
	if err != nil {
		t.Fatal(err)
	}
	if host.Name != "holder" || host.Fingerprint != h.Trust.Fingerprint() || host.Addr != h.Addr {
		t.Errorf("host = %+v", host)
	}
	if !j.Trust.IsMember() || j.Trust.IsCAHolder() {
		t.Fatalf("joiner member=%v holder=%v", j.Trust.IsMember(), j.Trust.IsCAHolder())
	}
	if !j.Trust.CACert().Equal(h.Trust.CACert()) {
		t.Fatal("joiner has a different CA")
	}
	if cn := j.Trust.Identity().Cert.Subject.CommonName; cn != "joiner" {
		t.Errorf("member cert CN = %q", cn)
	}
	// Member-only routes now work both ways.
	if _, err := j.Client(h).Info(ctx(t)); err != nil {
		t.Fatalf("joiner -> holder: %v", err)
	}
	if _, err := h.Client(j).Info(ctx(t)); err != nil {
		t.Fatalf("holder -> joiner: %v", err)
	}
	// The host registered the joiner.
	p, err := reg.Resolve("joiner")
	if err != nil || p.Fingerprint != j.Trust.Fingerprint() {
		t.Fatalf("registry: %+v %v", p, err)
	}
	// The code is single-use: the window closed on success.
	other := peertest.Outsider(t, "other")
	_, err = peerapi.Join(ctx(t), other.Trust, h.Addr, "other", code)
	wantForbidden(t, err, "no pairing code")
	if other.Trust.IsMember() {
		t.Fatal("second join with a used code succeeded")
	}
}

func TestJoin_WrongCodeThreeTimesClosesWindow(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	code, reg := openPairing(t, h)
	j := peertest.Outsider(t, "joiner")

	for i := 0; i < 3; i++ {
		_, err := peerapi.Join(ctx(t), j.Trust, h.Addr, "joiner", wrongCode(code))
		wantForbidden(t, err, "wrong pairing code")
	}
	_, err := peerapi.Join(ctx(t), j.Trust, h.Addr, "joiner", code)
	wantForbidden(t, err, "too many")
	if j.Trust.IsMember() {
		t.Fatal("joiner became a member")
	}
	if len(reg.All()) != 0 {
		t.Fatalf("registry: %+v", reg.All())
	}
}

// startRelay runs a TLS-terminating HTTP/2 relay in front of target that uses
// its own key on both legs, as an active LAN attacker would.
func startRelay(t *testing.T, target *peertest.Node) string {
	t.Helper()
	rst, err := trust.Load(t.TempDir(), "relay")
	if err != nil {
		t.Fatal(err)
	}
	id := rst.Identity()
	cert := tls.Certificate{Certificate: [][]byte{id.Cert.Raw}, PrivateKey: id.Key}
	tr := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{
		MinVersion:           tls.VersionTLS13,
		InsecureSkipVerify:   true,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &cert, nil },
	}}
	t.Cleanup(tr.CloseIdleConnections)
	u, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(u)
	rp.Transport = tr
	srv := httptest.NewUnstartedServer(rp)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "https://")
}

func TestJoin_RelayDetected(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	code, reg := openPairing(t, h)
	j := peertest.Outsider(t, "joiner")
	relay := startRelay(t, h)

	// Even with the right code, the fingerprints each side binds differ.
	_, err := peerapi.Join(ctx(t), j.Trust, relay, "joiner", code)
	wantForbidden(t, err, "wrong pairing code")
	if j.Trust.IsMember() {
		t.Fatal("joiner accepted membership through a relay")
	}
	if len(reg.All()) != 0 {
		t.Fatalf("host registered someone: %+v", reg.All())
	}
}

// startSwitchProxy forwards the first TCP connection to first and every later
// one to second.
func startSwitchProxy(t *testing.T, first, second string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var n atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			target := second
			if n.Add(1) == 1 {
				target = first
			}
			d, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			go func() { io.Copy(d, c); d.Close() }()
			go func() { io.Copy(c, d); c.Close() }()
		}
	}()
	return ln.Addr().String()
}

func TestJoin_PinsHostBetweenRounds(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	code, _ := openPairing(t, h)
	var impostorHits atomic.Int32
	imp := peertest.NewGroupWith(t, func(_ string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			impostorHits.Add(1)
			next.ServeHTTP(w, r)
		})
	}, "impostor")[0]
	openPairing(t, imp)
	j := peertest.Outsider(t, "joiner")

	addr := startSwitchProxy(t, h.Addr, imp.Addr)
	_, err := peerapi.Join(ctx(t), j.Trust, addr, "joiner", code)
	if err == nil || !strings.Contains(err.Error(), "host certificate changed") {
		t.Fatalf("want host-changed error, got %v", err)
	}
	if impostorHits.Load() != 0 {
		t.Fatalf("joiner sent %d request(s) to a different host", impostorHits.Load())
	}
	if j.Trust.IsMember() {
		t.Fatal("joiner became a member")
	}
}

// A host that issues membership without proving the code (here: a real host
// whose host_confirm is tampered with) must not be trusted.
func TestJoin_HostConfirmVerifiedBeforeAccepting(t *testing.T) {
	h := peertest.NewGroupWith(t, func(_ string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/pair/finish" {
				next.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
				t.Errorf("finish: %d %s", rec.Code, rec.Body)
				return
			}
			body["host_confirm"] = make([]byte, 32)
			peerapi.WriteJSON(w, http.StatusOK, body)
		})
	}, "holder")[0]
	code, _ := openPairing(t, h)
	j := peertest.Outsider(t, "joiner")

	_, err := peerapi.Join(ctx(t), j.Trust, h.Addr, "joiner", code)
	if err == nil || !strings.Contains(err.Error(), "did not prove the pairing code") {
		t.Fatalf("want host-proof error, got %v", err)
	}
	if j.Trust.IsMember() {
		t.Fatal("joiner accepted membership from an unproven host")
	}
}

func TestJoin_HostWithoutCAKeyRefuses(t *testing.T) {
	g := peertest.NewGroup(t, "holder", "member")
	code, reg := openPairing(t, g[1])
	j := peertest.Outsider(t, "joiner")

	_, err := peerapi.Join(ctx(t), j.Trust, g[1].Addr, "joiner", code)
	wantForbidden(t, err, "not a CA holder")
	if j.Trust.IsMember() || len(reg.All()) != 0 {
		t.Fatal("state changed")
	}
}

func TestJoin_BadNameRejected(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	code, _ := openPairing(t, h)
	j := peertest.Outsider(t, "joiner")
	_, err := peerapi.Join(ctx(t), j.Trust, h.Addr, "bad name!", code)
	if e := asPeerError(t, err); e.Status != http.StatusBadRequest {
		t.Fatalf("got %+v", e)
	}
	// A rejected request does not cost an attempt.
	if _, err := peerapi.Join(ctx(t), j.Trust, h.Addr, "joiner", code); err != nil {
		t.Fatal(err)
	}
}

func TestPromote_ThenPromotedCanAdmit(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta")
	a, b := g[0], g[1]

	if err := peerapi.Promote(ctx(t), a.Trust, peerOf(b)); err != nil {
		t.Fatal(err)
	}
	if !b.Trust.IsCAHolder() {
		t.Fatal("beta is not a CA holder after promote")
	}

	code, _ := openPairing(t, b)
	c := peertest.Outsider(t, "gamma")
	if _, err := peerapi.Join(ctx(t), c.Trust, b.Addr, "gamma", code); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Client(a).Info(ctx(t)); err != nil {
		t.Fatalf("gamma -> alpha: %v", err)
	}
	if _, err := a.Client(c).Info(ctx(t)); err != nil {
		t.Fatalf("alpha -> gamma: %v", err)
	}
}

func TestPromote_Refusals(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta", "gamma")
	a, b, c := g[0], g[1], g[2]
	out := peertest.Outsider(t, "mallory")

	// A non-holder has nothing to send.
	if err := peerapi.Promote(ctx(t), b.Trust, peerOf(c)); !errors.Is(err, trust.ErrNotCAHolder) {
		t.Fatalf("non-holder promote: %v", err)
	}
	// The key only travels over member mTLS.
	if err := peerapi.Promote(ctx(t), a.Trust, peerOf(out)); err == nil {
		t.Fatal("promoted an outsider")
	}
	if out.Trust.IsCAHolder() || out.Trust.IsMember() {
		t.Fatal("outsider changed state")
	}
	// The key goes only to the machine with the expected fingerprint.
	wrong := peerOf(b)
	wrong.Fingerprint = c.Trust.Fingerprint()
	if err := peerapi.Promote(ctx(t), a.Trust, wrong); err == nil {
		t.Fatal("promote ignored the fingerprint")
	}
	if b.Trust.IsCAHolder() {
		t.Fatal("beta received the key despite the fingerprint mismatch")
	}
	// The receiver rejects a key that is not the group CA key.
	_, bogus, _ := ed25519.GenerateKey(nil)
	err := a.Client(b).Do(ctx(t), http.MethodPost, "/v1/trust/promote", map[string]any{"ca_key": []byte(bogus)}, nil)
	if e := asPeerError(t, err); e.Status != http.StatusBadRequest {
		t.Fatalf("bogus key: %+v", e)
	}
	if b.Trust.IsCAHolder() {
		t.Fatal("bogus key accepted")
	}
}

func TestRevoke_GossipLocksOut(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta", "gamma")
	a, b, c := g[0], g[1], g[2]
	gone := peertest.Outsider(t, "gone")
	gone.Close()

	rl, err := a.Trust.Revoke(c.Trust.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	peerapi.Gossip(ctx(t), a.Trust, []peers.Peer{peerOf(gone), peerOf(b), peerOf(c), peerOf(a)})
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("gossip took %v", d)
	}
	if got := b.Trust.Revocations(); got.Version != rl.Version {
		t.Fatalf("beta has version %d, want %d", got.Version, rl.Version)
	}

	// beta rejects gamma as a client, and as a server.
	_, err = c.Client(b).Info(ctx(t))
	if e := asPeerError(t, err); e.Code != peerapi.CodeRevoked {
		t.Fatalf("gamma -> beta: %+v", e)
	}
	if _, err := b.Client(c).Info(ctx(t)); err == nil {
		t.Fatal("beta accepted revoked gamma as a server")
	}

	// gamma cannot readmit itself: it never had the CA key.
	if _, err := c.Trust.SignJoiner(c.Trust.Identity().Key.Public().(ed25519.PublicKey), "gamma"); !errors.Is(err, trust.ErrNotCAHolder) {
		t.Fatalf("gamma signed itself: %v", err)
	}
	// Nor can it pair again with the same key.
	code, reg := openPairing(t, a)
	_, err = peerapi.Join(ctx(t), c.Trust, a.Addr, "gamma", code)
	if e := asPeerError(t, err); e.Status != http.StatusForbidden || e.Code != peerapi.CodeRevoked {
		t.Fatalf("revoked rejoin: %+v", e)
	}
	if len(reg.All()) != 0 {
		t.Fatalf("registry: %+v", reg.All())
	}
	if _, err := c.Client(b).Info(ctx(t)); err == nil {
		t.Fatal("gamma got back in")
	}
}

func TestSyncRevocations_PullsNewerIgnoresStale(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta", "gamma")
	a, b, c := g[0], g[1], g[2]
	v1 := a.Trust.Revocations()
	v2, err := a.Trust.Revoke(c.Trust.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}

	if res, err := peerapi.SyncRevocations(ctx(t), b.Trust, b.Client(a)); err != nil || res != trust.RevocationsAdopted {
		t.Fatalf("sync: %v %v", res, err)
	}
	if got := b.Trust.Revocations(); got.Version != v2.Version {
		t.Fatalf("beta version %d after sync", got.Version)
	}
	// Syncing with a peer at the same version changes nothing.
	if res, err := peerapi.SyncRevocations(ctx(t), b.Trust, b.Client(a)); err != nil || res != trust.RevocationsUnchanged {
		t.Fatalf("second sync: %v %v", res, err)
	}

	// A stale push is a no-op, not an error.
	applied, err := a.Client(b).PushRevocations(ctx(t), v1)
	if err != nil || applied {
		t.Fatalf("stale push: applied=%v err=%v", applied, err)
	}
	if b.Trust.Revocations().Version != v2.Version {
		t.Fatal("stale push rolled back the list")
	}
	// A forged list is refused.
	forged := v2
	forged.Version = 9
	_, err = a.Client(b).PushRevocations(ctx(t), forged)
	if e := asPeerError(t, err); e.Status != http.StatusBadRequest {
		t.Fatalf("forged push: %+v", e)
	}
	got, err := b.Client(a).Revocations(ctx(t))
	if err != nil || got.Version != v2.Version || len(got.Fingerprints) != 1 {
		t.Fatalf("GET revocations: %+v %v", got, err)
	}
}

func TestPairingAndPromote_AuditedWithoutSecrets(t *testing.T) {
	g := peertest.NewGroup(t, "holder", "member")
	h, m := g[0], g[1]
	logPath := filepath.Join(t.TempDir(), "audit.log")
	l, err := audit.Open(logPath, 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	h.Server.Audit = l
	m.Server.Audit = l
	code, _ := openPairing(t, h)
	j := peertest.Outsider(t, "joiner")
	bad := wrongCode(code)

	if _, err := peerapi.Join(ctx(t), j.Trust, h.Addr, "joiner", bad); err == nil {
		t.Fatal("wrong code accepted")
	}
	if _, err := peerapi.Join(ctx(t), j.Trust, h.Addr, "joiner", code); err != nil {
		t.Fatal(err)
	}
	if err := peerapi.Promote(ctx(t), h.Trust, peerOf(m)); err != nil {
		t.Fatal(err)
	}

	evs, err := l.Read(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	type key struct{ action, result string }
	seen := map[key]audit.Event{}
	for _, e := range evs {
		seen[key{e.Action, e.Result}] = e
	}
	jfp := j.Trust.Fingerprint()
	for _, k := range []key{
		{"POST /v1/pair/start", "200"},
		{"POST /v1/pair/finish", "403"},
		{"POST /v1/pair/finish", "200"},
	} {
		e, ok := seen[k]
		if !ok {
			t.Fatalf("no %v event in %+v", k, evs)
		}
		if e.Peer != "joiner" || e.PeerFP != jfp {
			t.Errorf("%v: peer %q fp %q", k, e.Peer, e.PeerFP)
		}
	}
	if e := seen[key{"POST /v1/pair/start", "200"}]; e.Args["name"] != "joiner" || e.Args["msg_a"] != "[redacted]" {
		t.Errorf("start args: %+v", e.Args)
	}
	if e := seen[key{"POST /v1/pair/finish", "403"}]; e.Args["joiner_confirm"] != "[redacted]" || e.Args["error"] == nil {
		t.Errorf("failed finish args: %+v", e.Args)
	}
	pe, ok := seen[key{"POST /v1/trust/promote", "200"}]
	if !ok || pe.Peer != "holder" || pe.PeerFP != h.Trust.Fingerprint() || pe.Args["ca_key"] != "[redacted]" {
		t.Errorf("promote event: %+v (found %v)", pe, ok)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	caKey, err := h.Trust.CAKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{code, bad, base64.StdEncoding.EncodeToString(caKey), base64.StdEncoding.EncodeToString(caKey.Seed())} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("audit log contains a secret %q", secret)
		}
	}
}

// promoteTo makes "to" a second CA holder.
func promoteTo(t *testing.T, from, to *peertest.Node) {
	t.Helper()
	if err := peerapi.Promote(ctx(t), from.Trust, peerOf(to)); err != nil {
		t.Fatal(err)
	}
}

func fps(rl trust.RevocationList) string { return strings.Join(rl.Fingerprints, ",") }

// A holder syncing with a peer at a LOWER version that carries a fingerprint
// the holder lacks still pulls it, merges both and pushes the union back.
func TestSyncRevocations_HolderDetectsDivergence(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta")
	a, b := g[0], g[1]
	promoteTo(t, a, b)
	if _, err := a.Trust.Revoke("aaaa"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Trust.Revoke("cccc"); err != nil { // alpha v3
		t.Fatal(err)
	}
	if _, err := b.Trust.Revoke("bbbb"); err != nil { // beta v2, diverged
		t.Fatal(err)
	}

	res, err := peerapi.SyncRevocations(ctx(t), a.Trust, a.Client(b))
	if err != nil || res != trust.RevocationsMerged {
		t.Fatalf("sync: %v %v", res, err)
	}
	for _, n := range []*peertest.Node{a, b} {
		if r := n.Trust.Revocations(); r.Version != 4 || fps(r) != "aaaa,bbbb,cccc" {
			t.Fatalf("%s list %+v", n.Name, r)
		}
	}
}

// Two holders that each revoked a machine while apart sit at the same version
// with different contents; the digest in Info exposes it and one sync leaves
// both on the union at max+1.
func TestSyncRevocations_SameVersionDivergence(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta")
	a, b := g[0], g[1]
	promoteTo(t, a, b)
	if _, err := a.Trust.Revoke("aaaa"); err != nil { // alpha v2 {aaaa}
		t.Fatal(err)
	}
	if _, err := b.Trust.Revoke("bbbb"); err != nil { // beta v2 {bbbb}
		t.Fatal(err)
	}
	info, err := a.Client(b).Info(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.RevocationDigest != b.Trust.Revocations().Digest() || info.RevocationDigest == a.Trust.Revocations().Digest() {
		t.Fatalf("digest %q", info.RevocationDigest)
	}

	res, err := peerapi.SyncRevocations(ctx(t), a.Trust, a.Client(b))
	if err != nil || res != trust.RevocationsMerged {
		t.Fatalf("sync: %v %v", res, err)
	}
	for _, n := range []*peertest.Node{a, b} {
		if r := n.Trust.Revocations(); r.Version != 3 || fps(r) != "aaaa,bbbb" {
			t.Fatalf("%s list %+v", n.Name, r)
		}
	}
	if res, err := peerapi.SyncRevocations(ctx(t), a.Trust, a.Client(b)); err != nil || res != trust.RevocationsUnchanged {
		t.Fatalf("converged sync: %v %v", res, err)
	}
}

// A non-holder holding a revocation its holder lacks passes it on during
// sync; the holder merges, and the same SyncRevocations call adopts the merge.
func TestSyncRevocations_NonHolderPassesOnMissingFingerprint(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta", "gamma")
	a, b, c := g[0], g[1], g[2]
	promoteTo(t, a, b)
	bv2, err := b.Trust.Revoke("bbbb") // beta's fork reaches gamma only
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Trust.ApplyRevocations(bv2); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Trust.Revoke("aaaa"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Trust.Revoke("cccc"); err != nil { // alpha v3 {aaaa,cccc}
		t.Fatal(err)
	}

	res, err := peerapi.SyncRevocations(ctx(t), c.Trust, c.Client(a))
	if err != nil || res != trust.RevocationsAdopted {
		t.Fatalf("sync: %v %v", res, err)
	}
	for _, n := range []*peertest.Node{a, c} {
		if r := n.Trust.Revocations(); r.Version != 4 || fps(r) != "aaaa,bbbb,cccc" {
			t.Fatalf("%s list %+v", n.Name, r)
		}
	}
}

// A non-holder never adopts a newer list that drops one of its revocations.
// Syncing with another non-holder (nobody can merge) leaves both lists as
// they were and reports the divergence.
func TestSyncRevocations_NonHolderIgnoresNonSuperset(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta", "gamma", "delta")
	a, b, c, d := g[0], g[1], g[2], g[3]
	promoteTo(t, a, b)
	av2, err := a.Trust.Revoke("aaaa")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Trust.ApplyRevocations(av2); err != nil { // gamma v2 {aaaa}
		t.Fatal(err)
	}
	// beta never saw alpha's v2 and moves ahead on its own fork; delta follows it.
	if _, err := b.Trust.Revoke("bbbb"); err != nil {
		t.Fatal(err)
	}
	bv3, err := b.Trust.Revoke("dddd") // beta v3 {bbbb,dddd}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Trust.ApplyRevocations(bv3); err != nil {
		t.Fatal(err)
	}

	res, err := peerapi.SyncRevocations(ctx(t), c.Trust, c.Client(d))
	if err != nil || res != trust.RevocationsDiverged {
		t.Fatalf("sync: %v %v", res, err)
	}
	if r := c.Trust.Revocations(); r.Version != 2 || fps(r) != "aaaa" {
		t.Fatalf("gamma list %+v", r)
	}
	if r := d.Trust.Revocations(); r.Version != 3 || fps(r) != "bbbb,dddd" {
		t.Fatalf("delta list %+v", r)
	}
}

// A holder that merges a pushed list gossips the union to the peers it knows.
func TestPushRevocations_HolderMergesAndGossips(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta", "gamma")
	a, b, c := g[0], g[1], g[2]
	promoteTo(t, a, b)
	reg, err := peers.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(peerOf(c)); err != nil {
		t.Fatal(err)
	}
	b.Server.Peers = reg
	av2, _ := a.Trust.Revoke("aaaa")
	if _, err := b.Trust.Revoke("bbbb"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Trust.ApplyRevocations(av2); err != nil { // gamma follows alpha's fork
		t.Fatal(err)
	}

	applied, err := a.Client(b).PushRevocations(ctx(t), av2)
	if err != nil || !applied {
		t.Fatalf("push: %v %v", applied, err)
	}
	if r := b.Trust.Revocations(); r.Version != 3 || fps(r) != "aaaa,bbbb" {
		t.Fatalf("beta list %+v", r)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		r := c.Trust.Revocations()
		if r.Version == 3 && fps(r) == "aaaa,bbbb" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("gamma never received the merged list: %+v", r)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Sanity check for the test helper: the relay really presents its own key.
func TestRelayHelperUsesOwnKey(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	relay := startRelay(t, h)
	conn, err := tls.Dial("tcp", relay, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	pub := conn.ConnectionState().PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	if identity.Fingerprint(pub) == h.Trust.Fingerprint() {
		t.Fatal("relay presents the host's key")
	}
}

// The joiner's listen port reaches the host's OnPaired with the IP the
// joiner connected from; without a port OnPaired is not called.
func TestJoinAt_ReportsListenAddress(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	var mu sync.Mutex
	var got []string
	h.Server.OnPaired = func(name, fp, addr string) { mu.Lock(); got = append(got, name+" "+fp+" "+addr); mu.Unlock() }
	code, _ := openPairing(t, h)
	j := peertest.Outsider(t, "joiner")
	if _, err := peerapi.JoinAt(ctx(t), j.Trust, h.Addr, "joiner", code, 4242); err != nil {
		t.Fatal(err)
	}
	want := "joiner " + j.Trust.Fingerprint() + " 127.0.0.1:4242"
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != want {
		t.Fatalf("OnPaired calls %q, want %q", got, want)
	}
	mu.Unlock()
	code, _ = openPairing(t, h)
	k := peertest.Outsider(t, "other")
	if _, err := peerapi.Join(ctx(t), k.Trust, h.Addr, "other", code); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(got) != 1 {
		t.Fatalf("OnPaired called without a port: %q", got)
	}
}

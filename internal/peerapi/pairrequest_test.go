package peerapi_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/peers"
)

// joinResult is what a RequestJoin running in the background ended with.
type joinResult struct {
	host peers.Peer
	err  error
}

// asking is a join request in flight; the test answers its confirmation.
type asking struct {
	pending  chan peerapi.PairPending
	approved chan struct{}
	answer   chan bool
	done     chan joinResult
	cancel   context.CancelFunc
}

// ask starts j's join request to h in the background.
func ask(t *testing.T, j, h *peertest.Node, listenPort int) *asking {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	a := &asking{pending: make(chan peerapi.PairPending, 1), approved: make(chan struct{}, 1), answer: make(chan bool, 1),
		done: make(chan joinResult, 1), cancel: cancel}
	hooks := peerapi.JoinHooks{
		Code:     func(p peerapi.PairPending) { a.pending <- p },
		Approved: func() { a.approved <- struct{}{} },
		Confirm: func(ctx context.Context) (bool, error) {
			select {
			case ok := <-a.answer:
				return ok, nil
			case <-ctx.Done():
				return false, ctx.Err()
			}
		},
	}
	go func() {
		host, err := peerapi.RequestJoin(c, j.Trust, h.Addr, h.Trust.Fingerprint(), j.Name, listenPort, hooks)
		a.done <- joinResult{host, err}
	}()
	return a
}

// waiting returns the code event, failing if the request ended.
func (a *asking) waiting(t *testing.T) peerapi.PairPending {
	t.Helper()
	select {
	case p := <-a.pending:
		return p
	case r := <-a.done:
		t.Fatalf("request ended before it was waiting: %+v", r)
	case <-time.After(10 * time.Second):
		t.Fatal("no answer from the host")
	}
	return peerapi.PairPending{}
}

// isApproved waits for the joiner to be asked to confirm.
func (a *asking) isApproved(t *testing.T) {
	t.Helper()
	select {
	case <-a.approved:
	case r := <-a.done:
		t.Fatalf("request ended before approval: %+v", r)
	case <-time.After(10 * time.Second):
		t.Fatal("joiner was never asked to confirm")
	}
}

func (a *asking) result(t *testing.T) joinResult {
	t.Helper()
	select {
	case r := <-a.done:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("join request did not end")
	}
	return joinResult{}
}

// withRegistry gives n a peer registry.
func withRegistry(t *testing.T, n *peertest.Node) *peers.Registry {
	t.Helper()
	reg, err := peers.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n.Server.Peers = reg
	return reg
}

func allow(t *testing.T, h *peertest.Node, key, code string) (peerapi.PairDecision, error) {
	t.Helper()
	return h.Server.DecidePairRequest(key, code, pairing.Allowed)
}

func argsText(m map[string]any) string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+fmt.Sprint(v))
	}
	return strings.Join(out, " ")
}

// Allow on the host only approves: nothing is signed or registered until the
// joiner's user confirms on the same stream.
func TestPairRequest_AllowThenConfirmAdmits(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	reg := withRegistry(t, h)
	var mu sync.Mutex
	var paired []string
	h.Server.OnPaired = func(name, fp, addr string) { mu.Lock(); paired = append(paired, name+" "+fp+" "+addr); mu.Unlock() }
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	h.Server.Audit = l
	j := peertest.Outsider(t, "joiner")

	a := ask(t, j, h, 4242)
	p := a.waiting(t)
	list := h.Server.PairRequests.List()
	if len(list) != 1 {
		t.Fatalf("pending = %+v", list)
	}
	r := list[0]
	if r.ID != p.ID || r.Code != p.Code || r.Name != "joiner" || r.Fingerprint != j.Trust.Fingerprint() || r.IP != "127.0.0.1" || r.State != pairing.StateWaiting {
		t.Fatalf("host sees %+v, joiner sees %+v", r, p)
	}
	if _, err := allow(t, h, "joiner", "000 000"); !errors.Is(err, peerapi.ErrWrongCode) && p.Code != "000 000" {
		t.Fatalf("allow with another code: %v", err)
	}
	d, err := allow(t, h, "joiner", strings.ReplaceAll(p.Code, " ", ""))
	if err != nil || d.Request.State != pairing.StateApproved {
		t.Fatalf("allow = %+v %v", d, err)
	}
	a.isApproved(t)
	if j.Trust.IsMember() || len(reg.All()) != 0 {
		t.Fatal("membership issued before the joiner confirmed")
	}
	if l := h.Server.PairRequests.List(); len(l) != 1 || l[0].State != pairing.StateApproved {
		t.Fatalf("after allow: %+v", l)
	}
	if _, err := allow(t, h, p.ID, p.Code); !errors.Is(err, pairing.ErrNotWaiting) {
		t.Fatalf("second allow: %v", err)
	}
	a.answer <- true
	res := a.result(t)
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.host.Name != "holder" || res.host.Fingerprint != h.Trust.Fingerprint() || res.host.Addr != h.Addr {
		t.Errorf("host = %+v", res.host)
	}
	if !j.Trust.IsMember() || j.Trust.IsCAHolder() || !j.Trust.CACert().Equal(h.Trust.CACert()) {
		t.Fatal("joiner did not get the host's group")
	}
	if _, err := j.Client(h).Info(ctx(t)); err != nil {
		t.Fatalf("joiner -> holder: %v", err)
	}
	if _, err := h.Client(j).Info(ctx(t)); err != nil {
		t.Fatalf("holder -> joiner: %v", err)
	}
	if q, err := reg.Resolve("joiner"); err != nil || q.Fingerprint != j.Trust.Fingerprint() {
		t.Fatalf("registry: %+v %v", q, err)
	}
	mu.Lock()
	if want := "joiner " + j.Trust.Fingerprint() + " 127.0.0.1:4242"; len(paired) != 1 || paired[0] != want {
		t.Errorf("OnPaired = %q, want %q", paired, want)
	}
	mu.Unlock()
	if len(h.Server.PairRequests.List()) != 0 {
		t.Fatal("request still pending")
	}

	evs, err := l.Read(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var waiting, ended bool
	for _, e := range evs {
		if e.Action != "POST /v1/pair/request" || e.Peer != "joiner" || e.PeerFP != j.Trust.Fingerprint() {
			continue
		}
		if strings.Contains(argsText(e.Args), p.Code) || e.Args["code"] != nil || e.Args["commit"] != nil || e.Args["nonce"] != nil {
			t.Errorf("audit holds the code or nonces: %+v", e.Args)
		}
		switch e.Result {
		case "waiting":
			waiting = e.Args["id"] == p.ID && e.Args["name"] == "joiner"
		case "200":
			ended = e.Args["outcome"] == "allowed" && e.Args["approved"] == true
		}
	}
	if !waiting || !ended {
		t.Fatalf("audit waiting=%v ended=%v in %+v", waiting, ended, evs)
	}
}

func TestPairRequest_DeclineAfterAllowRegistersNothing(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	reg := withRegistry(t, h)
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, h, 0)
	p := a.waiting(t)
	if _, err := allow(t, h, p.ID, p.Code); err != nil {
		t.Fatal(err)
	}
	a.isApproved(t)
	a.answer <- false
	if res := a.result(t); !errors.Is(res.err, peerapi.ErrJoinDeclined) {
		t.Fatalf("result %+v", res)
	}
	if j.Trust.IsMember() || len(reg.All()) != 0 || len(h.Server.PairRequests.List()) != 0 {
		t.Fatal("declined join left something behind")
	}
}

func TestPairRequest_Deny(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	reg := withRegistry(t, h)
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, h, 0)
	p := a.waiting(t)
	if _, err := h.Server.DecidePairRequest(p.ID, "", pairing.Denied); err != nil {
		t.Fatal(err)
	}
	if res := a.result(t); !errors.Is(res.err, peerapi.ErrJoinDenied) {
		t.Fatalf("result %+v", res)
	}
	if j.Trust.IsMember() || len(reg.All()) != 0 {
		t.Fatal("denied joiner got in")
	}
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// The 10 minutes cover the joiner's confirmation too.
func TestPairRequest_ExpiresWhileWaitingForConfirm(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	reg := withRegistry(t, h)
	clk := &fakeClock{t: time.Now()}
	h.Server.PairRequests = pairing.NewRequests(clk.now)
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, h, 0)
	p := a.waiting(t)
	if !p.Expires.Equal(clk.now().Add(pairing.RequestTTL)) {
		t.Errorf("expires %v", p.Expires)
	}
	if _, err := allow(t, h, p.ID, p.Code); err != nil {
		t.Fatal(err)
	}
	a.isApproved(t)
	clk.add(pairing.RequestTTL + time.Second)
	if l := h.Server.PairRequests.List(); len(l) != 0 {
		t.Fatalf("expired request listed: %+v", l)
	}
	if res := a.result(t); !errors.Is(res.err, peerapi.ErrJoinExpired) {
		t.Fatalf("result %+v", res)
	}
	if j.Trust.IsMember() || len(reg.All()) != 0 {
		t.Fatal("expired joiner got in")
	}
}

func TestPairRequest_SameJoinerReplaces(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	first := ask(t, j, h, 0)
	p1 := first.waiting(t)
	second := ask(t, j, h, 0)
	p2 := second.waiting(t)
	if res := first.result(t); !errors.Is(res.err, peerapi.ErrJoinReplaced) {
		t.Fatalf("first result %+v", res)
	}
	if p1.ID == p2.ID {
		t.Fatal("same request twice")
	}
	if l := h.Server.PairRequests.List(); len(l) != 1 || l[0].ID != p2.ID {
		t.Fatalf("pending = %+v", l)
	}
	// Allow by name after the first was withdrawn binds to the second's code.
	if _, err := allow(t, h, "joiner", p1.Code); p1.Code != p2.Code && !errors.Is(err, peerapi.ErrWrongCode) {
		t.Fatalf("allow with the withdrawn request's code: %v", err)
	}
	second.cancel()
}

// Allow by name after the joiner withdrew finds nothing.
func TestPairRequest_AllowAfterWithdraw(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, h, 0)
	p := a.waiting(t)
	a.cancel()
	a.result(t)
	for deadline := time.Now().Add(5 * time.Second); len(h.Server.PairRequests.List()) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("host still lists the withdrawn request")
		}
	}
	if _, err := allow(t, h, "joiner", p.Code); !errors.Is(err, pairing.ErrUnknownRequest) {
		t.Fatalf("allow after withdraw: %v", err)
	}
}

func TestPairRequest_CapPerAddress(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	for i := 0; i < pairing.MaxRequestsPerIP; i++ {
		ask(t, peertest.Outsider(t, "pc"+string(rune('a'+i))), h, 0).waiting(t)
	}
	j := peertest.Outsider(t, "third")
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "third", 0, peerapi.JoinHooks{})
	wantPeerError(t, err, http.StatusTooManyRequests, peerapi.CodeTooManyRequests, nil)
}

func TestPairRequest_AlreadyMember(t *testing.T) {
	g := peertest.NewGroup(t, "holder", "member")
	_, err := peerapi.RequestJoin(ctx(t), g[1].Trust, g[0].Addr, g[0].Trust.Fingerprint(), "member", 0, peerapi.JoinHooks{})
	wantPeerError(t, err, http.StatusConflict, peerapi.CodeAlreadyMember, nil)
	if len(g[0].Server.PairRequests.List()) != 0 {
		t.Fatal("member's request was queued")
	}
}

// A member without the CA key refuses join requests up front, naming the PC
// that can let others in.
func TestPairRequest_NotCAHolderRefusesUpFront(t *testing.T) {
	g := peertest.NewGroup(t, "holder", "member")
	m := g[1]
	m.Server.CAHolderName = func() string { return "holder" }
	j := peertest.Outsider(t, "joiner")
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, m.Addr, m.Trust.Fingerprint(), "joiner", 0, peerapi.JoinHooks{})
	wantPeerError(t, err, http.StatusConflict, peerapi.CodeNotCAHolder, nil)
	if e := asPeerError(t, err); e.CAHolder != "holder" || !strings.Contains(e.Message, "holder") {
		t.Fatalf("error %+v", e)
	}
	if len(m.Server.PairRequests.List()) != 0 {
		t.Fatal("request queued on a member")
	}
}

// A PC in no group creates its group only when a joiner confirms; two
// confirms at once give one group for both.
func TestPairRequest_GrouplessHostCreatesGroupAtConfirm(t *testing.T) {
	h := peertest.Outsider(t, "desk")
	withRegistry(t, h)
	created := make(chan struct{}, 4)
	h.Server.OnGroupCreated = func() { created <- struct{}{} }
	j1, j2 := peertest.Outsider(t, "lap1"), peertest.Outsider(t, "lap2")
	a1, a2 := ask(t, j1, h, 0), ask(t, j2, h, 0)
	p1, p2 := a1.waiting(t), a2.waiting(t)
	for _, p := range []peerapi.PairPending{p1, p2} {
		if _, err := allow(t, h, p.ID, p.Code); err != nil {
			t.Fatal(err)
		}
	}
	a1.isApproved(t)
	a2.isApproved(t)
	if h.Trust.IsMember() {
		t.Fatal("Allow created the group before any joiner confirmed")
	}
	a1.answer <- true
	a2.answer <- true
	for _, a := range []*asking{a1, a2} {
		if res := a.result(t); res.err != nil {
			t.Fatal(res.err)
		}
	}
	if !h.Trust.IsCAHolder() || !j1.Trust.CACert().Equal(h.Trust.CACert()) || !j2.Trust.CACert().Equal(h.Trust.CACert()) {
		t.Fatal("joiners are not in the host's one group")
	}
	if cn := h.Trust.CACert().Subject.CommonName; cn != "desk" {
		t.Errorf("group name %q", cn)
	}
	if len(created) != 1 {
		t.Fatalf("OnGroupCreated called %d times", len(created))
	}
}

// Declining leaves a PC in no group as it was.
func TestPairRequest_GrouplessHostDeclineChangesNothing(t *testing.T) {
	h := peertest.Outsider(t, "desk")
	reg := withRegistry(t, h)
	j := peertest.Outsider(t, "lap")
	a := ask(t, j, h, 0)
	p := a.waiting(t)
	if _, err := allow(t, h, p.ID, p.Code); err != nil {
		t.Fatal(err)
	}
	a.isApproved(t)
	a.answer <- false
	if res := a.result(t); !errors.Is(res.err, peerapi.ErrJoinDeclined) {
		t.Fatalf("result %+v", res)
	}
	if h.Trust.IsMember() || j.Trust.IsMember() || len(reg.All()) != 0 {
		t.Fatal("a declined join changed something")
	}
}

// dropAfterNonce starts a join request from j to h, reads the host's nonce
// and goes away without revealing its own (as a relay trying codes does).
func dropAfterNonce(t *testing.T, j, h *peertest.Node) {
	t.Helper()
	c := j.RawClient(h)
	pr, pw := io.Pipe()
	go func() {
		_ = json.NewEncoder(pw).Encode(map[string]any{"name": "joiner", "commit": pairing.Commit(pairing.NewNonce())})
	}()
	req, _ := http.NewRequestWithContext(ctx(t), http.MethodPost, c.Base+"/v1/pair/request", pr)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var ev map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&ev); err != nil || ev["phase"] != "nonce" {
		t.Fatalf("first event %v %v", ev, err)
	}
	resp.Body.Close()
	pw.Close()
}

// Streams dropped after the host's nonce pause join requests and are
// audited as a possible relay.
func TestPairRequest_PausedAfterAbandonedStreams(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	h.Server.Audit = l
	j := peertest.Outsider(t, "joiner")
	for i := 0; i < pairing.MaxAbandoned; i++ {
		dropAfterNonce(t, j, h)
	}
	for deadline := time.Now().Add(5 * time.Second); h.Server.PairRequests.PausedUntil().IsZero(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("join requests not paused")
		}
	}
	_, err = peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "joiner", 0, peerapi.JoinHooks{})
	wantPeerError(t, err, http.StatusServiceUnavailable, peerapi.CodeJoinPaused, nil)
	evs, _ := l.Read(time.Time{})
	found := false
	for _, e := range evs {
		if e.Result == "paused" && strings.Contains(fmt.Sprint(e.Args["warning"]), "possible relay") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no possible-relay audit entry in %+v", evs)
	}
}

// The joiner gives up when the host sends no code soon after the reveal.
func TestPairRequest_JoinerWaitsBrieflyForCode(t *testing.T) {
	defer peerapi.SetCodeWait(200 * time.Millisecond)()
	silent := func(_ string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/pair/request" {
				next.ServeHTTP(w, r)
				return
			}
			dec := json.NewDecoder(r.Body)
			var m map[string]any
			if dec.Decode(&m) != nil {
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"phase": "nonce", "nonce": pairing.NewNonce()})
			http.NewResponseController(w).Flush()
			_ = dec.Decode(&m)
			<-r.Context().Done()
		})
	}
	h := peertest.NewGroupWith(t, silent, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "joiner", 0, peerapi.JoinHooks{})
	if !errors.Is(err, peerapi.ErrNoCode) {
		t.Fatalf("err %v", err)
	}
}

func TestPairRequest_RateLimitedPerAddress(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	c := j.RawClient(h)
	for i := 0; i < pairing.RequestsPerMinute; i++ {
		err := c.Do(ctx(t), http.MethodPost, "/v1/pair/request", map[string]string{"name": "-bad"}, nil)
		wantPeerError(t, err, http.StatusBadRequest, peerapi.CodeBadRequest, nil)
	}
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "joiner", 0, peerapi.JoinHooks{})
	wantPeerError(t, err, http.StatusTooManyRequests, peerapi.CodeRateLimited, nil)
}

func TestPairRequest_LANOnly(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	var seen []string
	h.Server.SourceAllowed = func(ip net.IP) bool { seen = append(seen, ip.String()); return false }
	j := peertest.Outsider(t, "joiner")
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "joiner", 0, peerapi.JoinHooks{})
	wantPeerError(t, err, http.StatusForbidden, peerapi.CodeForbidden, nil)
	if len(seen) != 1 || seen[0] != "127.0.0.1" {
		t.Fatalf("source check saw %v", seen)
	}
	if len(h.Server.PairRequests.List()) != 0 {
		t.Fatal("non-LAN request queued")
	}
}

// The joiner pins the host's fingerprint from discovery: a machine in the
// middle (its own key) is refused before anything is sent.
func TestPairRequest_PinsHost(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	relay := startRelay(t, h)
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, relay, h.Trust.Fingerprint(), "joiner", 0, peerapi.JoinHooks{})
	if !errors.Is(err, peerapi.ErrWrongMachine) {
		t.Fatalf("relay: %v", err)
	}
	if len(h.Server.PairRequests.List()) != 0 {
		t.Fatal("relayed request queued")
	}
}

// A host whose code differs from the joiner's (as a relay's would) makes the
// joiner give up before showing anything.
func TestPairRequest_CodeMismatchAborts(t *testing.T) {
	fake := func(_ string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/pair/request" {
				next.ServeHTTP(w, r)
				return
			}
			dec := json.NewDecoder(r.Body)
			var hello map[string]any
			if dec.Decode(&hello) != nil {
				return
			}
			w.WriteHeader(http.StatusOK)
			enc := json.NewEncoder(w)
			_ = enc.Encode(map[string]any{"phase": "nonce", "nonce": pairing.NewNonce()})
			http.NewResponseController(w).Flush()
			var reveal map[string]any
			if dec.Decode(&reveal) != nil {
				return
			}
			_ = enc.Encode(map[string]any{"phase": "code", "id": "x", "code": "not a code"})
			http.NewResponseController(w).Flush()
			<-r.Context().Done()
		})
	}
	h := peertest.NewGroupWith(t, fake, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	shown := false
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "joiner", 0,
		peerapi.JoinHooks{Code: func(peerapi.PairPending) { shown = true }})
	if !errors.Is(err, peerapi.ErrCodeMismatch) || shown {
		t.Fatalf("err %v, code shown %v", err, shown)
	}
}

// An "allowed" event whose host certificate is for another key than the one
// on the connection is refused.
func TestAcceptPairEvent_HostCertForAnotherKey(t *testing.T) {
	g := peertest.NewGroup(t, "holder", "other")
	h, other := g[0], g[1]
	j := peertest.Outsider(t, "joiner")
	cert, err := h.Trust.SignJoiner(j.Trust.Identity().Key.Public().(ed25519.PublicKey), "joiner")
	if err != nil {
		t.Fatal(err)
	}
	ca, rl := h.Trust.CACert(), h.Trust.Revocations()
	tlsHost := h.Trust.Identity().Cert
	_, err = peerapi.AcceptPairEvent(j.Trust, cert.Raw, ca.Raw, other.Trust.Identity().Cert.Raw, rl, tlsHost, h.Addr, h.Trust.Fingerprint())
	if err == nil || !strings.Contains(err.Error(), "another key") || j.Trust.IsMember() {
		t.Fatalf("host cert for another key: %v", err)
	}
	// The host's own member certificate is accepted.
	if _, err := peerapi.AcceptPairEvent(j.Trust, cert.Raw, ca.Raw, tlsHost.Raw, rl, tlsHost, h.Addr, h.Trust.Fingerprint()); err != nil || !j.Trust.IsMember() {
		t.Fatalf("own cert: %v", err)
	}
}

// Cancelling the joiner's request removes it from the host.
func TestPairRequest_JoinerCancels(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, h, 0)
	p := a.waiting(t)
	a.cancel()
	if res := a.result(t); !errors.Is(res.err, context.Canceled) {
		t.Fatalf("result %+v", res)
	}
	for deadline := time.Now().Add(5 * time.Second); len(h.Server.PairRequests.List()) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("host still lists the cancelled request")
		}
	}
	if _, err := allow(t, h, p.ID, p.Code); !errors.Is(err, pairing.ErrUnknownRequest) {
		t.Fatalf("allow after cancel: %v", err)
	}
}

// Shutting the host down ends waiting requests with shutting_down.
func TestPairRequest_EndStreams(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, h, 0)
	a.waiting(t)
	h.Server.EndStreams()
	res := a.result(t)
	wantPeerError(t, res.err, http.StatusServiceUnavailable, peerapi.CodeShuttingDown, nil)
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "joiner", 0, peerapi.JoinHooks{})
	wantPeerError(t, err, http.StatusServiceUnavailable, peerapi.CodeShuttingDown, nil)
}

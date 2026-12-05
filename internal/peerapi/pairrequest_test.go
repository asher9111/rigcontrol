package peerapi_test

import (
	"context"
	"errors"
	"fmt"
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
	"rigcontrol/internal/trust"
)

// joinResult is what a RequestJoin running in the background ended with.
type joinResult struct {
	host peers.Peer
	err  error
}

// asking is a join request in flight.
type asking struct {
	pending chan peerapi.PairPending
	done    chan joinResult
	cancel  context.CancelFunc
}

// ask starts j's join request to h in the background.
func ask(t *testing.T, j, h *peertest.Node, listenPort int) *asking {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	a := &asking{pending: make(chan peerapi.PairPending, 1), done: make(chan joinResult, 1), cancel: cancel}
	go func() {
		host, err := peerapi.RequestJoin(c, j.Trust, h.Addr, h.Trust.Fingerprint(), j.Name, listenPort, func(p peerapi.PairPending) { a.pending <- p })
		a.done <- joinResult{host, err}
	}()
	return a
}

// waiting returns the host's first answer, failing if the request ended.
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

func decide(t *testing.T, h *peertest.Node, key string, o pairing.Outcome) error {
	t.Helper()
	_, err := h.Server.DecidePairRequest(ctx(t), key, o)
	return err
}

func TestPairRequest_AllowAdmitsOnSameStream(t *testing.T) {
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
	if r.ID != p.ID || r.Code != p.Code || r.Name != "joiner" || r.Fingerprint != j.Trust.Fingerprint() || r.IP != "127.0.0.1" {
		t.Fatalf("host sees %+v, joiner sees %+v", r, p)
	}
	if err := decide(t, h, "joiner", pairing.Allowed); err != nil {
		t.Fatal(err)
	}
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
	var ev *audit.Event
	for i := range evs {
		if evs[i].Action == "POST /v1/pair/request" {
			ev = &evs[i]
		}
	}
	if ev == nil || ev.Peer != "joiner" || ev.PeerFP != j.Trust.Fingerprint() || ev.Args["outcome"] != "allowed" || ev.Args["name"] != "joiner" {
		t.Fatalf("audit event %+v", ev)
	}
	if ev.Args["code"] != nil || strings.Contains(strings.Join(argsText(ev.Args), " "), p.Code) {
		t.Errorf("audit holds the code: %+v", ev.Args)
	}
}

func argsText(m map[string]any) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+fmt.Sprint(v))
	}
	return out
}

func TestPairRequest_Deny(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	reg := withRegistry(t, h)
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, h, 0)
	p := a.waiting(t)
	if err := decide(t, h, p.ID, pairing.Denied); err != nil {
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

func TestPairRequest_Expires(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	clk := &fakeClock{t: time.Now()}
	h.Server.PairRequests = pairing.NewRequests(clk.now)
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, h, 0)
	p := a.waiting(t)
	if !p.Expires.Equal(clk.now().Add(pairing.RequestTTL)) {
		t.Errorf("expires %v", p.Expires)
	}
	clk.add(pairing.RequestTTL + time.Second)
	if l := h.Server.PairRequests.List(); len(l) != 0 {
		t.Fatalf("expired request listed: %+v", l)
	}
	if res := a.result(t); !errors.Is(res.err, peerapi.ErrJoinExpired) {
		t.Fatalf("result %+v", res)
	}
	if err := decide(t, h, p.ID, pairing.Allowed); !errors.Is(err, pairing.ErrUnknownRequest) {
		t.Fatalf("allow after expiry: %v", err)
	}
	if j.Trust.IsMember() {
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
	if p1.Code == p2.Code && p1.ID == p2.ID {
		t.Fatal("same request twice")
	}
	if l := h.Server.PairRequests.List(); len(l) != 1 || l[0].ID != p2.ID {
		t.Fatalf("pending = %+v", l)
	}
	second.cancel()
}

func TestPairRequest_CapOfFive(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	for i := 0; i < pairing.MaxRequests; i++ {
		ask(t, peertest.Outsider(t, "pc"+string(rune('a'+i))), h, 0).waiting(t)
	}
	j := peertest.Outsider(t, "sixth")
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "sixth", 0, nil)
	wantPeerError(t, err, http.StatusTooManyRequests, peerapi.CodeTooManyRequests, nil)
}

func TestPairRequest_AlreadyMember(t *testing.T) {
	g := peertest.NewGroup(t, "holder", "member")
	_, err := peerapi.RequestJoin(ctx(t), g[1].Trust, g[0].Addr, g[0].Trust.Fingerprint(), "member", 0, nil)
	wantPeerError(t, err, http.StatusConflict, peerapi.CodeAlreadyMember, nil)
	if len(g[0].Server.PairRequests.List()) != 0 {
		t.Fatal("member's request was queued")
	}
}

// A member that does not hold the CA key queues requests but cannot allow
// them; the request keeps waiting.
func TestPairRequest_NotCAHolderCannotAllow(t *testing.T) {
	g := peertest.NewGroup(t, "holder", "member")
	m := g[1]
	j := peertest.Outsider(t, "joiner")
	a := ask(t, j, m, 0)
	p := a.waiting(t)
	if err := decide(t, m, p.ID, pairing.Allowed); !errors.Is(err, trust.ErrNotCAHolder) {
		t.Fatalf("allow on a non-holder: %v", err)
	}
	if l := m.Server.PairRequests.List(); len(l) != 1 {
		t.Fatalf("request gone: %+v", l)
	}
	a.cancel()
}

func TestPairRequest_RateLimitedPerAddress(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	j := peertest.Outsider(t, "joiner")
	c := j.RawClient(h)
	for i := 0; i < pairing.RequestsPerMinute; i++ {
		err := c.Do(ctx(t), http.MethodPost, "/v1/pair/request", map[string]string{"name": "-bad"}, nil)
		wantPeerError(t, err, http.StatusBadRequest, peerapi.CodeBadRequest, nil)
	}
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "joiner", 0, nil)
	wantPeerError(t, err, http.StatusTooManyRequests, peerapi.CodeRateLimited, nil)
}

func TestPairRequest_LANOnly(t *testing.T) {
	h := peertest.NewGroup(t, "holder")[0]
	var seen []string
	h.Server.SourceAllowed = func(ip net.IP) bool { seen = append(seen, ip.String()); return false }
	j := peertest.Outsider(t, "joiner")
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, h.Addr, h.Trust.Fingerprint(), "joiner", 0, nil)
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
	_, err := peerapi.RequestJoin(ctx(t), j.Trust, relay, h.Trust.Fingerprint(), "joiner", 0, nil)
	if !errors.Is(err, peerapi.ErrWrongMachine) {
		t.Fatalf("relay: %v", err)
	}
	if len(h.Server.PairRequests.List()) != 0 {
		t.Fatal("relayed request queued")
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
	if err := decide(t, h, p.ID, pairing.Allowed); !errors.Is(err, pairing.ErrUnknownRequest) {
		t.Fatalf("allow after cancel: %v", err)
	}
}

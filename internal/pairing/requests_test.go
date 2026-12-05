package pairing

import (
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"net"
	"regexp"
	"testing"
	"time"

	"rigcontrol/internal/identity"
)

func newTestRequests() (*Requests, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	return NewRequests(c.now), c
}

func add(t *testing.T, rs *Requests, name, fp string) (Request, <-chan Decision) {
	t.Helper()
	r, ch, err := rs.Add(Request{Name: name, Fingerprint: fp, IP: "192.168.0.23", Code: "123 456"})
	if err != nil {
		t.Fatal(err)
	}
	return r, ch
}

func outcomeOf(t *testing.T, ch <-chan Decision) Outcome {
	t.Helper()
	select {
	case d := <-ch:
		return d.Outcome
	default:
		t.Fatal("no decision delivered")
		return ""
	}
}

func noDecision(t *testing.T, ch <-chan Decision) {
	t.Helper()
	select {
	case d := <-ch:
		t.Fatalf("unexpected decision %+v", d)
	default:
	}
}

func TestRequests_AddListDecide(t *testing.T) {
	rs, c := newTestRequests()
	r, ch := add(t, rs, "laptop", "fp1")
	if r.ID == "" || !r.Expires.Equal(c.t.Add(RequestTTL)) {
		t.Fatalf("request = %+v", r)
	}
	got := rs.List()
	if len(got) != 1 || got[0].ID != r.ID || got[0].Code != "123 456" || got[0].IP != "192.168.0.23" {
		t.Fatalf("list = %+v", got)
	}
	for _, key := range []string{r.ID, "LAPTOP", "fp1"} {
		if f, err := rs.Find(key); err != nil || f.ID != r.ID {
			t.Fatalf("find %q = %+v %v", key, f, err)
		}
	}
	if err := rs.Decide(r.ID, Decision{Outcome: Denied}); err != nil {
		t.Fatal(err)
	}
	if o := outcomeOf(t, ch); o != Denied {
		t.Fatalf("outcome %q", o)
	}
	if len(rs.List()) != 0 {
		t.Fatal("decided request still listed")
	}
	if err := rs.Decide(r.ID, Decision{Outcome: Allowed}); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("second decision: %v", err)
	}
	if _, err := rs.Find("laptop"); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("find after decision: %v", err)
	}
}

func TestRequests_ExpiryOnInjectedClock(t *testing.T) {
	rs, c := newTestRequests()
	_, ch := add(t, rs, "laptop", "fp1")
	c.t = c.t.Add(RequestTTL - time.Second)
	if len(rs.List()) != 1 {
		t.Fatal("expired early")
	}
	noDecision(t, ch)
	c.t = c.t.Add(2 * time.Second)
	if len(rs.List()) != 0 {
		t.Fatal("still listed after expiry")
	}
	if o := outcomeOf(t, ch); o != Expired {
		t.Fatalf("outcome %q", o)
	}
}

func TestRequests_SameJoinerReplaces(t *testing.T) {
	rs, _ := newTestRequests()
	old, oldCh := add(t, rs, "laptop", "fp1")
	nu, newCh := add(t, rs, "laptop", "fp1")
	if old.ID == nu.ID {
		t.Fatal("same id")
	}
	if o := outcomeOf(t, oldCh); o != Replaced {
		t.Fatalf("old outcome %q", o)
	}
	noDecision(t, newCh)
	if l := rs.List(); len(l) != 1 || l[0].ID != nu.ID {
		t.Fatalf("list = %+v", l)
	}
}

func TestRequests_CapOfFive(t *testing.T) {
	rs, _ := newTestRequests()
	for i := 0; i < MaxRequests; i++ {
		add(t, rs, "pc", string(rune('a'+i)))
	}
	if _, _, err := rs.Add(Request{Name: "pc", Fingerprint: "z"}); !errors.Is(err, ErrTooManyRequests) {
		t.Fatalf("sixth: %v", err)
	}
	// A joiner already waiting may still replace its own request.
	if _, _, err := rs.Add(Request{Name: "pc", Fingerprint: "a"}); err != nil {
		t.Fatalf("replacing at the cap: %v", err)
	}
	if len(rs.List()) != MaxRequests {
		t.Fatal("cap exceeded")
	}
	// Two requests with one name: the name is ambiguous, ids still work.
	if _, err := rs.Find("pc"); !errors.Is(err, ErrAmbiguousRequest) {
		t.Fatalf("find by shared name: %v", err)
	}
}

func TestRequests_RemoveOnlyWhilePending(t *testing.T) {
	rs, _ := newTestRequests()
	r, ch := add(t, rs, "laptop", "fp1")
	if !rs.Remove(r.ID) {
		t.Fatal("pending request not removed")
	}
	noDecision(t, ch)
	r, _ = add(t, rs, "laptop", "fp1")
	if err := rs.Decide(r.ID, Decision{Outcome: Denied}); err != nil {
		t.Fatal(err)
	}
	if rs.Remove(r.ID) {
		t.Fatal("Remove reported a decided request as pending")
	}
}

func TestRequests_RateLimitPerIP(t *testing.T) {
	rs, c := newTestRequests()
	for i := 0; i < RequestsPerMinute; i++ {
		if err := rs.Attempt("192.168.0.23"); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	if err := rs.Attempt("192.168.0.23"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("over the limit: %v", err)
	}
	if err := rs.Attempt("192.168.0.24"); err != nil {
		t.Fatalf("another address: %v", err)
	}
	c.t = c.t.Add(time.Minute + time.Second)
	if err := rs.Attempt("192.168.0.23"); err != nil {
		t.Fatalf("after a minute: %v", err)
	}
}

// tlsPair returns both ends of one fresh TLS 1.3 connection over loopback,
// each side presenting its own self-signed identity.
func tlsPair(t *testing.T, client, server *identity.Identity) (cs, ss tls.ConnectionState) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cert := func(id *identity.Identity) tls.Certificate {
		return tls.Certificate{Certificate: [][]byte{id.Cert.Raw}, PrivateKey: id.Key}
	}
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		sc := tls.Server(c, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert(server)}, ClientAuth: tls.RequireAnyClientCert})
		err = sc.Handshake()
		ss = sc.ConnectionState()
		done <- err
		sc.Close()
	}()
	c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, Certificates: []tls.Certificate{cert(client)},
	})
	if err != nil {
		t.Fatal(err)
	}
	cs = c.ConnectionState()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	c.Close()
	return cs, ss
}

func TestChannelCode_SameOnBothEndsDiffersPerConnection(t *testing.T) {
	joiner, err := identity.Generate("laptop")
	if err != nil {
		t.Fatal(err)
	}
	host, err := identity.Generate("desktop")
	if err != nil {
		t.Fatal(err)
	}
	jfp, hfp := identity.Fingerprint(joiner.Key.Public().(ed25519.PublicKey)), identity.Fingerprint(host.Key.Public().(ed25519.PublicKey))
	format := regexp.MustCompile(`^\d{3} \d{3}$`)

	cs, ss := tlsPair(t, joiner, host)
	jc, err := ChannelCode(cs, jfp, hfp)
	if err != nil {
		t.Fatal(err)
	}
	hc, err := ChannelCode(ss, jfp, hfp)
	if err != nil {
		t.Fatal(err)
	}
	if jc != hc || !format.MatchString(jc) {
		t.Fatalf("joiner %q host %q", jc, hc)
	}
	// Other fingerprints bound in give another code on the same connection.
	if other, _ := ChannelCode(cs, hfp, jfp); other == jc {
		t.Fatalf("code ignores the fingerprints: %q", other)
	}
	// A second connection between the same two machines gives another code.
	cs2, _ := tlsPair(t, joiner, host)
	jc2, err := ChannelCode(cs2, jfp, hfp)
	if err != nil {
		t.Fatal(err)
	}
	if jc2 == jc {
		t.Fatalf("two connections gave the same code %q", jc)
	}
}

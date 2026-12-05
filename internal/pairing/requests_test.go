package pairing

import (
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"fmt"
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
	return addFrom(t, rs, name, fp, "192.168.0."+fp)
}

func addFrom(t *testing.T, rs *Requests, name, fp, ip string) (Request, <-chan Decision) {
	t.Helper()
	r, ch, err := rs.Add(Request{Name: name, Fingerprint: fp, IP: ip, Code: "123 456"})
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
	if len(got) != 1 || got[0].ID != r.ID || got[0].Code != "123 456" || got[0].IP != "192.168.0.fp1" || got[0].State != StateWaiting {
		t.Fatalf("list = %+v", got)
	}
	for _, key := range []string{r.ID, "LAPTOP", "fp1"} {
		if f, err := rs.Find(key); err != nil || f.ID != r.ID {
			t.Fatalf("find %q = %+v %v", key, f, err)
		}
	}
	// Approve keeps the request pending (approved) until its stream ends it.
	if err := rs.Approve(r.ID); err != nil {
		t.Fatal(err)
	}
	if o := outcomeOf(t, ch); o != Allowed {
		t.Fatalf("outcome %q", o)
	}
	if l := rs.List(); len(l) != 1 || l[0].State != StateApproved {
		t.Fatalf("after approve: %+v", l)
	}
	if err := rs.Approve(r.ID); !errors.Is(err, ErrNotWaiting) {
		t.Fatalf("second approve: %v", err)
	}
	// The owner may still deny it before the joiner confirms.
	if err := rs.Deny(r.ID); err != nil {
		t.Fatal(err)
	}
	if o := outcomeOf(t, ch); o != Denied {
		t.Fatalf("outcome %q", o)
	}
	if len(rs.List()) != 0 {
		t.Fatal("denied request still listed")
	}
	if err := rs.Approve(r.ID); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("approve after deny: %v", err)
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
	if err := rs.Room("z", "192.168.0.99"); !errors.Is(err, ErrTooManyRequests) {
		t.Fatalf("room at the cap: %v", err)
	}
	// Two requests with one name: the name is ambiguous, ids still work.
	if _, err := rs.Find("pc"); !errors.Is(err, ErrAmbiguousRequest) {
		t.Fatalf("find by shared name: %v", err)
	}
}

func TestRequests_CapPerAddress(t *testing.T) {
	rs, _ := newTestRequests()
	for i := 0; i < MaxRequestsPerIP; i++ {
		addFrom(t, rs, "pc", string(rune('a'+i)), "192.168.0.5")
	}
	if _, _, err := rs.Add(Request{Name: "pc", Fingerprint: "z", IP: "192.168.0.5"}); !errors.Is(err, ErrTooManyFromIP) {
		t.Fatalf("third from one address: %v", err)
	}
	addFrom(t, rs, "pc", "z", "192.168.0.6")
	addFrom(t, rs, "pc", "a", "192.168.0.5") // replacing its own
}

// The approved state survives an expiry check until the time is up.
func TestRequests_ApprovedExpires(t *testing.T) {
	rs, c := newTestRequests()
	r, ch := add(t, rs, "laptop", "fp1")
	if err := rs.Approve(r.ID); err != nil {
		t.Fatal(err)
	}
	outcomeOf(t, ch)
	c.t = c.t.Add(RequestTTL)
	rs.Sweep()
	if o := outcomeOf(t, ch); o != Expired {
		t.Fatalf("outcome %q", o)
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
	if err := rs.Deny(r.ID); err != nil {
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
	nj, nh := NewNonce(), NewNonce()

	cs, ss := tlsPair(t, joiner, host)
	jc, err := ChannelCode(cs, jfp, hfp, nj, nh)
	if err != nil {
		t.Fatal(err)
	}
	hc, err := ChannelCode(ss, jfp, hfp, nj, nh)
	if err != nil {
		t.Fatal(err)
	}
	if jc != hc || !format.MatchString(jc) {
		t.Fatalf("joiner %q host %q", jc, hc)
	}
	// Other fingerprints or nonces give another code on the same connection.
	if other, _ := ChannelCode(cs, hfp, jfp, nj, nh); other == jc {
		t.Fatalf("code ignores the fingerprints: %q", other)
	}
	if other, _ := ChannelCode(cs, jfp, hfp, NewNonce(), nh); other == jc {
		t.Fatalf("code ignores the joiner's nonce: %q", other)
	}
	// A second connection between the same two machines gives another code.
	cs2, _ := tlsPair(t, joiner, host)
	jc2, err := ChannelCode(cs2, jfp, hfp, nj, nh)
	if err != nil {
		t.Fatal(err)
	}
	if jc2 == jc {
		t.Fatalf("two connections gave the same code %q", jc)
	}
	if !SameCode("482913", "482 913") || SameCode("", "") || SameCode("482 914", "482 913") {
		t.Fatal("SameCode")
	}
}

func TestCommit(t *testing.T) {
	n := NewNonce()
	c := Commit(n)
	if !CheckCommit(c, n) || CheckCommit(c, NewNonce()) || CheckCommit(c, n[:16]) {
		t.Fatal("commitment check")
	}
}

// A relay that is the TLS server towards the joiner controls that
// connection's keying material and the host nonce the joiner sees, and knows
// the code the real host shows. Without the joiner's nonce (it holds only the
// commitment when it must pick its values) its search finds values that match
// its own guess of the nonce, never the joiner's real one.
func TestChannelCode_RelayCannotGrindWithoutJoinerNonce(t *testing.T) {
	target := "123 456" // the code the real host displays
	km := make([]byte, 32)
	guess := NewNonce() // the relay's stand-in for the committed nonce
	var nh []byte
	for i := 0; i < 5_000_000 && nh == nil; i++ {
		try := NewNonce()
		if codeOf(km, guess, try) == target {
			nh = try
		}
	}
	if nh == nil {
		t.Skip("no match found for the guessed nonce in the budget (fine: the search is the relay's problem)")
	}
	real := NewNonce()
	if codeOf(km, real, nh) == target {
		t.Fatal("grinding without the joiner's nonce matched the code")
	}
	// The relay cannot swap in its guess afterwards: the host checks the
	// revealed nonce against the commitment.
	if CheckCommit(Commit(real), guess) {
		t.Fatal("commitment accepted another nonce")
	}
}

func TestRequests_IPv6CountedPer64(t *testing.T) {
	rs, _ := newTestRequests()
	if k := SourceKey("fe80::1:2:3:4"); k != SourceKey("fe80::9:9:9:9") || k == SourceKey("fe80:0:0:1::1") {
		t.Fatalf("keys %q", k)
	}
	for i := 0; i < RequestsPerMinute; i++ {
		if err := rs.Attempt(fmt.Sprintf("fe80::%x", i+1)); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	if err := rs.Attempt("fe80::ffff"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("another address in the same /64: %v", err)
	}
	addFrom(t, rs, "a", "a", "fe80::1")
	addFrom(t, rs, "b", "b", "fe80::2")
	if _, _, err := rs.Add(Request{Fingerprint: "c", IP: "fe80::3"}); !errors.Is(err, ErrTooManyFromIP) {
		t.Fatalf("third from one /64: %v", err)
	}
}

func TestRequests_NonceBudget(t *testing.T) {
	rs, c := newTestRequests()
	for i := 0; i < NoncesPerMinute; i++ {
		if err := rs.IssueNonce(); err != nil {
			t.Fatalf("nonce %d: %v", i+1, err)
		}
	}
	if err := rs.IssueNonce(); !errors.Is(err, ErrBusy) {
		t.Fatalf("over budget: %v", err)
	}
	c.t = c.t.Add(time.Minute)
	if err := rs.IssueNonce(); err != nil {
		t.Fatalf("after a minute: %v", err)
	}
}

func TestRequests_PauseAfterAbandoned(t *testing.T) {
	rs, c := newTestRequests()
	rs.Abandoned()
	c.t = c.t.Add(AbandonWindow) // the first one falls out of the window
	if rs.Abandoned() || rs.Abandoned() {
		t.Fatal("paused early")
	}
	if !rs.PausedUntil().IsZero() {
		t.Fatal("paused")
	}
	if !rs.Abandoned() {
		t.Fatal("third abandoned stream did not pause")
	}
	if got := rs.PausedUntil(); !got.Equal(c.t.Add(PauseFor)) {
		t.Fatalf("paused until %v", got)
	}
	if err := rs.Attempt("192.168.0.5"); !errors.Is(err, ErrPaused) {
		t.Fatalf("attempt while paused: %v", err)
	}
	if err := rs.IssueNonce(); !errors.Is(err, ErrPaused) {
		t.Fatalf("nonce while paused: %v", err)
	}
	c.t = c.t.Add(PauseFor)
	if err := rs.Attempt("192.168.0.5"); err != nil || !rs.PausedUntil().IsZero() {
		t.Fatalf("after the pause: %v", err)
	}
}

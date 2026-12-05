package discovery

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/identity"
)

type node struct {
	id *identity.Identity
}

func newNode(t *testing.T, ca *identity.CA, name string) node {
	t.Helper()
	id, err := identity.Generate(name)
	if err != nil {
		t.Fatal(err)
	}
	if ca != nil {
		c, err := ca.SignMember(id.Key.Public().(ed25519.PublicKey), name)
		if err != nil {
			t.Fatal(err)
		}
		id.Cert = c
	}
	return node{id}
}

func (n node) beacon(now time.Time) Beacon {
	return Beacon{
		Kind: KindAnnounce, Name: n.id.Cert.Subject.CommonName, Version: "1.0.0", Port: 7777, Time: now,
		Fingerprint: identity.Fingerprint(n.id.Key.Public().(ed25519.PublicKey)),
		Cert:        n.id.Cert.Raw,
	}
}

func (n node) self() Packet { return Sign(n.beacon(time.Now()), n.id.Key) }

func TestVerify_Member(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now()
	p := Sign(n.beacon(now), n.id.Key)
	data, _ := json.Marshal(p)
	if len(data) >= 1400 {
		t.Fatalf("packet %d bytes", len(data))
	}
	var rt Packet
	if err := json.Unmarshal(data, &rt); err != nil {
		t.Fatal(err)
	}
	b, err := Verify(rt, ca.Cert, nil, now)
	if err != nil || b.Name != "rig" {
		t.Fatalf("got %v %v", b, err)
	}
}

func TestVerify_Outsider(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, nil, "stranger")
	now := time.Now()
	b, err := Verify(Sign(n.beacon(now), n.id.Key), ca.Cert, nil, now)
	if !errors.Is(err, ErrNotMember) || b.Name != "stranger" {
		t.Fatalf("got %v %v", b, err)
	}
}

func TestVerify_Revoked(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now()
	p := Sign(n.beacon(now), n.id.Key)
	_, err := Verify(p, ca.Cert, map[string]bool{p.Beacon.Fingerprint: true}, now)
	if !errors.Is(err, ErrNotMember) {
		t.Fatalf("got %v", err)
	}
}

func TestVerify_Tampered(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now()
	p := Sign(n.beacon(now), n.id.Key)
	p.Beacon.Port = 9999
	if _, err := Verify(p, ca.Cert, nil, now); !errors.Is(err, ErrBadSig) {
		t.Fatalf("port tamper: %v", err)
	}
	// Fingerprint not matching cert key, even if validly signed by that key.
	b := n.beacon(now)
	b.Fingerprint = "00"
	if _, err := Verify(Sign(b, n.id.Key), ca.Cert, nil, now); !errors.Is(err, ErrBadSig) {
		t.Fatalf("fp mismatch: %v", err)
	}
}

func TestVerify_Stale(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now()
	p := Sign(n.beacon(now.Add(-6*time.Minute)), n.id.Key)
	if _, err := Verify(p, ca.Cert, nil, now); !errors.Is(err, ErrStale) {
		t.Fatalf("got %v", err)
	}
	p = Sign(n.beacon(now.Add(-4*time.Minute)), n.id.Key)
	if _, err := Verify(p, ca.Cert, nil, now); err != nil {
		t.Fatalf("4min should pass: %v", err)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func TestRun_LoopbackQueryAnswered(t *testing.T) {
	ca, _ := identity.NewCA("g")
	a, b := newNode(t, ca, "alpha"), newNode(t, ca, "beta")
	pa, pb := freePort(t), freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var got []string
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{ListenAddr: "127.0.0.1",
			Port: pb, Interval: time.Hour, Targets: []string{"127.0.0.1:" + strconv.Itoa(pa)},
			Self: b.self, Key: b.id.Key, CACert: ca.Cert,
			OnBeacon: func(bc Beacon, _ net.IP, m bool) { mu.Lock(); got = append(got, bc.Kind+":"+bc.Name); mu.Unlock() },
		})
	}()
	time.Sleep(200 * time.Millisecond)

	found, err := Query(ctx, Options{ListenAddr: "127.0.0.1",
		Port: pa, Targets: []string{"127.0.0.1:" + strconv.Itoa(pb)},
		Self: a.self, Key: a.id.Key, CACert: ca.Cert,
	}, 700*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Beacon.Name != "beta" || !found[0].Member || !found[0].From.IsLoopback() {
		t.Fatalf("found %+v", found)
	}
	mu.Lock()
	if len(got) != 1 || got[0] != "query:alpha" {
		t.Fatalf("OnBeacon saw %v", got)
	}
	mu.Unlock()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestRun_SurvivesOversizedAndGarbage(t *testing.T) {
	ca, _ := identity.NewCA("g")
	a, b := newNode(t, ca, "alpha"), newNode(t, ca, "beta")
	pa, pb := freePort(t), freePort(t)
	sink, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{ListenAddr: "127.0.0.1", Port: pb, Interval: time.Hour, Targets: []string{sink.LocalAddr().String()}, Self: b.self, Key: b.id.Key, CACert: ca.Cert})
	}()

	buf := make([]byte, 2048)
	sink.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := sink.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	var p Packet
	if json.Unmarshal(buf[:n], &p) != nil || p.Beacon.Kind != KindAnnounce {
		t.Fatalf("bad announce %s", buf[:n])
	}
	c, _ := net.Dial("udp4", "127.0.0.1:"+strconv.Itoa(pb))
	c.Write([]byte("garbage"))
	c.Write(make([]byte, 5000))
	c.Close()
	time.Sleep(100 * time.Millisecond)

	found, err := Query(ctx, Options{ListenAddr: "127.0.0.1", Port: pa, Targets: []string{"127.0.0.1:" + strconv.Itoa(pb)},
		Self: a.self, Key: a.id.Key, CACert: ca.Cert}, 500*time.Millisecond)
	if err != nil || len(found) != 1 {
		t.Fatalf("Run died after garbage: %v %v", found, err)
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned early: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not stop")
	}
}

// Every validly signed query from an allowed source is answered, a querier
// in no group included (it is looking for a group to join): the reply holds
// nothing the periodic announcement does not.
func TestRun_RepliesToAnyQuerierNotToDisallowedSource(t *testing.T) {
	ca, _ := identity.NewCA("g")
	b := newNode(t, ca, "beta")
	out := newNode(t, nil, "stranger")
	member := newNode(t, ca, "alpha")
	pb := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, Options{ListenAddr: "127.0.0.1", Port: pb, Interval: time.Hour, Targets: []string{"127.0.0.1:1"}, Self: b.self, Key: b.id.Key, CACert: ca.Cert})
	time.Sleep(200 * time.Millisecond)

	ask := func(n node, allow func(net.IP) bool) int {
		f, _ := Query(ctx, Options{ListenAddr: "127.0.0.1", Port: 0, Targets: []string{"127.0.0.1:" + strconv.Itoa(pb)},
			Self: n.self, Key: n.id.Key, CACert: ca.Cert, Allow: allow}, 400*time.Millisecond)
		return len(f)
	}
	if got := ask(out, nil); got != 1 {
		t.Fatalf("non-member query: %d", got)
	}
	if got := ask(member, func(net.IP) bool { return false }); got != 0 {
		t.Fatalf("querier accepted disallowed source: %d", got)
	}
	if got := ask(member, nil); got != 1 {
		t.Fatalf("member query: %d", got)
	}
}

func TestVerify_NameAndPortBound(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now()
	b := n.beacon(now)
	b.Name = "other"
	if _, err := Verify(Sign(b, n.id.Key), ca.Cert, nil, now); !errors.Is(err, ErrBadSig) {
		t.Fatalf("name: %v", err)
	}
	b = n.beacon(now)
	b.Port = 0
	if _, err := Verify(Sign(b, n.id.Key), ca.Cert, nil, now); !errors.Is(err, ErrBadSig) {
		t.Fatalf("port: %v", err)
	}
}

func TestBucket(t *testing.T) {
	b := &bucket{tokens: replyRate, last: time.Now()}
	ok := 0
	for i := 0; i < 100; i++ {
		if b.take() {
			ok++
		}
	}
	if ok < replyRate || ok > replyRate+5 {
		t.Fatalf("burst allowed %d", ok)
	}
}

func TestDefaultTargets(t *testing.T) {
	ts := DefaultTargets(1234)
	if len(ts) == 0 || ts[0] != "255.255.255.255:1234" {
		t.Fatalf("%v", ts)
	}
}

// Group and CA are signed: they survive the wire and cannot be altered.
func TestVerify_GroupRoundTrip(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now()
	b := n.beacon(now)
	b.Group, b.CA = identity.Fingerprint(ca.Cert.PublicKey.(ed25519.PublicKey)), true
	data, _ := json.Marshal(Sign(b, n.id.Key))
	if len(data) >= 1400 {
		t.Fatalf("packet %d bytes", len(data))
	}
	var rt Packet
	if err := json.Unmarshal(data, &rt); err != nil {
		t.Fatal(err)
	}
	got, err := Verify(rt, ca.Cert, nil, now)
	if err != nil || got.Group != b.Group || !got.CA {
		t.Fatalf("got %+v %v", got, err)
	}
	rt.Beacon.Group = "00"
	if _, err := Verify(rt, ca.Cert, nil, now); !errors.Is(err, ErrBadSig) {
		t.Fatalf("group tamper: %v", err)
	}
	rt.Beacon.Group, rt.Beacon.CA = b.Group, false
	if _, err := Verify(rt, ca.Cert, nil, now); !errors.Is(err, ErrBadSig) {
		t.Fatalf("CA tamper: %v", err)
	}
}

// oldBeacon is the Beacon of nodes from before Group and CA.
type oldBeacon struct {
	Kind        string
	Name        string
	Fingerprint string
	Version     string
	Port        int
	Time        time.Time
	Cert        []byte
	Nonce       string `json:",omitempty"`
}

// A packet from an older node (no Group or CA) still verifies.
func TestVerify_OldBeaconWithoutGroup(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now().UTC()
	nb := n.beacon(now)
	ob := oldBeacon{Kind: nb.Kind, Name: nb.Name, Fingerprint: nb.Fingerprint, Version: nb.Version, Port: nb.Port, Time: now, Cert: nb.Cert}
	signed, _ := json.Marshal(ob)
	data, _ := json.Marshal(struct {
		Beacon oldBeacon
		Sig    []byte
	}{ob, ed25519.Sign(n.id.Key, signed)})
	var p Packet
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	b, err := Verify(p, ca.Cert, nil, now)
	if err != nil || b.Name != "rig" || b.Group != "" || b.CA {
		t.Fatalf("got %+v %v", b, err)
	}
}

// A machine in no group verifies beacons too: all are non-members.
func TestVerify_NoGroupOfOwn(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now()
	b, err := Verify(Sign(n.beacon(now), n.id.Key), nil, nil, now)
	if !errors.Is(err, ErrNotMember) || b.Name != "rig" {
		t.Fatalf("got %+v %v", b, err)
	}
}

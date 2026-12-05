package discovery

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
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

func decoded(t *testing.T, p Packet) Beacon {
	t.Helper()
	b, err := p.Decode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// tamper changes the beacon in p without re-signing it.
func tamper(t *testing.T, p Packet, f func(*Beacon)) Packet {
	t.Helper()
	b := decoded(t, p)
	f(&b)
	raw, _ := json.Marshal(b)
	return Packet{Beacon: raw, Sig: p.Sig}
}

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
	_, err := Verify(p, ca.Cert, map[string]bool{decoded(t, p).Fingerprint: true}, now)
	if !errors.Is(err, ErrNotMember) {
		t.Fatalf("got %v", err)
	}
}

func TestVerify_Tampered(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now()
	p := Sign(n.beacon(now), n.id.Key)
	p = tamper(t, p, func(b *Beacon) { b.Port = 9999 })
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
	if json.Unmarshal(buf[:n], &p) != nil || decoded(t, p).Kind != KindAnnounce {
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
	if _, err := Verify(tamper(t, rt, func(x *Beacon) { x.Group = "00" }), ca.Cert, nil, now); !errors.Is(err, ErrBadSig) {
		t.Fatalf("group tamper: %v", err)
	}
	if _, err := Verify(tamper(t, rt, func(x *Beacon) { x.CA = false }), ca.Cert, nil, now); !errors.Is(err, ErrBadSig) {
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

// Verification is over the bytes received: a beacon from a newer node with a
// field this one does not know still verifies.
func TestVerify_UnknownFieldTolerated(t *testing.T) {
	ca, _ := identity.NewCA("g")
	n := newNode(t, ca, "rig")
	now := time.Now().UTC()
	b := n.beacon(now)
	m := map[string]any{}
	raw, _ := json.Marshal(b)
	_ = json.Unmarshal(raw, &m)
	m["Future"] = "x"
	raw, _ = json.Marshal(m)
	p := Packet{Beacon: raw, Sig: ed25519.Sign(n.id.Key, raw)}
	data, _ := json.Marshal(p)
	var rt Packet
	if err := json.Unmarshal(data, &rt); err != nil {
		t.Fatal(err)
	}
	if got, err := Verify(rt, ca.Cert, nil, now); err != nil || got.Name != "rig" {
		t.Fatalf("got %+v %v", got, err)
	}
}

// Group goes only into replies to queries that want it; CA only to queriers
// in no group or in the replier's group. A legacy query (no Want) gets the
// old field set.
func TestRun_GroupOnlyInWantedReplies(t *testing.T) {
	ca, _ := identity.NewCA("g")
	b := newNode(t, ca, "beta")
	member := newNode(t, ca, "alpha")
	out := newNode(t, nil, "stranger")
	ca2, _ := identity.NewCA("other")
	other := newNode(t, ca2, "elsewhere")
	pb := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, Options{ListenAddr: "127.0.0.1", Port: pb, Interval: time.Hour, Targets: []string{"127.0.0.1:1"},
		Self: b.self, Key: b.id.Key, CACert: ca.Cert, Extra: func() GroupInfo { return GroupInfo{Group: "G", CA: true} }})
	time.Sleep(200 * time.Millisecond)

	ask := func(n node, legacy bool) Beacon {
		t.Helper()
		c, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		o := Options{Self: n.self, Key: n.id.Key}
		q := o.queryPacket("n1")
		if legacy {
			q.Want = ""
		}
		data, _ := json.Marshal(q)
		to, _ := net.ResolveUDPAddr("udp4", "127.0.0.1:"+strconv.Itoa(pb))
		c.WriteTo(data, to)
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 2048)
		k, _, err := c.ReadFrom(buf)
		if err != nil {
			t.Fatal(err)
		}
		var p Packet
		if err := json.Unmarshal(buf[:k], &p); err != nil {
			t.Fatal(err)
		}
		got, err := Verify(p, ca.Cert, nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if a, err := (Options{Self: b.self, Key: b.id.Key, CACert: ca.Cert, Extra: func() GroupInfo { return GroupInfo{Group: "G", CA: true} }}).Answer(q); err != nil {
			t.Fatal(err)
		} else if ab, _ := a.Decode(); ab.Group != got.Group || ab.CA != got.CA {
			t.Fatalf("Answer %+v differs from Run's reply %+v", ab, got)
		}
		if legacy {
			var m map[string]any
			_ = json.Unmarshal(p.Beacon, &m)
			if _, ok := m["Group"]; ok {
				t.Fatalf("legacy reply carries Group: %s", p.Beacon)
			}
		}
		return got
	}
	if got := ask(member, false); got.Group != "G" || !got.CA {
		t.Fatalf("member querier got %+v", got)
	}
	if got := ask(other, false); got.Group != "G" || got.CA {
		t.Fatalf("querier in another group got %+v", got)
	}
	if got := ask(out, false); got.Group != "G" || !got.CA {
		t.Fatalf("querier in no group got %+v", got)
	}
	if got := ask(member, true); got.Group != "" || got.CA {
		t.Fatalf("legacy querier got %+v", got)
	}
}

// A reply carries the group CA: a querier can check the sender is in the
// group it claims. With the longest names the reply stays under the limit
// for replies to queries that want it.
func TestInGroup(t *testing.T) {
	ca, _ := identity.NewCA(strings.Repeat("g", 64))
	n := newNode(t, ca, strings.Repeat("a", 63))
	gfp := identity.Fingerprint(ca.Cert.PublicKey.(ed25519.PublicKey))
	b := n.beacon(time.Now())
	b.Group, b.CA, b.GroupCA = gfp, true, ca.Cert.Raw
	b.Nonce = "0123456789abcdef0123456789abcdef"
	data, _ := json.Marshal(Sign(b, n.id.Key))
	if len(data) >= maxWanted {
		t.Fatalf("reply %d bytes", len(data))
	}
	if !InGroup(b) {
		t.Fatal("member of its claimed group not recognised")
	}
	other, _ := identity.NewCA("other")
	for name, f := range map[string]func(*Beacon){
		"another CA": func(x *Beacon) { x.GroupCA = other.Cert.Raw },
		"group of another CA": func(x *Beacon) {
			x.Group = identity.Fingerprint(other.Cert.PublicKey.(ed25519.PublicKey))
			x.GroupCA = other.Cert.Raw
		},
		"no CA":                func(x *Beacon) { x.GroupCA = nil },
		"self-signed claimant": func(x *Beacon) { x.Cert = newNode(t, nil, "x").id.Cert.Raw },
	} {
		x := b
		f(&x)
		if InGroup(x) {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A reply too big for older nodes (long names plus the group CA) still
// reaches a querier that asked for it.
func TestRun_LargeWantedReplyDelivered(t *testing.T) {
	ca, _ := identity.NewCA(strings.Repeat("g", 64))
	b := newNode(t, ca, strings.Repeat("b", 63))
	q := newNode(t, nil, "asker")
	gi := GroupInfo{Group: identity.Fingerprint(ca.Cert.PublicKey.(ed25519.PublicKey)), CA: true, CACert: ca.Cert.Raw}
	pb := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, Options{ListenAddr: "127.0.0.1", Port: pb, Interval: time.Hour, Targets: []string{"127.0.0.1:1"},
		Self: b.self, Key: b.id.Key, CACert: ca.Cert, Extra: func() GroupInfo { return gi }})
	time.Sleep(200 * time.Millisecond)
	found, err := Query(ctx, Options{ListenAddr: "127.0.0.1", Targets: []string{"127.0.0.1:" + strconv.Itoa(pb)},
		Self: q.self, Key: q.id.Key}, 500*time.Millisecond)
	if err != nil || len(found) != 1 || !found[0].Beacon.CA || !InGroup(found[0].Beacon) {
		t.Fatalf("found %+v %v", found, err)
	}
}

package localapi

import (
	"net"
	"strconv"
	"testing"
	"time"

	"rigcontrol/internal/discovery"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/peers"
)

func newTestAPI(t *testing.T, n *peertest.Node) *API {
	t.Helper()
	reg, err := peers.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := NewPool(n.Trust)
	a := New(Options{Name: n.Name, Trust: n.Trust, Peers: reg, Server: n.Server, Pool: pool})
	t.Cleanup(func() { a.Close(); pool.Close() })
	return a
}

func beaconFor(n *peertest.Node, fp string) (discovery.Beacon, net.IP) {
	host, port, _ := net.SplitHostPort(n.Addr)
	p, _ := strconv.Atoi(port)
	return discovery.Beacon{Kind: discovery.KindAnnounce, Name: n.Name, Fingerprint: fp, Port: p, Time: time.Now()}, net.ParseIP(host)
}

// A member beacon's address is adopted only after the machine there proves
// the beacon's key over mutual TLS.
func TestOnBeacon_VerifiedBeforeRegistering(t *testing.T) {
	g := peertest.NewGroup(t, "rig", "work", "nas")
	rig, work, nas := g[0], g[1], g[2]
	a := newTestAPI(t, rig)

	// A beacon claiming nas's key but pointing at work's address: work cannot
	// prove nas's key, so nothing is registered.
	b, ip := beaconFor(work, nas.Trust.Fingerprint())
	b.Name = "nas"
	a.OnBeacon(b, ip, true)
	a.wg.Wait() // the verification probe has finished
	if _, err := a.o.Peers.Resolve("nas"); err == nil {
		t.Fatal("unverified beacon address was registered")
	}

	// work's own beacon is verified and registered with its address.
	b, ip = beaconFor(work, work.Trust.Fingerprint())
	a.OnBeacon(b, ip, true)
	a.wg.Wait()
	if p, err := a.o.Peers.Resolve("work"); err != nil || p.Addr != work.Addr || p.Fingerprint != work.Trust.Fingerprint() {
		t.Fatalf("work after its beacon: %+v %v", p, err)
	}

	// Non-member beacons are recorded but never registered or probed.
	b, ip = beaconFor(nas, nas.Trust.Fingerprint())
	a.OnBeacon(b, ip, false)
	a.wg.Wait()
	if _, err := a.o.Peers.Resolve("nas"); err == nil {
		t.Fatal("non-member beacon was registered")
	}
	a.mu.Lock()
	s, ok := a.seen[nas.Trust.Fingerprint()]
	a.mu.Unlock()
	if !ok || s.member {
		t.Fatalf("non-member sighting = %+v, %v", s, ok)
	}
}

// The address a joiner reports is recorded only after the machine there
// proves the joiner's key.
func TestOnPaired_VerifiedBeforeRegistering(t *testing.T) {
	defer func(d time.Duration) { pairedProbeFor = d }(pairedProbeFor)
	pairedProbeFor = time.Second
	g := peertest.NewGroup(t, "rig", "work", "nas")
	rig, work, nas := g[0], g[1], g[2]
	a := newTestAPI(t, rig)
	nasFP := nas.Trust.Fingerprint()
	if err := a.o.Peers.Upsert(peers.Peer{Name: "nas", Fingerprint: nasFP}); err != nil {
		t.Fatal(err)
	}

	a.OnPaired("nas", nasFP, work.Addr) // work cannot prove nas's key
	a.wg.Wait()
	if p, _ := a.o.Peers.Resolve("nas"); p.Addr != "" {
		t.Fatalf("unproven address recorded: %+v", p)
	}
	a.OnPaired("nas", nasFP, nas.Addr)
	a.wg.Wait()
	if p, _ := a.o.Peers.Resolve("nas"); p.Addr != nas.Addr {
		t.Fatalf("proven address not recorded: %+v", p)
	}
}

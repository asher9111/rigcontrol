package localapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"rigcontrol/internal/discovery"
	"rigcontrol/internal/identity"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/trust"
)

const (
	sightingFresh   = 2 * time.Minute  // a beacon address newer than this beats the registry's
	sightingKeep    = 10 * time.Minute // older beacons are forgotten
	maxSightings    = 256
	verifyEvery     = 30 * time.Second // per machine, for beacon-triggered probes
	lastSeenRefresh = time.Minute      // registry LastSeen is rewritten at most this often
	syncTimeout     = 10 * time.Second
)

// Machine is one row of /local/machines.
type Machine struct {
	Name        string     `json:"name"`
	Alias       string     `json:"alias"`
	Fingerprint string     `json:"fingerprint"`
	Addr        string     `json:"addr"`
	Online      bool       `json:"online"`
	Version     string     `json:"version"`
	LastSeen    *time.Time `json:"last_seen"`
	Member      bool       `json:"member"`
	Self        bool       `json:"self"`
	Addrs       []string   `json:"addrs,omitempty"` // this node only: all its LAN addresses
}

// sighting is a discovery beacon. addr is the unauthenticated source address
// and port from the beacon; it is used only after an mTLS Info call pinned to
// the beacon's fingerprint succeeds there.
type sighting struct {
	b      discovery.Beacon
	addr   string
	member bool
	at     time.Time
}

// OnBeacon records a discovery beacon (discovery.Options.OnBeacon). A member
// beacon from a new address is verified in the background: only when the
// machine at that address proves the beacon's key over mutual TLS is the
// registry updated.
func (a *API) OnBeacon(b discovery.Beacon, from net.IP, member bool) {
	addr := net.JoinHostPort(from.String(), strconv.Itoa(b.Port))
	a.record(b, addr, member)
	if !member {
		return
	}
	if p, ok := a.registered(b.Fingerprint); ok && p.Addr == addr && time.Since(p.LastSeen) < lastSeenRefresh {
		return
	}
	a.mu.Lock()
	if time.Since(a.verified[b.Fingerprint]) < verifyEvery {
		a.mu.Unlock()
		return
	}
	a.verified[b.Fingerprint] = time.Now()
	a.mu.Unlock()
	a.goBG(func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		c := peerapi.NewPinnedClient(a.o.Trust, addr, b.Fingerprint)
		defer c.Close()
		info, err := c.Info(ctx)
		if err != nil {
			return
		}
		a.learned(b.Name, b.Fingerprint, addr, info)
	})
}

func (a *API) record(b discovery.Beacon, addr string, member bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for fp, s := range a.seen {
		if now.Sub(s.at) > sightingKeep {
			delete(a.seen, fp)
		}
	}
	if _, ok := a.seen[b.Fingerprint]; !ok && len(a.seen) >= maxSightings {
		oldest := ""
		for fp, s := range a.seen {
			if oldest == "" || s.at.Before(a.seen[oldest].at) {
				oldest = fp
			}
		}
		delete(a.seen, oldest)
	}
	// Periodic announcements leave out Group and CA (only query replies carry
	// them): keep what a reply said while the certificate is the same.
	if old, ok := a.seen[b.Fingerprint]; ok && b.Group == "" && !b.CA && bytes.Equal(old.b.Cert, b.Cert) {
		b.Group, b.CA, b.GroupCA = old.b.Group, old.b.CA, old.b.GroupCA
	}
	a.seen[b.Fingerprint] = sighting{b: b, addr: addr, member: member, at: now}
}

func (a *API) registered(fp string) (peers.Peer, bool) {
	for _, p := range a.o.Peers.All() {
		if p.Fingerprint == fp {
			return p, true
		}
	}
	return peers.Peer{}, false
}

// learned stores a machine whose identity was just proven at addr (registry
// address and last-seen time) and syncs revocations with it when they differ.
func (a *API) learned(name, fp, addr string, info peerapi.Info) {
	p, known := a.registered(fp)
	if !known || p.Addr != addr || time.Since(p.LastSeen) >= lastSeenRefresh {
		if known {
			name = p.Name // keep the registry's label; identity is the fingerprint
		}
		if err := a.o.Peers.Upsert(peers.Peer{Name: name, Fingerprint: fp, Addr: addr, LastSeen: time.Now().UTC()}); err != nil {
			logf("rc: not registering %s at %s: %v (if %s was reinstalled, run rc forget %s --yes)", name, addr, err, name, name)
		}
	}
	rl := a.o.Trust.Revocations()
	if info.RevocationVersion != rl.Version || info.RevocationDigest != rl.Digest() {
		a.syncRevocations(fp, addr)
	}
}

// syncRevocations runs peerapi.SyncRevocations with the machine in the
// background and gossips a merged list to everyone.
func (a *API) syncRevocations(fp, addr string) {
	a.mu.Lock()
	if a.syncing[fp] {
		a.mu.Unlock()
		return
	}
	a.syncing[fp] = true
	a.mu.Unlock()
	a.goBG(func(ctx context.Context) {
		defer func() {
			a.mu.Lock()
			delete(a.syncing, fp)
			a.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(ctx, syncTimeout)
		defer cancel()
		c := peerapi.NewPinnedClient(a.o.Trust, addr, fp)
		defer c.Close()
		res, err := peerapi.SyncRevocations(ctx, a.o.Trust, c)
		if err == nil && res == trust.RevocationsMerged {
			peerapi.Gossip(ctx, a.o.Trust, a.o.Peers.All())
		}
	})
}

// candidate is a machine row plus where to probe it.
type candidate struct {
	m         Machine
	probeAddr string
	regAddr   string // registry address ("" when not registered)
}

// handleMachines lists this node, the registry and discovered machines. Each
// member with an address is probed with Info (mutual TLS pinned to its
// fingerprint, 2 s timeout) concurrently; a fresh discovery address is tried
// instead of the registry's and adopted when the probe succeeds.
func (a *API) handleMachines(w http.ResponseWriter, r *http.Request) {
	if a.o.Query != nil && a.o.Trust.IsMember() {
		for _, f := range a.o.Query(r.Context()) {
			a.record(f.Beacon, net.JoinHostPort(f.From.String(), strconv.Itoa(f.Beacon.Port)), f.Member)
		}
	}
	st := a.o.Trust
	selfFP := st.Fingerprint()
	inGroup := st.IsMember()
	revoked := map[string]bool{}
	for _, f := range st.Revocations().Fingerprints {
		revoked[f] = true
	}
	a.mu.Lock()
	seen := make(map[string]sighting, len(a.seen))
	for fp, s := range a.seen {
		seen[fp] = s
	}
	a.mu.Unlock()

	now := time.Now().UTC()
	selfAddr, selfAddrs := a.selfAddrs()
	out := []Machine{{
		Name: a.o.Name, Fingerprint: selfFP, Addr: selfAddr, Addrs: selfAddrs, Online: true,
		Version: a.o.Server.Self.Version, LastSeen: &now, Member: inGroup, Self: true,
	}}
	var cands []*candidate
	listed := map[string]bool{selfFP: true}
	for _, p := range a.o.Peers.All() {
		if p.Fingerprint == selfFP {
			continue
		}
		c := &candidate{regAddr: p.Addr, probeAddr: p.Addr, m: Machine{
			Name: p.Name, Alias: p.Alias, Fingerprint: p.Fingerprint, Addr: p.Addr,
			Member: inGroup && p.Fingerprint != "" && !revoked[p.Fingerprint],
		}}
		if !p.LastSeen.IsZero() {
			t := p.LastSeen
			c.m.LastSeen = &t
		}
		if s, ok := seen[p.Fingerprint]; ok && s.member && time.Since(s.at) < sightingFresh {
			c.probeAddr = s.addr
		}
		if p.Fingerprint != "" {
			listed[p.Fingerprint] = true
		}
		cands = append(cands, c)
	}
	for fp, s := range seen {
		// PCs in no group are listed by /local/nearby only.
		if listed[fp] || inNoGroup(s.b) {
			continue
		}
		t := s.at.UTC()
		c := &candidate{m: Machine{
			Name: strings.ToLower(s.b.Name), Fingerprint: fp, Addr: s.addr, Version: s.b.Version,
			LastSeen: &t, Member: s.member && inGroup && !revoked[fp],
		}}
		if c.m.Member {
			c.probeAddr = s.addr
		}
		cands = append(cands, c)
	}

	var wg sync.WaitGroup
	for _, c := range cands {
		if !c.m.Member || c.probeAddr == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.probe(r.Context(), c)
		}()
	}
	wg.Wait()

	sort.Slice(cands, func(i, j int) bool { return cands[i].m.Name < cands[j].m.Name })
	for _, c := range cands {
		out = append(out, c.m)
	}
	peerapi.WriteJSON(w, http.StatusOK, out)
}

// probe calls Info on a candidate and fills in its online state.
func (a *API) probe(ctx context.Context, c *candidate) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var cl *peerapi.Client
	if c.probeAddr == c.regAddr {
		var err error
		if cl, err = a.o.Pool.Client(c.m.Fingerprint, c.probeAddr); err != nil {
			return
		}
	} else {
		// An unproven address: a throwaway client, so the pooled one for the
		// registry address is not replaced unless this succeeds.
		cl = peerapi.NewPinnedClient(a.o.Trust, c.probeAddr, c.m.Fingerprint)
		defer cl.Close()
	}
	info, err := cl.Info(ctx)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	c.m.Online, c.m.Version, c.m.Addr, c.m.LastSeen = true, info.Version, c.probeAddr, &now
	a.learned(c.m.Name, c.m.Fingerprint, c.probeAddr, info)
}

// probeAddr calls Info at addr with a client that accepts any current group
// member and reports the server's fingerprint and certificate name.
func probeAddr(ctx context.Context, st *trust.State, addr string) (peerapi.Info, string, string, error) {
	c := peerapi.NewClient(st, addr)
	defer c.Close()
	cfg := c.HTTP.Transport.(*http.Transport).TLSClientConfig
	member := cfg.VerifyConnection
	var mu sync.Mutex
	var fp, cn string
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if err := member(cs); err != nil {
			return err
		}
		leaf := cs.PeerCertificates[0]
		mu.Lock()
		defer mu.Unlock()
		pub, ok := leaf.PublicKey.(ed25519.PublicKey)
		if !ok {
			return errors.New("localapi: peer key is not Ed25519")
		}
		fp, cn = identity.Fingerprint(pub), leaf.Subject.CommonName
		return nil
	}
	info, err := c.Info(ctx)
	mu.Lock()
	defer mu.Unlock()
	return info, fp, cn, err
}

func (a *API) handlePeersAdd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Addr string `json:"addr"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Addr) == "" {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, "addr is required")
		return
	}
	if !a.o.Trust.IsMember() {
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeNotMember, "this machine is not in a group yet; create or join one first")
		return
	}
	addr := a.withPort(req.Addr)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	info, fp, cn, err := probeAddr(ctx, a.o.Trust, addr)
	if err != nil {
		writePeerError(w, addr, err)
		return
	}
	if fp == a.o.Trust.Fingerprint() {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, addr+" is this machine")
		return
	}
	name := strings.ToLower(cn)
	if !rpath.ValidName(name) {
		peerapi.WriteError(w, http.StatusBadGateway, peerapi.CodeBadRequest, "the machine at "+addr+" has an invalid name "+strconv.Quote(cn))
		return
	}
	if p, ok := a.registered(fp); ok {
		name = p.Name
	}
	if err := a.o.Peers.Upsert(peers.Peer{Name: name, Fingerprint: fp, Addr: addr, LastSeen: time.Now().UTC()}); err != nil {
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeExists,
			err.Error()+" (if "+name+" was reinstalled, run `rc forget "+name+" --yes` first)")
		return
	}
	a.learned(name, fp, addr, info)
	p, _ := a.registered(fp)
	m := Machine{Name: p.Name, Alias: p.Alias, Fingerprint: fp, Addr: addr, Online: true, Version: info.Version, Member: true}
	if !p.LastSeen.IsZero() {
		m.LastSeen = &p.LastSeen
	}
	peerapi.WriteJSON(w, http.StatusOK, m)
}

func (a *API) handlePeersRename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string `json:"name"`
		Alias string `json:"alias"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	before, _ := a.o.Peers.Resolve(req.Name)
	err := a.o.Peers.Rename(req.Name, req.Alias)
	switch {
	case err == nil:
		p := before
		for _, q := range a.o.Peers.All() {
			if q.Name == before.Name {
				p = q
			}
		}
		peerapi.WriteJSON(w, http.StatusOK, map[string]string{"name": p.Name, "alias": p.Alias})
	case errors.Is(err, peers.ErrUnknownMachine):
		peerapi.WriteError(w, http.StatusNotFound, CodeUnknownMachine, "unknown machine: "+req.Name)
	case errors.Is(err, peers.ErrInvalidName):
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, err.Error())
	default:
		peerapi.WriteError(w, http.StatusConflict, peerapi.CodeExists, err.Error())
	}
}

// handlePeersForget removes a machine from the registry (e.g. one that was
// reinstalled with a new key, so its name can be paired or added again) and
// drops any connection to it. It does not revoke the machine's key.
func (a *API) handlePeersForget(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Machine string `json:"machine"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if a.isSelf(req.Machine) {
		peerapi.WriteError(w, http.StatusBadRequest, peerapi.CodeBadRequest, req.Machine+" is this PC")
		return
	}
	p, err := a.o.Peers.Resolve(req.Machine)
	if err != nil {
		peerapi.WriteError(w, http.StatusNotFound, CodeUnknownMachine, "unknown machine: "+req.Machine)
		return
	}
	if err := a.o.Peers.Remove(p.Name); err != nil {
		peerapi.WriteError(w, http.StatusInternalServerError, peerapi.CodeInternal, err.Error())
		return
	}
	if p.Fingerprint != "" {
		a.o.Pool.Drop(p.Fingerprint)
		a.mu.Lock()
		delete(a.seen, p.Fingerprint)
		delete(a.verified, p.Fingerprint)
		a.mu.Unlock()
	}
	peerapi.WriteJSON(w, http.StatusOK, map[string]string{"name": p.Name, "fingerprint": p.Fingerprint})
}

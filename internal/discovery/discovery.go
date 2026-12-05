// Package discovery implements signed LAN discovery beacons over UDP.
//
// Wire format: JSON Packet{Beacon, Sig}. Sig is an Ed25519 signature over
// json.Marshal(Beacon) (struct field order is fixed, times are normalised to
// UTC), made with the key of the certificate carried in Beacon.Cert. Verifiers
// re-marshal the decoded Beacon, which is deterministic for this struct.
package discovery

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"rigcontrol/internal/identity"
	"rigcontrol/internal/netguard"
)

// Beacon kinds.
const (
	KindAnnounce = "announce"
	KindQuery    = "query"
)

const (
	maxPacket   = 1400
	maxSkew     = 5 * time.Minute
	defaultIntv = 30 * time.Second
	maxFound    = 256
	replyRate   = 20 // replies per second, also the burst
)

var (
	ErrBadSig    = errors.New("discovery: bad signature")
	ErrNotMember = errors.New("discovery: sender is not a member of this group")
	ErrStale     = errors.New("discovery: beacon is stale")
)

// Beacon is the signed payload. Cert is the DER of the sender's current cert.
type Beacon struct {
	Kind        string
	Name        string
	Fingerprint string
	Version     string
	Port        int
	Time        time.Time
	Cert        []byte
	// Nonce is chosen by a querier and echoed in the signed reply.
	Nonce string `json:",omitempty"`
	// Group is the fingerprint of the sender's group CA key ("" when it is in
	// no group) and CA whether the sender holds that CA key. Both are the
	// sender's own claims, for display ("join this group via its main PC").
	// Older nodes send neither; omitempty keeps their signed bytes unchanged.
	Group string `json:",omitempty"`
	CA    bool   `json:",omitempty"`
}

// Packet is the datagram: a Beacon and its signature.
type Packet struct {
	Beacon Beacon
	Sig    []byte
}

func signedBytes(b Beacon) []byte {
	b.Time = b.Time.UTC()
	out, _ := json.Marshal(b)
	return out
}

// Sign signs b with key.
func Sign(b Beacon, key ed25519.PrivateKey) Packet {
	b.Time = b.Time.UTC()
	return Packet{Beacon: b, Sig: ed25519.Sign(key, signedBytes(b))}
}

// Verify checks a packet. A validly signed, fresh beacon from a cert that does
// not chain to caCert (or is revoked) returns the Beacon with ErrNotMember so
// callers can report an unpaired RigControl. A nil caCert (this machine is in
// no group) makes every valid beacon a non-member's.
func Verify(p Packet, caCert *x509.Certificate, revoked map[string]bool, now time.Time) (Beacon, error) {
	b := p.Beacon
	cert, err := x509.ParseCertificate(b.Cert)
	if err != nil {
		return Beacon{}, ErrBadSig
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return Beacon{}, ErrBadSig
	}
	if !strings.EqualFold(b.Name, cert.Subject.CommonName) || b.Port < 1 || b.Port > 65535 {
		return Beacon{}, ErrBadSig
	}
	if b.Fingerprint != identity.Fingerprint(pub) || !ed25519.Verify(pub, signedBytes(b), p.Sig) {
		return Beacon{}, ErrBadSig
	}
	if d := now.Sub(b.Time); d > maxSkew || d < -maxSkew {
		return Beacon{}, ErrStale
	}
	if caCert == nil {
		return b, ErrNotMember
	}
	if err := identity.VerifyMember(cert, caCert, revoked); err != nil {
		return b, ErrNotMember
	}
	return b, nil
}

// Options configures Run and Query.
type Options struct {
	Port int
	// ListenAddr is the host the UDP socket binds to; "" listens on all
	// interfaces (needed to hear LAN broadcasts). Tests use 127.0.0.1.
	ListenAddr string
	Interval   time.Duration // default 30s
	Targets    []string      // host:port; default broadcast addresses
	// Self returns this node's signed announce packet (fresh Time).
	Self func() Packet
	// Key signs query packets (Self().Beacon with Kind "query").
	Key ed25519.PrivateKey
	// CACert is this machine's group CA; nil when it is in no group (every
	// beacon is then a non-member's).
	CACert  *x509.Certificate
	Revoked func() map[string]bool // optional
	// Allow filters packet sources; default netguard.Allowed (private,
	// loopback, link-local).
	Allow func(net.IP) bool
	// OnBeacon is called for validly signed beacons from allowed sources.
	// from and Beacon.Port are unauthenticated hints; identity is the
	// fingerprint (and certificate).
	OnBeacon func(b Beacon, from net.IP, member bool)
}

func (o Options) allow(ip net.IP) bool {
	if o.Allow != nil {
		return o.Allow(ip)
	}
	return netguard.Allowed(ip, nil)
}

// bucket is a simple global token bucket.
type bucket struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func (b *bucket) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.tokens += now.Sub(b.last).Seconds() * replyRate
	b.last = now
	if b.tokens > replyRate {
		b.tokens = replyRate
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// Found is a beacon returned by Query. From and Beacon.Port are
// unauthenticated hints; identity is the fingerprint.
type Found struct {
	Beacon Beacon
	From   net.IP
	Member bool
}

func (o Options) revoked() map[string]bool {
	if o.Revoked == nil {
		return nil
	}
	return o.Revoked()
}

func (o Options) targets() []string {
	if len(o.Targets) > 0 {
		return o.Targets
	}
	return DefaultTargets(o.Port)
}

// DefaultTargets returns 255.255.255.255:port plus the directed broadcast of
// each up, broadcast-capable IPv4 interface.
func DefaultTargets(port int) []string {
	p := strconv.Itoa(port)
	out := []string{net.JoinHostPort("255.255.255.255", p)}
	seen := map[string]bool{out[0]: true}
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := n.IP.To4()
			if ip == nil || len(n.Mask) != net.IPv4len && len(n.Mask) != net.IPv6len {
				continue
			}
			mask := n.Mask
			if len(mask) == net.IPv6len {
				mask = mask[12:]
			}
			bc := make(net.IP, 4)
			for i := range bc {
				bc[i] = ip[i] | ^mask[i]
			}
			t := net.JoinHostPort(bc.String(), p)
			if !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	return out
}

func (o Options) queryPacket(nonce string) Packet {
	b := o.Self().Beacon
	b.Kind = KindQuery
	b.Time = time.Now()
	b.Nonce = nonce
	return Sign(b, o.Key)
}

func (o Options) replyPacket(nonce string) Packet {
	b := o.Self().Beacon
	b.Kind = KindAnnounce
	b.Time = time.Now()
	b.Nonce = nonce
	return Sign(b, o.Key)
}

func send(c net.PacketConn, p Packet, targets []string) {
	data, err := json.Marshal(p)
	if err != nil || len(data) >= maxPacket {
		return
	}
	for _, t := range targets {
		a, err := net.ResolveUDPAddr("udp4", t)
		if err != nil {
			continue
		}
		_, _ = c.WriteTo(data, a)
	}
}

func decode(buf []byte) (Packet, bool) {
	var p Packet
	if len(buf) >= maxPacket || json.Unmarshal(buf, &p) != nil {
		return Packet{}, false
	}
	return p, true
}

func listenBroadcast(addr string) (*net.UDPConn, error) {
	a, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return nil, err
	}
	return net.ListenUDP("udp4", a)
}

// Run announces every Interval, answers queries by unicast, and reports valid
// beacons from others until ctx is cancelled. Every validly signed query from
// an allowed source is answered (rate-limited), from non-members too: a
// machine in no group looks for one to join, and a reply says no more than
// the periodic announcement.
func Run(ctx context.Context, o Options) error {
	if o.Interval <= 0 {
		o.Interval = defaultIntv
	}
	conn, err := listenBroadcast(net.JoinHostPort(o.ListenAddr, strconv.Itoa(o.Port)))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer conn.Close()
	go func() { <-ctx.Done(); conn.Close() }()

	go func() {
		t := time.NewTicker(o.Interval)
		defer t.Stop()
		send(conn, o.Self(), o.targets())
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				send(conn, o.Self(), o.targets())
			}
		}
	}()

	limiter := &bucket{tokens: replyRate, last: time.Now()}
	selfFP := o.Self().Beacon.Fingerprint
	buf := make([]byte, 65536)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			continue // e.g. WSAEMSGSIZE on an oversized datagram
		}
		if !o.allow(from.IP) {
			continue
		}
		p, ok := decode(buf[:n])
		if !ok {
			continue
		}
		b, verr := Verify(p, o.CACert, o.revoked(), time.Now())
		if verr != nil && !errors.Is(verr, ErrNotMember) {
			continue
		}
		if b.Fingerprint == selfFP {
			continue
		}
		member := verr == nil
		if o.OnBeacon != nil {
			o.OnBeacon(b, from.IP, member)
		}
		if b.Kind == KindQuery && limiter.take() {
			send(conn, o.replyPacket(b.Nonce), []string{from.String()})
		}
	}
}

// Query sends one query and collects unicast replies for wait, deduplicated
// by fingerprint. It uses its own ephemeral socket.
func Query(ctx context.Context, o Options, wait time.Duration) ([]Found, error) {
	conn, err := listenBroadcast(net.JoinHostPort(o.ListenAddr, "0"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	nb := make([]byte, 16)
	_, _ = rand.Read(nb)
	nonce := hex.EncodeToString(nb)
	send(conn, o.queryPacket(nonce), o.targets())

	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	go func() { <-ctx.Done(); conn.Close() }()

	self := o.Self().Beacon.Fingerprint
	var res []Found
	seen := map[string]bool{}
	buf := make([]byte, 65536)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return res, nil
			}
			continue
		}
		if !o.allow(from.IP) {
			continue
		}
		p, ok := decode(buf[:n])
		if !ok {
			continue
		}
		b, verr := Verify(p, o.CACert, o.revoked(), time.Now())
		if verr != nil && !errors.Is(verr, ErrNotMember) {
			continue
		}
		if b.Nonce != nonce || b.Fingerprint == self || seen[b.Fingerprint] {
			continue
		}
		seen[b.Fingerprint] = true
		res = append(res, Found{Beacon: b, From: from.IP, Member: verr == nil})
		if len(res) >= maxFound {
			return res, nil
		}
	}
}

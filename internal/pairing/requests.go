package pairing

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// Join requests (spec 7.2): a machine that is in no group asks a host to let
// it in, "Bluetooth-style": both screens show the same six-digit code, the
// owner clicks Allow on the host, then confirms on the joiner, and only then
// is the membership issued.
//
// The code is a short authentication string over the TLS connection that
// carries the request, with commit-then-reveal nonces so that a relay in the
// middle cannot search for TLS values that make its two connections show the
// same code: the joiner commits to its nonce Nj before it sees the host's
// nonce Nh, and the host reveals Nh before it sees Nj. The code is
// SHA-256(exporter ‖ Nj ‖ Nh) reduced to six digits. A relay can still try
// online: it learns the joiner's code, then opens host connections until one
// gives the same code, dropping each before revealing its nonce. Each try is
// a one-in-a-million chance, so the tries are what is limited: the host issues
// at most NoncesPerMinute nonces, pauses join requests for PauseFor after
// MaxAbandoned streams dropped before their reveal within AbandonWindow, and
// the joiner waits only a few seconds for the code after revealing. A relay
// thus gets a handful of tries per join, not a million.

// Join request limits.
const (
	RequestTTL        = 10 * time.Minute // from the request to the joiner's confirmation
	MaxRequests       = 5                // waiting on one host
	MaxRequestsPerIP  = 2                // waiting on one host from one source address
	RequestsPerMinute = 10               // join requests accepted per source address (/64 for IPv6)
	NoncesPerMinute   = 20               // host nonces issued, all sources together
	MaxAbandoned      = 3                // streams dropped after the nonce, before the reveal…
	AbandonWindow     = 10 * time.Minute // …within this long pause join requests…
	PauseFor          = 10 * time.Minute // …for this long
	NonceSize         = 32
)

var (
	ErrTooManyRequests  = errors.New("pairing: too many join requests are waiting")
	ErrTooManyFromIP    = errors.New("pairing: too many join requests from this address are waiting")
	ErrRateLimited      = errors.New("pairing: too many join requests from this address")
	ErrUnknownRequest   = errors.New("pairing: no such join request is waiting")
	ErrAmbiguousRequest = errors.New("pairing: several waiting join requests match")
	ErrNotWaiting       = errors.New("pairing: the join request was already allowed")
	ErrBusy             = errors.New("pairing: too many join requests right now")
	ErrPaused           = errors.New("pairing: join requests are paused")
)

// SourceKey is what limits count per source: the IPv4 address, or the /64
// of an IPv6 address (one host can use a whole /64).
func SourceKey(ip string) string {
	p := net.ParseIP(ip)
	if p == nil || p.To4() != nil {
		return ip
	}
	return p.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

const (
	codeLabel   = "rigcontrol pair code"
	commitLabel = "rigcontrol pair commit\x00"
)

// NewNonce returns NonceSize random bytes.
func NewNonce() []byte {
	b := make([]byte, NonceSize)
	if _, err := rand.Read(b); err != nil {
		panic("pairing: crypto/rand failed: " + err.Error())
	}
	return b
}

// Commit is the joiner's commitment to its nonce.
func Commit(nonce []byte) []byte {
	h := sha256.Sum256(append([]byte(commitLabel), nonce...))
	return h[:]
}

// CheckCommit reports whether nonce is the one committed to.
func CheckCommit(commit, nonce []byte) bool {
	return len(nonce) == NonceSize && hmac.Equal(commit, Commit(nonce))
}

// ChannelCode returns the six-digit code ("482 913") both ends of one TLS 1.3
// connection compute for a join request: SHA-256 over 32 bytes of exported
// keying material (context: the joiner's then the host's fingerprint), the
// joiner's nonce and the host's nonce, its first 8 bytes as a big-endian
// integer modulo one million.
func ChannelCode(cs tls.ConnectionState, joinerFP, hostFP string, joinerNonce, hostNonce []byte) (string, error) {
	if cs.Version != tls.VersionTLS13 {
		return "", errors.New("pairing: join requests need TLS 1.3")
	}
	if len(joinerNonce) != NonceSize || len(hostNonce) != NonceSize {
		return "", errors.New("pairing: bad nonce")
	}
	km, err := cs.ExportKeyingMaterial(codeLabel, []byte(joinerFP+hostFP), 32)
	if err != nil {
		return "", err
	}
	return codeOf(km, joinerNonce, hostNonce), nil
}

func codeOf(km, joinerNonce, hostNonce []byte) string {
	h := sha256.New()
	h.Write(km)
	h.Write(joinerNonce)
	h.Write(hostNonce)
	n := binary.BigEndian.Uint64(h.Sum(nil)[:8]) % 1_000_000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

// SameCode compares codes typed or shown with or without the space.
func SameCode(a, b string) bool {
	strip := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), " ", "") }
	return a != "" && hmac.Equal([]byte(strip(a)), []byte(strip(b)))
}

// Outcome is a join request's fate.
type Outcome string

const (
	Allowed  Outcome = "allowed" // the host's owner allowed; the joiner confirms next
	Denied   Outcome = "denied"
	Expired  Outcome = "expired"
	Replaced Outcome = "replaced" // the same joiner asked again
)

// Request states.
const (
	StateWaiting  = "waiting"  // for the host's owner
	StateApproved = "approved" // allowed; waiting for the joiner's confirmation
)

// Request is a pending join request.
type Request struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	IP          string    `json:"ip"`
	Code        string    `json:"code"`
	Expires     time.Time `json:"expires"`
	State       string    `json:"state"`

	seq uint64
}

// Decision is what the request's stream is told: Allowed once (the request
// stays pending, approved), then at most one ending outcome.
type Decision struct {
	Outcome Outcome
}

type pendingReq struct {
	req Request
	ch  chan Decision // buffered 2: Allowed, then one ending
}

// Requests holds the pending join requests of one host in memory. It is safe
// for concurrent use.
type Requests struct {
	now func() time.Time

	mu          sync.Mutex
	seq         uint64
	pending     map[string]*pendingReq // by id
	hits        map[string][]time.Time // request times by SourceKey
	nonces      []time.Time            // host nonces issued in the last minute
	abandoned   []time.Time            // streams dropped before their reveal
	pausedUntil time.Time
}

// NewRequests returns an empty set using now as its clock.
func NewRequests(now func() time.Time) *Requests {
	return &Requests{now: now, pending: map[string]*pendingReq{}, hits: map[string][]time.Time{}}
}

// Attempt counts one join request from ip and fails with ErrPaused while
// join requests are paused, ErrRateLimited when ip's source (SourceKey) made
// RequestsPerMinute of them in the last minute.
func (rs *Requests) Attempt(ip string) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.now()
	if now.Before(rs.pausedUntil) {
		return ErrPaused
	}
	ip = SourceKey(ip)
	for k, ts := range rs.hits {
		kept := ts[:0]
		for _, t := range ts {
			if now.Sub(t) < time.Minute {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(rs.hits, k)
		} else {
			rs.hits[k] = kept
		}
	}
	if len(rs.hits[ip]) >= RequestsPerMinute {
		return ErrRateLimited
	}
	rs.hits[ip] = append(rs.hits[ip], now)
	return nil
}

// IssueNonce counts one host nonce about to be sent. It fails with ErrPaused
// while join requests are paused and with ErrBusy when NoncesPerMinute were
// issued in the last minute.
func (rs *Requests) IssueNonce() error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.now()
	if now.Before(rs.pausedUntil) {
		return ErrPaused
	}
	rs.nonces = within(rs.nonces, now, time.Minute)
	if len(rs.nonces) >= NoncesPerMinute {
		return ErrBusy
	}
	rs.nonces = append(rs.nonces, now)
	return nil
}

// Abandoned counts a stream that ended after its nonce, before the joiner's
// reveal (what a relay trying codes does). It reports true when this one
// paused join requests (MaxAbandoned within AbandonWindow).
func (rs *Requests) Abandoned() bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.now()
	rs.abandoned = append(within(rs.abandoned, now, AbandonWindow), now)
	if len(rs.abandoned) < MaxAbandoned || now.Before(rs.pausedUntil) {
		return false
	}
	rs.pausedUntil = now.Add(PauseFor)
	rs.abandoned = nil
	return true
}

// PausedUntil is when paused join requests resume (zero when not paused).
func (rs *Requests) PausedUntil() time.Time {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if !rs.now().Before(rs.pausedUntil) {
		return time.Time{}
	}
	return rs.pausedUntil
}

// within keeps the times less than d before now.
func within(ts []time.Time, now time.Time, d time.Duration) []time.Time {
	kept := ts[:0]
	for _, t := range ts {
		if now.Sub(t) < d {
			kept = append(kept, t)
		}
	}
	return kept
}

// Room reports whether a request from fingerprint fp at ip could be added
// now (Add checks again).
func (rs *Requests) Room(fp, ip string) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
	return rs.room(fp, ip)
}

func (rs *Requests) room(fp, ip string) error {
	total, fromIP := 0, 0
	ip = SourceKey(ip)
	for _, p := range rs.pending {
		if p.req.Fingerprint == fp {
			continue // would be replaced
		}
		total++
		if SourceKey(p.req.IP) == ip {
			fromIP++
		}
	}
	switch {
	case total >= MaxRequests:
		return ErrTooManyRequests
	case fromIP >= MaxRequestsPerIP:
		return ErrTooManyFromIP
	}
	return nil
}

// Add records r (Name, Fingerprint, IP, Code) as waiting, with a new ID and
// an expiry RequestTTL from now. A request pending from the same fingerprint
// is replaced (told Replaced). It fails with ErrTooManyRequests when
// MaxRequests others are pending, ErrTooManyFromIP when MaxRequestsPerIP
// others from r.IP are. The channel receives the decisions.
func (rs *Requests) Add(r Request) (Request, <-chan Decision, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
	if err := rs.room(r.Fingerprint, r.IP); err != nil {
		return Request{}, nil, err
	}
	for id, p := range rs.pending {
		if p.req.Fingerprint == r.Fingerprint {
			rs.end(id, Replaced)
		}
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic("pairing: crypto/rand failed: " + err.Error())
	}
	rs.seq++
	r.ID = hex.EncodeToString(id[:])
	r.Expires = rs.now().Add(RequestTTL)
	r.State = StateWaiting
	r.seq = rs.seq
	p := &pendingReq{req: r, ch: make(chan Decision, 2)}
	rs.pending[r.ID] = p
	return r, p.ch, nil
}

// List returns the pending requests, oldest first.
func (rs *Requests) List() []Request {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
	out := make([]Request, 0, len(rs.pending))
	for _, p := range rs.pending {
		out = append(out, p.req)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out
}

// Find returns the pending request whose ID or fingerprint is key, or else
// the only one whose name is key (case-insensitive).
func (rs *Requests) Find(key string) (Request, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
	if p, ok := rs.pending[key]; ok {
		return p.req, nil
	}
	var byName []Request
	for _, p := range rs.pending {
		if p.req.Fingerprint == key {
			return p.req, nil
		}
		if strings.EqualFold(p.req.Name, key) {
			byName = append(byName, p.req)
		}
	}
	switch len(byName) {
	case 0:
		return Request{}, ErrUnknownRequest
	case 1:
		return byName[0], nil
	}
	return Request{}, ErrAmbiguousRequest
}

// Approve marks the waiting request id approved and tells its stream
// Allowed. The request stays pending until the stream ends it.
func (rs *Requests) Approve(id string) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
	p, ok := rs.pending[id]
	if !ok {
		return ErrUnknownRequest
	}
	if p.req.State != StateWaiting {
		return ErrNotWaiting
	}
	p.req.State = StateApproved
	p.ch <- Decision{Outcome: Allowed}
	return nil
}

// Deny ends the pending request id with Denied.
func (rs *Requests) Deny(id string) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
	if _, ok := rs.pending[id]; !ok {
		return ErrUnknownRequest
	}
	rs.end(id, Denied)
	return nil
}

// Remove drops request id without telling it anything (its stream ended
// it). It reports false when id was no longer pending: then an ending
// decision has been delivered to its channel.
func (rs *Requests) Remove(id string) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if _, ok := rs.pending[id]; !ok {
		return false
	}
	delete(rs.pending, id)
	return true
}

// Sweep ends every request whose time is up with Expired. Every other method
// sweeps too; the waiting side calls it from a timer.
func (rs *Requests) Sweep() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
}

// sweep ends expired requests. Caller holds rs.mu.
func (rs *Requests) sweep() {
	now := rs.now()
	for id, p := range rs.pending {
		if !now.Before(p.req.Expires) {
			rs.end(id, Expired)
		}
	}
}

// end removes id and tells it o. Caller holds rs.mu. The channel never
// blocks: it holds at most Allowed and this one ending.
func (rs *Requests) end(id string, o Outcome) {
	p := rs.pending[id]
	delete(rs.pending, id)
	p.ch <- Decision{Outcome: o}
}

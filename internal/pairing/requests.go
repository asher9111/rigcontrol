package pairing

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Join requests (spec 7.2): a machine that is in no group asks a host to let
// it in; the owner approves on the host after checking that both screens show
// the same six-digit code. The code is derived from the TLS connection that
// carries the request, so it binds both certificates and the handshake: a
// relay in the middle terminates two TLS connections and the two screens show
// different codes.

// Join request limits.
const (
	RequestTTL        = 10 * time.Minute
	MaxRequests       = 5  // pending on one host
	RequestsPerMinute = 10 // join requests accepted per source address
)

var (
	ErrTooManyRequests  = errors.New("pairing: too many join requests are waiting")
	ErrRateLimited      = errors.New("pairing: too many join requests from this address")
	ErrUnknownRequest   = errors.New("pairing: no such join request is waiting")
	ErrAmbiguousRequest = errors.New("pairing: several waiting join requests match")
)

// codeLabel is the TLS exporter label of the join-request code.
const codeLabel = "rigcontrol pair code"

// ChannelCode returns the six-digit code ("482 913") both ends of one TLS 1.3
// connection compute for a join request: 8 bytes of exported keying material
// (context: the joiner's then the host's fingerprint) as a big-endian integer
// modulo one million.
func ChannelCode(cs tls.ConnectionState, joinerFP, hostFP string) (string, error) {
	if cs.Version != tls.VersionTLS13 {
		return "", errors.New("pairing: join requests need TLS 1.3")
	}
	km, err := cs.ExportKeyingMaterial(codeLabel, []byte(joinerFP+hostFP), 8)
	if err != nil {
		return "", err
	}
	n := binary.BigEndian.Uint64(km) % 1_000_000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000), nil
}

// Outcome ends a join request.
type Outcome string

const (
	Allowed  Outcome = "allowed"
	Denied   Outcome = "denied"
	Expired  Outcome = "expired"
	Replaced Outcome = "replaced" // the same joiner asked again
)

// Request is a waiting join request.
type Request struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	IP          string    `json:"ip"`
	Code        string    `json:"code"`
	Expires     time.Time `json:"expires"`

	created time.Time
	seq     uint64
}

// Decision is what the waiting request is told.
type Decision struct {
	Outcome Outcome
	// Done, when non-nil (Allowed), receives the result of admitting the
	// joiner exactly once: nil once the membership was sent.
	Done chan<- error
}

type pendingReq struct {
	req Request
	ch  chan Decision // buffered 1; receives exactly one Decision
}

// Requests holds the waiting join requests of one host in memory. It is safe
// for concurrent use.
type Requests struct {
	now func() time.Time

	mu      sync.Mutex
	seq     uint64
	pending map[string]*pendingReq // by id
	hits    map[string][]time.Time // request times by source address
}

// NewRequests returns an empty set using now as its clock.
func NewRequests(now func() time.Time) *Requests {
	return &Requests{now: now, pending: map[string]*pendingReq{}, hits: map[string][]time.Time{}}
}

// Attempt counts one join request from ip and fails with ErrRateLimited when
// ip made RequestsPerMinute of them in the last minute.
func (rs *Requests) Attempt(ip string) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.now()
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

// Add records r (Name, Fingerprint, IP, Code) as waiting, with a new ID and
// an expiry RequestTTL from now. A request already waiting from the same
// fingerprint is replaced (told Replaced). It fails with ErrTooManyRequests
// when MaxRequests others are waiting. The channel receives the decision.
func (rs *Requests) Add(r Request) (Request, <-chan Decision, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
	for id, p := range rs.pending {
		if p.req.Fingerprint == r.Fingerprint {
			rs.deliver(id, Decision{Outcome: Replaced})
		}
	}
	if len(rs.pending) >= MaxRequests {
		return Request{}, nil, ErrTooManyRequests
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic("pairing: crypto/rand failed: " + err.Error())
	}
	rs.seq++
	r.ID = hex.EncodeToString(id[:])
	r.created = rs.now()
	r.Expires = r.created.Add(RequestTTL)
	r.seq = rs.seq
	p := &pendingReq{req: r, ch: make(chan Decision, 1)}
	rs.pending[r.ID] = p
	return r, p.ch, nil
}

// List returns the waiting requests, oldest first.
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

// Find returns the waiting request whose ID or fingerprint is key, or else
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

// Decide ends the waiting request id with d.
func (rs *Requests) Decide(id string, d Decision) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.sweep()
	if _, ok := rs.pending[id]; !ok {
		return ErrUnknownRequest
	}
	rs.deliver(id, d)
	return nil
}

// Remove drops request id without telling it anything (its joiner went
// away). It reports false when id was no longer waiting: then a decision has
// been delivered to its channel.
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
			rs.deliver(id, Decision{Outcome: Expired})
		}
	}
}

// deliver removes id and hands it d. Caller holds rs.mu.
func (rs *Requests) deliver(id string, d Decision) {
	p := rs.pending[id]
	delete(rs.pending, id)
	p.ch <- d // buffered; each request gets exactly one decision
}

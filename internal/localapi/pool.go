package localapi

import (
	"errors"
	"fmt"
	"slices"
	"sync"

	"rigcontrol/internal/identity"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/trust"
)

// ErrPoolClosed is returned by Pool.Client after Close.
var ErrPoolClosed = errors.New("localapi: client pool closed")

// Pool keeps one peer API client per machine fingerprint, pinned to that
// fingerprint, so connections are reused and no client leaks. A client is
// replaced (and the old one closed) when the machine's address changes.
//
// The peer's certificate is only checked when a connection is made, so the
// pool refuses revoked fingerprints itself and Reset drops every client when
// the group changes.
type Pool struct {
	st *trust.State

	mu      sync.Mutex
	clients map[string]pooled // by fingerprint
	closed  bool
}

type pooled struct {
	addr string
	c    *peerapi.Client
}

// NewPool returns an empty pool that dials with st's identity.
func NewPool(st *trust.State) *Pool {
	return &Pool{st: st, clients: map[string]pooled{}}
}

// Client returns the client for the machine with fingerprint fp at addr. It
// does no network I/O; connections are made on first use and refused unless
// the server presents fp's key and is a current group member.
func (p *Pool) Client(fp, addr string) (*peerapi.Client, error) {
	if fp == "" || addr == "" {
		return nil, errors.New("localapi: machine has no known fingerprint or address")
	}
	revoked := slices.Contains(p.st.Revocations().Fingerprints, fp)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if e, ok := p.clients[fp]; ok {
		if e.addr == addr && !revoked {
			return e.c, nil
		}
		e.c.Close()
		delete(p.clients, fp)
	}
	if revoked {
		return nil, fmt.Errorf("%w: %s", identity.ErrRevoked, fp)
	}
	c := peerapi.NewPinnedClient(p.st, addr, fp)
	p.clients[fp] = pooled{addr: addr, c: c}
	return c, nil
}

// Drop closes and forgets the client for fingerprint fp, if any.
func (p *Pool) Drop(fp string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.clients[fp]; ok {
		e.c.Close()
		delete(p.clients, fp)
	}
}

// Reset drops every client (after a group change); new ones are made on
// demand.
func (p *Pool) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for fp, e := range p.clients {
		e.c.Close()
		delete(p.clients, fp)
	}
}

// Close releases every client; later Client calls fail.
func (p *Pool) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.Reset()
}

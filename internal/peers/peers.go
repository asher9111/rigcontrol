// Package peers keeps the registry of known machines (peers.json).
package peers

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rigcontrol/internal/rpath"
)

// ErrUnknownMachine is returned when no peer matches a name or alias.
var ErrUnknownMachine = errors.New("unknown machine")

// ErrInvalidName is returned when a name or alias cannot be addressed as
// name:path (see rpath.ValidName).
var ErrInvalidName = errors.New("invalid machine name")

func checkName(kind, s string) error {
	if !rpath.ValidName(s) {
		return fmt.Errorf("%w: %s %q must be 2-63 letters, digits or '-', not starting with '-'", ErrInvalidName, kind, s)
	}
	return nil
}

// Peer is a known machine. Name and Alias are stored lower-case.
type Peer struct {
	Name        string    `json:"name"`
	Alias       string    `json:"alias,omitempty"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Addr        string    `json:"addr,omitempty"`
	LastSeen    time.Time `json:"last_seen,omitempty"`
	// CAHolder records that this node gave the machine the group CA key
	// (promote). Upsert never clears it.
	CAHolder bool `json:"ca_holder,omitempty"`
}

// Registry is a mutex-guarded, file-backed peer list.
type Registry struct {
	mu    sync.Mutex
	path  string
	peers []Peer
}

// Load reads dir/peers.json. A missing file yields an empty registry.
func Load(dir string) (*Registry, error) {
	r := &Registry{path: filepath.Join(dir, "peers.json")}
	b, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &r.peers); err != nil {
		return nil, fmt.Errorf("parse %s: %w", r.path, err)
	}
	return r, nil
}

func norm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// save writes peers atomically (temp file + rename).
func (r *Registry) save(peers []Peer) error {
	if peers == nil {
		peers = []Peer{}
	}
	b, err := json.MarshalIndent(peers, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(r.path), "peers.json.tmp*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), r.path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// commit saves next and, only on success, makes it the live list.
func (r *Registry) commit(next []Peer) error {
	if err := r.save(next); err != nil {
		return err
	}
	r.peers = next
	return nil
}

func (r *Registry) clone() []Peer { return append([]Peer(nil), r.peers...) }

// find returns the index of the peer whose name or alias equals q, or -1.
func find(peers []Peer, q string) int {
	q = norm(q)
	if q == "" {
		return -1
	}
	for i, p := range peers {
		if p.Name == q || (p.Alias != "" && p.Alias == q) {
			return i
		}
	}
	return -1
}

// clash reports whether label is the name or alias of any peer except skip.
func clash(peers []Peer, label string, skip int) bool {
	for i, p := range peers {
		if i != skip && (p.Name == label || (p.Alias != "" && p.Alias == label)) {
			return true
		}
	}
	return false
}

// Upsert adds or updates a peer, keyed by Fingerprint when non-empty (so a
// machine that changes its name keeps its entry and alias), else by Name.
func (r *Registry) Upsert(p Peer) error {
	p.Name, p.Alias = norm(p.Name), norm(p.Alias)
	if err := checkName("name", p.Name); err != nil {
		return err
	}
	if p.Alias != "" {
		if err := checkName("alias", p.Alias); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	next := r.clone()
	idx := -1
	if p.Fingerprint != "" {
		for i, q := range next {
			if q.Fingerprint == p.Fingerprint {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		for i, q := range next {
			if q.Name == p.Name && (p.Fingerprint == "" || q.Fingerprint == "") {
				idx = i
				break
			}
		}
	}
	if clash(next, p.Name, idx) {
		return fmt.Errorf("name %q already used by another peer", p.Name)
	}
	if idx < 0 {
		if p.Alias != "" && (clash(next, p.Alias, -1) || p.Alias == p.Name) {
			return fmt.Errorf("alias %q already in use", p.Alias)
		}
		next = append(next, p)
		return r.commit(next)
	}
	cur := next[idx]
	cur.Name = p.Name
	if p.Fingerprint != "" {
		cur.Fingerprint = p.Fingerprint
	}
	if p.Addr != "" {
		cur.Addr = p.Addr
	}
	if !p.LastSeen.IsZero() {
		cur.LastSeen = p.LastSeen
	}
	cur.CAHolder = cur.CAHolder || p.CAHolder
	if p.Alias != "" {
		if clash(next, p.Alias, idx) || p.Alias == cur.Name {
			return fmt.Errorf("alias %q already in use", p.Alias)
		}
		cur.Alias = p.Alias
	}
	if cur.Alias == cur.Name {
		cur.Alias = ""
	}
	if clash(next, cur.Name, idx) {
		return fmt.Errorf("name %q already used by another peer", cur.Name)
	}
	next[idx] = cur
	return r.commit(next)
}

// Resolve finds a peer by name or alias, case-insensitively.
func (r *Registry) Resolve(nameOrAlias string) (Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := find(r.peers, nameOrAlias)
	if i < 0 {
		return Peer{}, fmt.Errorf("%w: %s", ErrUnknownMachine, nameOrAlias)
	}
	return r.peers[i], nil
}

// Rename sets the alias of the peer identified by name (or its current alias).
// The alias must not equal any other peer's name or alias; "" clears it.
func (r *Registry) Rename(name, alias string) error {
	alias = norm(alias)
	if alias != "" {
		if err := checkName("alias", alias); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	i := find(r.peers, name)
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrUnknownMachine, name)
	}
	if alias != "" && clash(r.peers, alias, i) {
		return fmt.Errorf("alias %q already in use", alias)
	}
	next := r.clone()
	if alias == next[i].Name {
		alias = ""
	}
	next[i].Alias = alias
	return r.commit(next)
}

// ByFingerprint finds the peer with key fingerprint fp.
func (r *Registry) ByFingerprint(fp string) (Peer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fp == "" {
		return Peer{}, false
	}
	for _, p := range r.peers {
		if p.Fingerprint == fp {
			return p, true
		}
	}
	return Peer{}, false
}

// All returns a copy of the peers.
func (r *Registry) All() []Peer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clone()
}

// Remove deletes the peer with the given name (or alias).
func (r *Registry) Remove(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := find(r.peers, name)
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrUnknownMachine, name)
	}
	next := append(r.clone()[:i], r.peers[i+1:]...)
	return r.commit(next)
}

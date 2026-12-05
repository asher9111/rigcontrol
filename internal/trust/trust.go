// Package trust holds a machine's household-group state: its identity, the
// group CA certificate (and key, on the CA holder) and the signed revocation
// list. All state is persisted atomically in one directory.
package trust

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"rigcontrol/internal/identity"
)

var (
	// ErrAlreadyInGroup means the machine already belongs to a group.
	ErrAlreadyInGroup = errors.New("trust: already in a group")
	// ErrNotCAHolder means the operation needs the group CA key.
	ErrNotCAHolder = errors.New("trust: this machine does not hold the group CA key")
)

const revocationsFile = "revocations.json"

// RevocationList is a CA-signed set of revoked key fingerprints. Version only
// ever increases; the signature covers Version and the sorted Fingerprints.
type RevocationList struct {
	Version      int      `json:"version"`
	Fingerprints []string `json:"fingerprints"`
	Sig          []byte   `json:"sig"`
}

func (rl RevocationList) canonical() []byte {
	fps := append([]string{}, rl.Fingerprints...)
	sort.Strings(fps)
	b, _ := json.Marshal(struct {
		Version      int      `json:"version"`
		Fingerprints []string `json:"fingerprints"`
	}{rl.Version, fps})
	return b
}

// Digest is the hex SHA-256 of the sorted fingerprints (each followed by a
// newline), independent of order and version. Peers compare it with the
// version to notice lists that diverged at the same version.
func (rl RevocationList) Digest() string {
	fps := append([]string{}, rl.Fingerprints...)
	sort.Strings(fps)
	h := sha256.New()
	for _, f := range fps {
		h.Write([]byte(f))
		h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Sign sorts the fingerprints and signs the list with the CA key.
func (rl *RevocationList) Sign(caKey ed25519.PrivateKey) {
	if rl.Fingerprints == nil {
		rl.Fingerprints = []string{}
	}
	sort.Strings(rl.Fingerprints)
	rl.Sig = ed25519.Sign(caKey, rl.canonical())
}

// Verify checks the signature against the CA certificate.
func (rl RevocationList) Verify(caCert *x509.Certificate) error {
	pub, ok := caCert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return errors.New("trust: CA key is not Ed25519")
	}
	if !ed25519.Verify(pub, rl.canonical(), rl.Sig) {
		return errors.New("trust: revocation list signature invalid")
	}
	return nil
}

func (rl RevocationList) clone() RevocationList {
	rl.Fingerprints = append([]string{}, rl.Fingerprints...)
	rl.Sig = append([]byte(nil), rl.Sig...)
	return rl
}

func (rl RevocationList) set() map[string]bool {
	m := make(map[string]bool, len(rl.Fingerprints))
	for _, f := range rl.Fingerprints {
		m[f] = true
	}
	return m
}

// State is a machine's trust state. It is safe for concurrent use.
type State struct {
	mu  sync.RWMutex
	dir string
	id  *identity.Identity
	ca  *identity.CA // nil until the machine is in a group; Key nil unless holder
	rl  RevocationList
}

// Load reads the state in dir, generating an identity named name on first run.
func Load(dir, name string) (*State, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &State{dir: dir, rl: RevocationList{Fingerprints: []string{}}}
	id, err := identity.LoadIdentity(dir)
	switch {
	case err == nil:
		s.id = id
	case errors.Is(err, os.ErrNotExist):
		if id, err = identity.Generate(name); err != nil {
			return nil, err
		}
		s.id = id
		if err := s.saveIdentity(); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	ca, err := identity.LoadCA(dir)
	switch {
	case err == nil:
		s.ca = ca
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	default:
		return nil, err
	}
	if s.ca.Key != nil {
		if err := checkCAKey(s.ca.Key, s.ca.Cert); err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, revocationsFile))
	switch {
	case err == nil:
		var rl RevocationList
		if err := json.Unmarshal(data, &rl); err != nil {
			return nil, fmt.Errorf("trust: %s: %w", revocationsFile, err)
		}
		if err := rl.Verify(s.ca.Cert); err != nil {
			return nil, fmt.Errorf("trust: %s: %w", revocationsFile, err)
		}
		s.rl = rl.clone()
	case errors.Is(err, os.ErrNotExist):
		// Fail closed: treating a lost list as empty would trust revoked
		// machines again (or make a holder mint a list peers would ignore).
		return nil, fmt.Errorf("trust: %s is missing although the machine is in a group", revocationsFile)
	default:
		return nil, err
	}
	return s, nil
}

// Identity returns the machine identity (key and current certificate).
func (s *State) Identity() *identity.Identity {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return &identity.Identity{Key: s.id.Key, Cert: s.id.Cert}
}

// Fingerprint is this machine's key fingerprint.
func (s *State) Fingerprint() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return identity.Fingerprint(s.id.Key.Public().(ed25519.PublicKey))
}

// CACert returns the group CA certificate, or nil when not in a group.
func (s *State) CACert() *x509.Certificate {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ca == nil {
		return nil
	}
	return s.ca.Cert
}

// GroupFingerprint is the fingerprint of the group CA key ("" when not in a
// group); discovery announces it.
func (s *State) GroupFingerprint() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ca == nil {
		return ""
	}
	pub, ok := s.ca.Cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return ""
	}
	return identity.Fingerprint(pub)
}

// IsMember reports whether the machine belongs to a group.
func (s *State) IsMember() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ca != nil
}

// IsCAHolder reports whether the machine holds the group CA key.
func (s *State) IsCAHolder() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.holder()
}

func (s *State) holder() bool { return s.ca != nil && s.ca.Key != nil }

// CreateGroup creates a new group with this machine as CA holder and first
// member. It fails with ErrAlreadyInGroup unless force is set.
func (s *State) CreateGroup(group string, force bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ca != nil && !force {
		return ErrAlreadyInGroup
	}
	ca, err := identity.NewCA(group)
	if err != nil {
		return err
	}
	return s.installOwnCA(ca)
}

// Rekey replaces the group CA, re-signs this machine and resets revocations.
// Every other member is rejected until it rejoins.
func (s *State) Rekey() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.holder() {
		return ErrNotCAHolder
	}
	ca, err := identity.NewCA(s.ca.Cert.Subject.CommonName)
	if err != nil {
		return err
	}
	return s.installOwnCA(ca)
}

// installOwnCA adopts ca as the group CA: signs our own member cert, starts a
// fresh revocation list and persists everything. Caller holds s.mu.
func (s *State) installOwnCA(ca *identity.CA) error {
	cert, err := ca.SignMember(s.id.Key.Public().(ed25519.PublicKey), s.id.Cert.Subject.CommonName)
	if err != nil {
		return err
	}
	rl := RevocationList{Version: 1, Fingerprints: []string{}}
	rl.Sign(ca.Key)
	if err := s.persist(ca, cert, rl); err != nil {
		return err
	}
	s.ca, s.id.Cert, s.rl = ca, cert, rl
	return nil
}

// SignJoiner issues a member certificate for a joining machine.
func (s *State) SignJoiner(pub ed25519.PublicKey, name string) (*x509.Certificate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.holder() {
		return nil, ErrNotCAHolder
	}
	return s.ca.SignMember(pub, name)
}

// AcceptMembership installs the member certificate, CA certificate and
// revocation list handed out by the CA holder. Nothing changes on error.
// Joining a different CA discards any CA key held for the previous group.
func (s *State) AcceptMembership(memberCert, caCert *x509.Certificate, rl RevocationList) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !caCert.IsCA {
		return fmt.Errorf("%w: CA certificate is not a CA", identity.ErrNotMember)
	}
	if err := rl.Verify(caCert); err != nil {
		return err
	}
	if err := verifyMember(memberCert, caCert, rl.set()); err != nil {
		return err
	}
	mine, _ := memberCert.PublicKey.(ed25519.PublicKey)
	if !mine.Equal(s.id.Key.Public()) {
		return errors.New("trust: member certificate is for a different key")
	}
	ca := &identity.CA{Cert: caCert}
	if s.ca != nil && s.ca.Cert.Equal(caCert) {
		if rl.Version < s.rl.Version {
			return fmt.Errorf("trust: refusing to roll back revocation list from version %d to %d", s.rl.Version, rl.Version)
		}
		ca.Key = s.ca.Key
	}
	rl = rl.clone()
	if err := s.persist(ca, memberCert, rl); err != nil {
		return err
	}
	s.ca, s.id.Cert, s.rl = ca, memberCert, rl
	return nil
}

// CAKey returns a copy of the group CA private key, or ErrNotCAHolder. It is
// only for promoting another member; never log or persist the result.
func (s *State) CAKey() (ed25519.PrivateKey, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.holder() {
		return nil, ErrNotCAHolder
	}
	return append(ed25519.PrivateKey(nil), s.ca.Key...), nil
}

// AcceptCAKey promotes this member to CA holder. The key must match the CA
// certificate.
func (s *State) AcceptCAKey(key ed25519.PrivateKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ca == nil {
		return identity.ErrNotMember
	}
	if err := checkCAKey(key, s.ca.Cert); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(s.dir, "ca.key"), encodeKey(key), 0o600); err != nil {
		return err
	}
	s.ca = &identity.CA{Cert: s.ca.Cert, Key: key}
	return nil
}

// Revoke adds fp to the revocation list, bumps its version and re-signs it.
// A machine cannot revoke itself.
func (s *State) Revoke(fp string) (RevocationList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.holder() {
		return RevocationList{}, ErrNotCAHolder
	}
	if fp == identity.Fingerprint(s.id.Key.Public().(ed25519.PublicKey)) {
		return RevocationList{}, errors.New("trust: refusing to revoke this machine's own key")
	}
	if s.rl.set()[fp] {
		return s.rl.clone(), nil
	}
	next := s.rl.clone()
	next.Version++
	next.Fingerprints = append(next.Fingerprints, fp)
	next.Sign(s.ca.Key)
	if err := writeAtomic(filepath.Join(s.dir, revocationsFile), encodeRL(next), 0o644); err != nil {
		return RevocationList{}, err
	}
	s.rl = next
	return next.clone(), nil
}

// RevocationUpdate says what ApplyRevocations did with a received list.
type RevocationUpdate int

const (
	// RevocationsUnchanged: the received list adds nothing (not newer, or
	// already covered by the local list).
	RevocationsUnchanged RevocationUpdate = iota
	// RevocationsAdopted: the received list was newer and a superset of the
	// local one, and is now the local list as received.
	RevocationsAdopted
	// RevocationsMerged: CA holder only. The lists diverged, so the union was
	// signed as a new version above both; the caller should gossip it.
	RevocationsMerged
	// RevocationsDiverged: non-holder only. The received list is newer but
	// lacks local fingerprints; it was ignored until a holder merges both.
	RevocationsDiverged
)

func (u RevocationUpdate) String() string {
	switch u {
	case RevocationsUnchanged:
		return "unchanged"
	case RevocationsAdopted:
		return "adopted"
	case RevocationsMerged:
		return "merged"
	case RevocationsDiverged:
		return "diverged"
	}
	return fmt.Sprintf("RevocationUpdate(%d)", int(u))
}

// ApplyRevocations folds a received list into the local one. Revocations are
// additive: a fingerprint, once revoked, is never dropped (un-revoking needs
// a rekey). The signature must verify (else an error). Then:
//   - a newer list that is a superset of the local one is adopted as is;
//   - on a CA holder, a list carrying fingerprints the local one lacks (any
//     version), or a newer list lacking local ones, is merged: the union is
//     signed as max(local, received)+1 and persisted (RevocationsMerged);
//   - on a non-holder, a newer list lacking local fingerprints is ignored
//     (RevocationsDiverged);
//   - anything else is RevocationsUnchanged.
func (s *State) ApplyRevocations(rl RevocationList) (RevocationUpdate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ca == nil {
		return RevocationsUnchanged, identity.ErrNotMember
	}
	if err := rl.Verify(s.ca.Cert); err != nil {
		return RevocationsUnchanged, err
	}
	local, received := s.rl.set(), rl.set()
	superset := true // received ⊇ local
	for f := range local {
		if !received[f] {
			superset = false
			break
		}
	}
	extra := false // received has fingerprints local lacks
	for f := range received {
		if !local[f] {
			extra = true
			break
		}
	}
	newer := rl.Version > s.rl.Version
	var next RevocationList
	var result RevocationUpdate
	switch {
	case newer && superset:
		next, result = rl.clone(), RevocationsAdopted
	case s.holder() && (extra || newer):
		next = RevocationList{Version: max(s.rl.Version, rl.Version) + 1}
		for f := range local {
			received[f] = true
		}
		for f := range received {
			next.Fingerprints = append(next.Fingerprints, f)
		}
		next.Sign(s.ca.Key)
		result = RevocationsMerged
	case newer:
		return RevocationsDiverged, nil
	default:
		return RevocationsUnchanged, nil
	}
	if err := writeAtomic(filepath.Join(s.dir, revocationsFile), encodeRL(next), 0o644); err != nil {
		return RevocationsUnchanged, err
	}
	s.rl = next
	return result, nil
}

// Revocations returns a copy of the current revocation list.
func (s *State) Revocations() RevocationList {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rl.clone()
}

// VerifyPeer accepts cert only if it is a non-CA member certificate of this
// group whose key is not revoked.
func (s *State) VerifyPeer(cert *x509.Certificate) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ca == nil {
		return fmt.Errorf("%w: this machine is not in a group", identity.ErrNotMember)
	}
	return verifyMember(cert, s.ca.Cert, s.rl.set())
}

func verifyMember(cert, caCert *x509.Certificate, revoked map[string]bool) error {
	if cert.IsCA {
		return fmt.Errorf("%w: CA certificates are not valid peers", identity.ErrNotMember)
	}
	return identity.VerifyMember(cert, caCert, revoked)
}

// persist writes the full state for ca/cert/rl. The identity cert is written
// last so a crash never leaves a member cert without its CA. Caller holds s.mu.
func (s *State) persist(ca *identity.CA, cert *x509.Certificate, rl RevocationList) error {
	// The list goes first: a crash must never leave ca.crt without a list
	// (Load fails closed on that). A crash between files leaves a mismatched
	// set that Load also rejects.
	if err := writeAtomic(filepath.Join(s.dir, revocationsFile), encodeRL(rl), 0o644); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(s.dir, "ca.crt"), encodeCert(ca.Cert), 0o644); err != nil {
		return err
	}
	keyPath := filepath.Join(s.dir, "ca.key")
	if ca.Key != nil {
		if err := writeAtomic(keyPath, encodeKey(ca.Key), 0o600); err != nil {
			return err
		}
	} else if err := os.Remove(keyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, "identity.crt"), encodeCert(cert), 0o644)
}

func (s *State) saveIdentity() error {
	if err := writeAtomic(filepath.Join(s.dir, "identity.key"), encodeKey(s.id.Key), 0o600); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, "identity.crt"), encodeCert(s.id.Cert), 0o644)
}

func encodeRL(rl RevocationList) []byte {
	b, _ := json.MarshalIndent(rl, "", "  ")
	return b
}

func encodeCert(c *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
}

func encodeKey(k ed25519.PrivateKey) []byte {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// writeAtomic writes data to a temp file in the same directory, syncs it and
// renames it over path, so readers never see a partial file.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	_ = f.Chmod(perm) // best effort; Windows only has a read-only bit
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// checkCAKey verifies key is a well-formed Ed25519 key whose public half,
// derived from its seed, is the CA certificate's key. ed25519.PrivateKey.Public
// only returns the trailing bytes, so a spliced key would pass a naive compare.
func checkCAKey(key ed25519.PrivateKey, caCert *x509.Certificate) error {
	pub, ok := caCert.PublicKey.(ed25519.PublicKey)
	if !ok || len(key) != ed25519.PrivateKeySize {
		return errors.New("trust: invalid CA key")
	}
	derived := ed25519.NewKeyFromSeed(key.Seed())
	if !derived.Equal(key) || !pub.Equal(derived.Public()) {
		return errors.New("trust: CA key does not match the group CA certificate")
	}
	return nil
}

package trust

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"rigcontrol/internal/identity"
)

func load(t *testing.T, name string) *State {
	t.Helper()
	s, err := Load(t.TempDir(), name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *State) caKeyForTest() ed25519.PrivateKey { return s.ca.Key }

func pubOf(s *State) ed25519.PublicKey { return s.Identity().Key.Public().(ed25519.PublicKey) }

// join makes joiner a member of holder's group.
func join(t *testing.T, holder, joiner *State) {
	t.Helper()
	cert, err := holder.SignJoiner(pubOf(joiner), joiner.Identity().Cert.Subject.CommonName)
	if err != nil {
		t.Fatal(err)
	}
	if err := joiner.AcceptMembership(cert, holder.CACert(), holder.Revocations()); err != nil {
		t.Fatal(err)
	}
}

func TestCreateGroup_MakesSelfMember(t *testing.T) {
	s := load(t, "desk")
	if s.IsMember() || s.IsCAHolder() {
		t.Fatal("fresh state must not be a member")
	}
	if err := s.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	if !s.IsMember() || !s.IsCAHolder() || s.CACert() == nil {
		t.Fatal("creator should be member and CA holder")
	}
	if err := s.VerifyPeer(s.Identity().Cert); err != nil {
		t.Fatalf("self should verify: %v", err)
	}
	if err := s.Revocations().Verify(s.CACert()); err != nil {
		t.Fatalf("initial list: %v", err)
	}
}

func TestCreateGroup_RefusesTwice(t *testing.T) {
	s := load(t, "desk")
	if err := s.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateGroup("home2", false); !errors.Is(err, ErrAlreadyInGroup) {
		t.Fatalf("want ErrAlreadyInGroup, got %v", err)
	}
	old := s.CACert()
	if err := s.CreateGroup("home2", true); err != nil {
		t.Fatal(err)
	}
	if s.CACert().Equal(old) {
		t.Fatal("force should create a new CA")
	}
}

func TestSignJoiner_NonHolderRefused(t *testing.T) {
	s := load(t, "desk")
	if _, err := s.SignJoiner(pubOf(s), "x"); !errors.Is(err, ErrNotCAHolder) {
		t.Fatalf("want ErrNotCAHolder, got %v", err)
	}
	holder, joiner, third := load(t, "h"), load(t, "j"), load(t, "t")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	if joiner.IsCAHolder() {
		t.Fatal("joiner must not hold the CA key")
	}
	if _, err := joiner.SignJoiner(pubOf(third), "t"); !errors.Is(err, ErrNotCAHolder) {
		t.Fatalf("want ErrNotCAHolder, got %v", err)
	}
}

func TestJoinerVerifiesAgainstHolder(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	if !joiner.IsMember() {
		t.Fatal("joiner should be member")
	}
	if err := holder.VerifyPeer(joiner.Identity().Cert); err != nil {
		t.Fatalf("holder verifying joiner: %v", err)
	}
	if err := joiner.VerifyPeer(holder.Identity().Cert); err != nil {
		t.Fatalf("joiner verifying holder: %v", err)
	}
}

func TestVerifyPeer_RejectsNonMembersAndCACert(t *testing.T) {
	holder, outsider := load(t, "h"), load(t, "o")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	if err := holder.VerifyPeer(outsider.Identity().Cert); err == nil {
		t.Fatal("self-signed outsider accepted")
	}
	if err := holder.VerifyPeer(holder.CACert()); err == nil {
		t.Fatal("CA cert accepted as a peer")
	}
	if err := outsider.VerifyPeer(holder.Identity().Cert); err == nil {
		t.Fatal("non-member state accepted a peer")
	}
}

func TestAcceptMembership_RejectsBadInput(t *testing.T) {
	holder, joiner, other := load(t, "h"), load(t, "j"), load(t, "o")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	// cert for somebody else's key
	cert, _ := holder.SignJoiner(pubOf(other), "o")
	if err := joiner.AcceptMembership(cert, holder.CACert(), holder.Revocations()); err == nil {
		t.Fatal("cert for foreign key accepted")
	}
	// forged revocation list
	cert, _ = holder.SignJoiner(pubOf(joiner), "j")
	bad := holder.Revocations()
	bad.Sig[0] ^= 1
	if err := joiner.AcceptMembership(cert, holder.CACert(), bad); err == nil {
		t.Fatal("forged list accepted")
	}
	if joiner.IsMember() {
		t.Fatal("failed join must not change state")
	}
}

func TestRevoke_BlocksPeer(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	rl, err := holder.Revoke(joiner.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	if rl.Version != 2 || len(rl.Fingerprints) != 1 {
		t.Fatalf("unexpected list %+v", rl)
	}
	if err := holder.VerifyPeer(joiner.Identity().Cert); !errors.Is(err, identity.ErrRevoked) {
		t.Fatalf("want ErrRevoked, got %v", err)
	}
	if _, err := holder.Revoke(holder.Fingerprint()); err == nil {
		t.Fatal("holder revoked itself")
	}
	if _, err := joiner.Revoke(holder.Fingerprint()); !errors.Is(err, ErrNotCAHolder) {
		t.Fatalf("want ErrNotCAHolder, got %v", err)
	}
}

func TestRevoke_ResignedSameKeyStillBlocked(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	if _, err := holder.Revoke(joiner.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	fresh, err := holder.SignJoiner(pubOf(joiner), "j")
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.VerifyPeer(fresh); !errors.Is(err, identity.ErrRevoked) {
		t.Fatalf("re-signed cert of revoked key accepted: %v", err)
	}
}

func TestApplyRevocations_RejectsOlderOrForged(t *testing.T) {
	holder, a, b := load(t, "h"), load(t, "a"), load(t, "b")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, a)
	join(t, holder, b)
	v1 := holder.Revocations()
	v2, err := holder.Revoke(b.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}

	forged := v2
	forged.Fingerprints = []string{a.Fingerprint()}
	if _, err := a.ApplyRevocations(forged); err == nil {
		t.Fatal("forged list accepted")
	}
	got, err := a.ApplyRevocations(v2)
	if err != nil || got != RevocationsAdopted {
		t.Fatalf("valid newer list: %v err=%v", got, err)
	}
	if err := a.VerifyPeer(b.Identity().Cert); !errors.Is(err, identity.ErrRevoked) {
		t.Fatalf("a should reject revoked b: %v", err)
	}
	// Lists that are not newer are a no-op (gossip delivers them routinely).
	if got, err := a.ApplyRevocations(v1); err != nil || got != RevocationsUnchanged {
		t.Fatalf("older list: %v err=%v", got, err)
	}
	if got, err := a.ApplyRevocations(v2); err != nil || got != RevocationsUnchanged {
		t.Fatalf("same-version list: %v err=%v", got, err)
	}
	if got := a.Revocations(); got.Version != 2 || len(got.Fingerprints) != 1 {
		t.Fatalf("list changed: %+v", got)
	}
	// A forged old list is still an error, not a silent no-op.
	forgedOld := v1
	forgedOld.Fingerprints = []string{a.Fingerprint()}
	if _, err := a.ApplyRevocations(forgedOld); err == nil {
		t.Fatal("forged older list not reported")
	}
}

func fpsOf(rl RevocationList) string { return strings.Join(rl.Fingerprints, ",") }

// Two CA holders revoking independently produce divergent lists; a holder
// that sees the other list merges both and signs the union as max+1, and the
// merged list supersedes both forks everywhere.
func TestApplyRevocations_HolderMergesDivergentLists(t *testing.T) {
	h, p, m := load(t, "h"), load(t, "p"), load(t, "m")
	if err := h.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, h, p)
	join(t, h, m)
	if err := p.AcceptCAKey(h.caKeyForTest()); err != nil {
		t.Fatal(err)
	}
	hv2, _ := h.Revoke("aaaa")
	if _, err := h.Revoke("cccc"); err != nil { // h at v3 {aaaa,cccc}
		t.Fatal(err)
	}
	pv2, _ := p.Revoke("bbbb") // p at v2 {bbbb}
	if got, err := m.ApplyRevocations(hv2); err != nil || got != RevocationsAdopted {
		t.Fatalf("m adopts h v2: %v %v", got, err)
	}

	// h receives p's lower-version fork with a fingerprint h lacks.
	got, err := h.ApplyRevocations(pv2)
	if err != nil || got != RevocationsMerged {
		t.Fatalf("h merge: %v %v", got, err)
	}
	merged := h.Revocations()
	if merged.Version != 4 || fpsOf(merged) != "aaaa,bbbb,cccc" {
		t.Fatalf("merged list %+v", merged)
	}
	if err := merged.Verify(h.CACert()); err != nil {
		t.Fatal(err)
	}
	// A non-holder and the other holder take the superset as is.
	if got, err := m.ApplyRevocations(merged); err != nil || got != RevocationsAdopted {
		t.Fatalf("m adopts merged: %v %v", got, err)
	}
	if got, err := p.ApplyRevocations(merged); err != nil || got != RevocationsAdopted {
		t.Fatalf("p adopts merged: %v %v", got, err)
	}
	for _, s := range []*State{m, p} {
		if r := s.Revocations(); r.Version != 4 || fpsOf(r) != "aaaa,bbbb,cccc" {
			t.Fatalf("list %+v", r)
		}
	}
	// Re-delivering an old fork changes nothing.
	if got, err := p.ApplyRevocations(pv2); err != nil || got != RevocationsUnchanged {
		t.Fatalf("old fork: %v %v", got, err)
	}
}

// A holder receiving a newer list that lacks some of its fingerprints keeps
// them and re-signs its list above the received version.
func TestApplyRevocations_HolderResignsNewerSubset(t *testing.T) {
	h, m := load(t, "h"), load(t, "m")
	if err := h.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, h, m)
	if _, err := h.Revoke("aaaa"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Revoke("bbbb"); err != nil { // v3 {aaaa,bbbb}
		t.Fatal(err)
	}
	newer := RevocationList{Version: 7, Fingerprints: []string{"aaaa"}}
	newer.Sign(h.caKeyForTest())
	got, err := h.ApplyRevocations(newer)
	if err != nil || got != RevocationsMerged {
		t.Fatalf("%v %v", got, err)
	}
	if r := h.Revocations(); r.Version != 8 || fpsOf(r) != "aaaa,bbbb" {
		t.Fatalf("list %+v", r)
	}
	// Same content at a higher version is simply adopted.
	same := RevocationList{Version: 10, Fingerprints: []string{"bbbb", "aaaa"}}
	same.Sign(h.caKeyForTest())
	if got, err := h.ApplyRevocations(same); err != nil || got != RevocationsAdopted {
		t.Fatalf("%v %v", got, err)
	}
	if r := h.Revocations(); r.Version != 10 {
		t.Fatalf("list %+v", r)
	}
}

// Non-holders never drop a revocation: a newer list that is not a superset of
// theirs is ignored (a holder merge will follow).
func TestApplyRevocations_NonHolderRefusesNewerNonSuperset(t *testing.T) {
	h, m := load(t, "h"), load(t, "m")
	if err := h.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, h, m)
	v2, _ := h.Revoke("aaaa")
	if _, err := m.ApplyRevocations(v2); err != nil {
		t.Fatal(err)
	}
	other := RevocationList{Version: 9, Fingerprints: []string{"bbbb"}}
	other.Sign(h.caKeyForTest())
	got, err := m.ApplyRevocations(other)
	if err != nil || got != RevocationsDiverged {
		t.Fatalf("%v %v", got, err)
	}
	if r := m.Revocations(); r.Version != 2 || fpsOf(r) != "aaaa" {
		t.Fatalf("list changed: %+v", r)
	}
}

func TestRevocationList_Digest(t *testing.T) {
	a := RevocationList{Version: 2, Fingerprints: []string{"bbbb", "aaaa"}}
	b := RevocationList{Version: 5, Fingerprints: []string{"aaaa", "bbbb"}}
	c := RevocationList{Version: 2, Fingerprints: []string{"aaaa"}}
	if a.Digest() != b.Digest() {
		t.Fatal("digest depends on order or version")
	}
	if a.Digest() == c.Digest() || len(a.Digest()) != 64 {
		t.Fatalf("digest %q vs %q", a.Digest(), c.Digest())
	}
	// Two fingerprints must not hash like their concatenation.
	d := RevocationList{Fingerprints: []string{"aaaabbbb"}}
	if d.Digest() == a.Digest() {
		t.Fatal("concatenation collision")
	}
	if a.Fingerprints[0] != "bbbb" {
		t.Fatal("Digest mutated the list")
	}
}

func TestCAKey_OnlyOnHolder(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if _, err := holder.CAKey(); !errors.Is(err, ErrNotCAHolder) {
		t.Fatalf("outsider: %v", err)
	}
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	k, err := holder.CAKey()
	if err != nil || !k.Equal(holder.caKeyForTest()) {
		t.Fatalf("holder: %v", err)
	}
	k[0] ^= 0xff // a copy: mutating it must not touch the state
	if !holder.IsCAHolder() || holder.caKeyForTest()[0] == k[0] {
		t.Fatal("CAKey returned the internal slice")
	}
	if _, err := joiner.CAKey(); !errors.Is(err, ErrNotCAHolder) {
		t.Fatalf("member: %v", err)
	}
}

func TestRevocationList_SignatureIgnoresOrder(t *testing.T) {
	ca, _ := identity.NewCA("home")
	rl := RevocationList{Version: 3, Fingerprints: []string{"bb", "aa"}}
	rl.Sign(ca.Key)
	if err := rl.Verify(ca.Cert); err != nil {
		t.Fatal(err)
	}
	rl.Fingerprints = []string{"aa", "bb"}
	if err := rl.Verify(ca.Cert); err != nil {
		t.Fatalf("order changed signature validity: %v", err)
	}
	rl.Fingerprints = []string{"aa", "cc"}
	if err := rl.Verify(ca.Cert); err == nil {
		t.Fatal("tampered list verified")
	}
}

func TestAcceptCAKey_RejectsWrongKey(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	_, wrong, _ := ed25519.GenerateKey(nil)
	if err := joiner.AcceptCAKey(wrong); err == nil {
		t.Fatal("wrong key accepted")
	}
	if joiner.IsCAHolder() {
		t.Fatal("state changed on failure")
	}
	if err := joiner.AcceptCAKey(holder.caKeyForTest()); err != nil {
		t.Fatal(err)
	}
	if !joiner.IsCAHolder() {
		t.Fatal("promotion failed")
	}
	if _, err := joiner.SignJoiner(pubOf(holder), "x"); err != nil {
		t.Fatalf("promoted node cannot sign: %v", err)
	}
}

func TestRekey_OldMembersRejected(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	if _, err := holder.Revoke(joiner.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	oldCA := holder.CACert()
	if err := holder.Rekey(); err != nil {
		t.Fatal(err)
	}
	if holder.CACert().Equal(oldCA) {
		t.Fatal("CA unchanged")
	}
	if err := holder.VerifyPeer(joiner.Identity().Cert); err == nil {
		t.Fatal("old member accepted after rekey")
	}
	if err := holder.VerifyPeer(holder.Identity().Cert); err != nil {
		t.Fatalf("holder lost own membership: %v", err)
	}
	rl := holder.Revocations()
	if rl.Version != 1 || len(rl.Fingerprints) != 0 {
		t.Fatalf("list not reset: %+v", rl)
	}
	if err := rl.Verify(holder.CACert()); err != nil {
		t.Fatal(err)
	}
	if err := joiner.Rekey(); !errors.Is(err, ErrNotCAHolder) {
		t.Fatalf("want ErrNotCAHolder, got %v", err)
	}
}

func TestStatePersistsAcrossLoad(t *testing.T) {
	hdir, jdir := t.TempDir(), t.TempDir()
	holder, err := Load(hdir, "h")
	if err != nil {
		t.Fatal(err)
	}
	joiner, err := Load(jdir, "j")
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	if _, err := holder.Revoke("deadbeef"); err != nil {
		t.Fatal(err)
	}
	if _, err := joiner.ApplyRevocations(holder.Revocations()); err != nil {
		t.Fatal(err)
	}

	h2, err := Load(hdir, "ignored")
	if err != nil {
		t.Fatal(err)
	}
	j2, err := Load(jdir, "ignored")
	if err != nil {
		t.Fatal(err)
	}
	if h2.Fingerprint() != holder.Fingerprint() || !h2.IsCAHolder() || !h2.IsMember() {
		t.Fatal("holder state lost")
	}
	if !j2.IsMember() || j2.IsCAHolder() {
		t.Fatal("joiner state wrong")
	}
	if err := j2.VerifyPeer(h2.Identity().Cert); err != nil {
		t.Fatal(err)
	}
	if j2.Revocations().Version != 2 || len(j2.Revocations().Fingerprints) != 1 {
		t.Fatalf("revocations lost: %+v", j2.Revocations())
	}
	if h2.Revocations().Version != 2 {
		t.Fatal("holder revocations lost")
	}
}

func TestConcurrentUse(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = holder.VerifyPeer(joiner.Identity().Cert)
				_ = holder.Revocations()
			}
		}()
		go func() {
			defer wg.Done()
			_, _ = holder.Revoke("fp" + string(rune('a'+i)))
		}()
	}
	wg.Wait()
	if holder.Revocations().Version != 9 {
		t.Fatalf("version %d", holder.Revocations().Version)
	}
}

func TestAcceptCAKey_RejectsSplicedKey(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	_, other, _ := ed25519.GenerateKey(nil)
	spliced := make(ed25519.PrivateKey, ed25519.PrivateKeySize)
	copy(spliced, other.Seed())
	copy(spliced[32:], holder.CACert().PublicKey.(ed25519.PublicKey))
	if err := joiner.AcceptCAKey(spliced); err == nil {
		t.Fatal("spliced key accepted")
	}
	if joiner.IsCAHolder() {
		t.Fatal("state changed on failure")
	}
}

func TestLoad_RejectsMismatchedCAKey(t *testing.T) {
	dir := t.TempDir()
	s, err := Load(dir, "h")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	other := load(t, "o")
	if err := other.CreateGroup("x", false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ca.key"), encodeKey(other.caKeyForTest()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, "h"); err == nil {
		t.Fatal("Load accepted ca.key that does not match ca.crt")
	}
}

func TestAcceptMembership_RefusesListRollback(t *testing.T) {
	holder, joiner := load(t, "h"), load(t, "j")
	if err := holder.CreateGroup("home", false); err != nil {
		t.Fatal(err)
	}
	join(t, holder, joiner)
	stale := holder.Revocations() // v1
	rl, err := holder.Revoke("deadbeef")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := joiner.ApplyRevocations(rl); err != nil {
		t.Fatal(err)
	}
	cert, _ := holder.SignJoiner(pubOf(joiner), "j")
	if err := joiner.AcceptMembership(cert, holder.CACert(), stale); err == nil {
		t.Fatal("stale join response rolled back the revocation list")
	}
	if got := joiner.Revocations(); got.Version != 2 || len(got.Fingerprints) != 1 {
		t.Fatalf("list changed: %+v", got)
	}
}

func TestLoad_MissingRevocationsFailsClosed(t *testing.T) {
	for _, holderRole := range []bool{true, false} {
		hdir, jdir := t.TempDir(), t.TempDir()
		holder, _ := Load(hdir, "h")
		joiner, _ := Load(jdir, "j")
		if err := holder.CreateGroup("home", false); err != nil {
			t.Fatal(err)
		}
		join(t, holder, joiner)
		dir := jdir
		if holderRole {
			dir = hdir
		}
		if err := os.Remove(filepath.Join(dir, "revocations.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir, "x"); err == nil {
			t.Fatalf("Load succeeded without revocations.json (holder=%v)", holderRole)
		}
	}
}

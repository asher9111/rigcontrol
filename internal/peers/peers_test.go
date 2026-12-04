package peers

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func load(t *testing.T) (*Registry, string) {
	t.Helper()
	dir := t.TempDir()
	r, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r, dir
}

func TestLoadMissingIsEmpty(t *testing.T) {
	r, _ := load(t)
	if len(r.All()) != 0 {
		t.Fatalf("want empty, got %v", r.All())
	}
}

func TestResolveByAlias(t *testing.T) {
	r, _ := load(t)
	if err := r.Upsert(Peer{Name: "AstroRig", Fingerprint: "fp1", Addr: "10.0.0.2:47800"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Rename("astrorig", "Rig"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"rig", "RIG", "astrorig", "AstroRig"} {
		p, err := r.Resolve(q)
		if err != nil || p.Name != "astrorig" || p.Alias != "rig" {
			t.Errorf("Resolve(%q) = %+v, %v", q, p, err)
		}
	}
	if _, err := r.Resolve("nope"); !errors.Is(err, ErrUnknownMachine) {
		t.Fatalf("want ErrUnknownMachine, got %v", err)
	}
}

func TestRenameDuplicateAlias(t *testing.T) {
	r, _ := load(t)
	r.Upsert(Peer{Name: "alpha", Fingerprint: "a"})
	r.Upsert(Peer{Name: "beta", Fingerprint: "b"})
	if err := r.Rename("alpha", "shared"); err != nil {
		t.Fatal(err)
	}
	if err := r.Rename("beta", "SHARED"); err == nil {
		t.Fatal("duplicate alias accepted")
	}
	if err := r.Rename("beta", "alpha"); err == nil {
		t.Fatal("alias equal to another peer's name accepted")
	}
	if err := r.Rename("ghost", "x1"); !errors.Is(err, ErrUnknownMachine) {
		t.Fatalf("want ErrUnknownMachine, got %v", err)
	}
}

func TestUpsertByFingerprintKeepsEntryOnNameChange(t *testing.T) {
	r, _ := load(t)
	r.Upsert(Peer{Name: "old", Fingerprint: "fp"})
	r.Rename("old", "al")
	seen := time.Now().UTC().Truncate(time.Second)
	if err := r.Upsert(Peer{Name: "New", Fingerprint: "fp", Addr: "10.0.0.9:47800", LastSeen: seen}); err != nil {
		t.Fatal(err)
	}
	all := r.All()
	if len(all) != 1 || all[0].Name != "new" || all[0].Alias != "al" || all[0].Addr != "10.0.0.9:47800" {
		t.Fatalf("got %+v", all)
	}
}

func TestUpsertByNameWhenNoFingerprint(t *testing.T) {
	r, _ := load(t)
	r.Upsert(Peer{Name: "aa", Addr: "1"})
	r.Upsert(Peer{Name: "AA", Addr: "2"})
	all := r.All()
	if len(all) != 1 || all[0].Addr != "2" {
		t.Fatalf("got %+v", all)
	}
}

func TestPersist(t *testing.T) {
	r, dir := load(t)
	seen := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	r.Upsert(Peer{Name: "Rig", Fingerprint: "fp", Addr: "10.0.0.2:47800", LastSeen: seen})
	r.Rename("rig", "main")
	r2, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := r2.Resolve("main")
	if err != nil || p.Name != "rig" || !p.LastSeen.Equal(seen) || p.Fingerprint != "fp" {
		t.Fatalf("got %+v, %v", p, err)
	}
	if err := r2.Remove("rig"); err != nil {
		t.Fatal(err)
	}
	r3, _ := Load(dir)
	if len(r3.All()) != 0 {
		t.Fatal("remove not persisted")
	}
	if err := r3.Remove("rig"); !errors.Is(err, ErrUnknownMachine) {
		t.Fatalf("want ErrUnknownMachine, got %v", err)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*.tmp*")); len(m) != 0 {
		t.Fatalf("temp files left: %v", m)
	}
}

func TestLoadCorrupt(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "peers.json"), []byte("{bad"), 0o600)
	if _, err := Load(dir); err == nil {
		t.Fatal("want error")
	}
}

func TestInvalidNamesRejected(t *testing.T) {
	r, _ := load(t)
	for _, n := range []string{"my_pc", "a", "astro rig", "", "-x"} {
		if err := r.Upsert(Peer{Name: n, Fingerprint: "f"}); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Upsert(%q) err=%v, want ErrInvalidName", n, err)
		}
	}
	if err := r.Upsert(Peer{Name: "ok", Alias: "bad_alias", Fingerprint: "f"}); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Upsert bad alias err=%v", err)
	}
	if len(r.All()) != 0 {
		t.Fatalf("invalid peers stored: %v", r.All())
	}
	if err := r.Upsert(Peer{Name: "Astro-Rig", Fingerprint: "f"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Rename("astro-rig", "astro rig"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Rename bad alias err=%v", err)
	}
	if err := r.Rename("astro-rig", "r2"); err != nil {
		t.Fatal(err)
	}
	if err := r.Rename("astro-rig", ""); err != nil {
		t.Fatalf("clearing alias: %v", err)
	}
}

func TestUpsert_KeepsCAHolder(t *testing.T) {
	r, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Upsert(Peer{Name: "work", Fingerprint: "fp1", CAHolder: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.Upsert(Peer{Name: "work", Fingerprint: "fp1", Addr: "10.0.0.5:47800"}); err != nil {
		t.Fatal(err)
	}
	r2, err := Load(filepath.Dir(r.path))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := r2.Resolve("work"); err != nil || !p.CAHolder || p.Addr != "10.0.0.5:47800" {
		t.Fatalf("after reload: %+v %v", p, err)
	}
}

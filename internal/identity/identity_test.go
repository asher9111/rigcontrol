package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"testing"
)

func newMember(t *testing.T, ca *CA, name string) (*Identity, *x509.Certificate) {
	t.Helper()
	id, err := Generate(name)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignMember(id.Key.Public().(ed25519.PublicKey), name)
	if err != nil {
		t.Fatal(err)
	}
	return id, cert
}

func TestSignedMemberVerifies(t *testing.T) {
	ca, err := NewCA("home")
	if err != nil {
		t.Fatal(err)
	}
	_, cert := newMember(t, ca, "desk")
	if err := VerifyMember(cert, ca.Cert, nil); err != nil {
		t.Fatalf("VerifyMember: %v", err)
	}
	if cert.Subject.CommonName != "desk" || len(cert.DNSNames) != 1 || cert.DNSNames[0] != "desk" {
		t.Fatalf("unexpected cert names: %v %v", cert.Subject.CommonName, cert.DNSNames)
	}
}

func TestSelfSignedIsNotMember(t *testing.T) {
	ca, _ := NewCA("home")
	id, err := Generate("rogue")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyMember(id.Cert, ca.Cert, nil); !errors.Is(err, ErrNotMember) {
		t.Fatalf("want ErrNotMember, got %v", err)
	}
}

func TestOtherCAIsNotMember(t *testing.T) {
	ca, _ := NewCA("home")
	other, _ := NewCA("other")
	_, cert := newMember(t, other, "desk")
	if err := VerifyMember(cert, ca.Cert, nil); !errors.Is(err, ErrNotMember) {
		t.Fatalf("want ErrNotMember, got %v", err)
	}
}

func TestRevokedFingerprintRejected(t *testing.T) {
	ca, _ := NewCA("home")
	_, cert := newMember(t, ca, "desk")
	fp := Fingerprint(cert.PublicKey.(ed25519.PublicKey))
	if len(fp) != 32 {
		t.Fatalf("fingerprint length %d", len(fp))
	}
	if err := VerifyMember(cert, ca.Cert, map[string]bool{fp: true}); !errors.Is(err, ErrRevoked) {
		t.Fatalf("want ErrRevoked, got %v", err)
	}
	if err := VerifyMember(cert, ca.Cert, map[string]bool{"other": true}); err != nil {
		t.Fatalf("unrelated revocation rejected member: %v", err)
	}
}

func TestFingerprintStableAcrossResign(t *testing.T) {
	ca, _ := NewCA("home")
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	c1, err := ca.SignMember(pub, "a")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := ca.SignMember(pub, "b")
	if err != nil {
		t.Fatal(err)
	}
	if c1.SerialNumber.Cmp(c2.SerialNumber) == 0 {
		t.Fatal("serials should differ")
	}
	if Fingerprint(c1.PublicKey.(ed25519.PublicKey)) != Fingerprint(c2.PublicKey.(ed25519.PublicKey)) {
		t.Fatal("fingerprint changed across re-sign")
	}
}

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	ca, _ := NewCA("home")
	id, cert := newMember(t, ca, "desk")
	id.Cert = cert
	if err := SaveIdentity(dir, id); err != nil {
		t.Fatal(err)
	}
	got, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Key.Equal(id.Key) || !got.Cert.Equal(id.Cert) {
		t.Fatal("identity mismatch after round trip")
	}
	if err := SaveCA(dir, ca); err != nil {
		t.Fatal(err)
	}
	gca, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if gca.Key == nil || !gca.Key.Equal(ca.Key) || !gca.Cert.Equal(ca.Cert) {
		t.Fatal("CA mismatch after round trip")
	}
	if err := VerifyMember(got.Cert, gca.Cert, nil); err != nil {
		t.Fatal(err)
	}
}

func TestLoadCA_CertOnly(t *testing.T) {
	dir := t.TempDir()
	ca, _ := NewCA("home")
	if err := SaveCA(dir, &CA{Cert: ca.Cert}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Key != nil {
		t.Fatal("Key should be nil")
	}
	if !got.Cert.Equal(ca.Cert) {
		t.Fatal("cert mismatch")
	}
}

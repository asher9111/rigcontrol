// Package identity implements Ed25519 machine identities and the household
// group CA that signs member certificates.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"time"
)

var (
	// ErrNotMember means the certificate is not signed by the group CA.
	ErrNotMember = errors.New("identity: certificate is not a member of this group")
	// ErrRevoked means the certificate's key fingerprint has been revoked.
	ErrRevoked = errors.New("identity: certificate has been revoked")
)

const validity = 20 * 365 * 24 * time.Hour

// Identity is a machine's key and certificate. Cert is self-signed until the
// machine joins a group, then the CA-signed member certificate.
type Identity struct {
	Key  ed25519.PrivateKey
	Cert *x509.Certificate
}

// CA is the group certificate authority. Key is nil on machines that only
// hold the CA certificate.
type CA struct {
	Key  ed25519.PrivateKey
	Cert *x509.Certificate
}

func serial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

// Generate creates a new identity with a self-signed certificate (CN = name).
func Generate(name string) (*Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	sn, err := serial()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: sn,
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(validity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	cert, err := createCert(tpl, tpl, pub, priv)
	if err != nil {
		return nil, err
	}
	return &Identity{Key: priv, Cert: cert}, nil
}

// Fingerprint is the first 16 bytes of SHA-256 of the raw public key, hex.
// It is key-based so a re-signed certificate of a revoked key stays revoked.
func Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:16])
}

// NewCA creates a group CA with a self-signed certificate.
func NewCA(group string) (*CA, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	sn, err := serial()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{CommonName: group, Organization: []string{"RigControl"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(validity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	cert, err := createCert(tpl, tpl, pub, priv)
	if err != nil {
		return nil, err
	}
	return &CA{Key: priv, Cert: cert}, nil
}

// SignMember issues a member certificate for pub.
func (ca *CA) SignMember(pub ed25519.PublicKey, name string) (*x509.Certificate, error) {
	if ca.Key == nil {
		return nil, errors.New("identity: CA key not available on this machine")
	}
	sn, err := serial()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{CommonName: name},
		DNSNames:              []string{name},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	return createCert(tpl, ca.Cert, pub, ca.Key)
}

// VerifyMember checks that cert chains to caCert and is not revoked.
// revoked is a set of Fingerprint values.
func VerifyMember(cert, caCert *x509.Certificate, revoked map[string]bool) error {
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	_, err := cert.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotMember, err)
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return fmt.Errorf("%w: not an Ed25519 key", ErrNotMember)
	}
	if revoked[Fingerprint(pub)] {
		return ErrRevoked
	}
	return nil
}

func createCert(tpl, parent *x509.Certificate, pub ed25519.PublicKey, signer ed25519.PrivateKey) (*x509.Certificate, error) {
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, pub, signer)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

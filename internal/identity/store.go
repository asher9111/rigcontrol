package identity

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func writeKey(path string, key ed25519.PrivateKey) error {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
}

func writeCert(path string, cert *x509.Certificate) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o644)
}

func readKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("identity: %s: no PEM data", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("identity: %s: %w", path, err)
	}
	ek, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("identity: %s: not an Ed25519 key", path)
	}
	return ek, nil
}

func readCert(path string) (*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("identity: %s: no PEM data", path)
	}
	return x509.ParseCertificate(block.Bytes)
}

// SaveIdentity writes identity.key (0600) and identity.crt into dir.
func SaveIdentity(dir string, id *Identity) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeKey(filepath.Join(dir, "identity.key"), id.Key); err != nil {
		return err
	}
	return writeCert(filepath.Join(dir, "identity.crt"), id.Cert)
}

// LoadIdentity reads identity.key and identity.crt from dir.
func LoadIdentity(dir string) (*Identity, error) {
	key, err := readKey(filepath.Join(dir, "identity.key"))
	if err != nil {
		return nil, err
	}
	cert, err := readCert(filepath.Join(dir, "identity.crt"))
	if err != nil {
		return nil, err
	}
	return &Identity{Key: key, Cert: cert}, nil
}

// SaveCA writes ca.crt, and ca.key (0600) when the CA holds a key.
func SaveCA(dir string, ca *CA) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeCert(filepath.Join(dir, "ca.crt"), ca.Cert); err != nil {
		return err
	}
	if ca.Key != nil {
		return writeKey(filepath.Join(dir, "ca.key"), ca.Key)
	}
	return nil
}

// LoadCA reads ca.crt and, if present, ca.key. Key is nil when only the
// certificate exists.
func LoadCA(dir string) (*CA, error) {
	cert, err := readCert(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return nil, err
	}
	ca := &CA{Cert: cert}
	key, err := readKey(filepath.Join(dir, "ca.key"))
	switch {
	case err == nil:
		ca.Key = key
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, err
	}
	return ca, nil
}

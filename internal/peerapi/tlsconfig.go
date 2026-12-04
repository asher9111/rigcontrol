package peerapi

import (
	"crypto/tls"
	"errors"

	"rigcontrol/internal/trust"
)

func currentCert(st *trust.State) *tls.Certificate {
	id := st.Identity()
	return &tls.Certificate{Certificate: [][]byte{id.Cert.Raw}, PrivateKey: id.Key}
}

// ServerTLSConfig is the listener config: TLS 1.3, HTTP/2, and a mandatory
// client certificate. Membership is not checked in the handshake because the
// pairing routes must accept self-signed clients; Server.Member does it per
// route. The certificate is looked up per handshake so a re-join takes effect
// without restarting the listener.
func ServerTLSConfig(st *trust.State) *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		NextProtos:     []string{"h2"},
		ClientAuth:     tls.RequireAnyClientCert,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return currentCert(st), nil },
	}
}

// ClientTLSConfig presents this machine's identity and accepts only servers
// that are current group members. Standard hostname verification is skipped
// because peers are addressed by IP; VerifyPeer on the leaf replaces it.
func ClientTLSConfig(st *trust.State) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // replaced by VerifyConnection below
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return currentCert(st), nil
		},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("peerapi: server presented no certificate")
			}
			return st.VerifyPeer(cs.PeerCertificates[0])
		},
	}
}

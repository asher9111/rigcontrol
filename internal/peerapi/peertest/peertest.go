// Package peertest builds in-process groups of peer API nodes for tests.
package peertest

import (
	"crypto/ed25519"
	"crypto/tls"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rigcontrol/internal/netguard"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/trust"
)

// Node is one running peer API server with its trust state.
type Node struct {
	Name   string
	Trust  *trust.State
	Server *peerapi.Server
	URL    string // https://127.0.0.1:port
	Addr   string // 127.0.0.1:port
	t      *testing.T
}

// Client returns a client from n to "to" using n's identity.
func (n *Node) Client(to *Node) *peerapi.Client {
	c := peerapi.NewClient(n.Trust, to.Addr)
	n.t.Cleanup(c.Close)
	return c
}

// RawClient is like Client but does not verify the server's certificate, so
// tests can exercise the server's own membership checks from a non-member.
func (n *Node) RawClient(to *Node) *peerapi.Client {
	c := &peerapi.Client{Base: to.URL, HTTP: &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS13,
			InsecureSkipVerify: true,
			GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				id := n.Trust.Identity()
				return &tls.Certificate{Certificate: [][]byte{id.Cert.Raw}, PrivateKey: id.Key}, nil
			},
		},
	}}}
	n.t.Cleanup(c.Close)
	return c
}

// NewGroup creates one node per name. The first creates the group; the others
// join through its CA holder, exactly as pairing will.
func NewGroup(t *testing.T, names ...string) []*Node {
	t.Helper()
	nodes := make([]*Node, len(names))
	for i, name := range names {
		nodes[i] = newNode(t, name)
	}
	if len(nodes) == 0 {
		return nodes
	}
	holder := nodes[0]
	if err := holder.Trust.CreateGroup("test-group", false); err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes[1:] {
		pub := n.Trust.Identity().Key.Public().(ed25519.PublicKey)
		cert, err := holder.Trust.SignJoiner(pub, n.Name)
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Trust.AcceptMembership(cert, holder.Trust.CACert(), holder.Trust.Revocations()); err != nil {
			t.Fatal(err)
		}
	}
	return nodes
}

// Outsider returns a running node with a valid identity that is in no group.
func Outsider(t *testing.T, name string) *Node { t.Helper(); return newNode(t, name) }

func newNode(t *testing.T, name string) *Node {
	t.Helper()
	st, err := trust.Load(t.TempDir(), name)
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{Name: name, Trust: st, t: t}
	n.Server = peerapi.NewServer(st, peerapi.Info{Name: name, Fingerprint: st.Fingerprint()})

	srv := httptest.NewUnstartedServer(n.Server.Mux)
	srv.EnableHTTP2 = true
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // handshake rejections are expected
	srv.Listener = netguard.WrapListener(srv.Listener, nil)
	cfg := peerapi.ServerTLSConfig(st)
	// httptest insists on a certificate and would otherwise install its own,
	// which takes precedence over GetCertificate for IP clients. Give it the
	// real one, then clear it so GetCertificate is what serves handshakes.
	id := st.Identity()
	cfg.Certificates = []tls.Certificate{{Certificate: [][]byte{id.Cert.Raw}, PrivateKey: id.Key}}
	srv.TLS = cfg
	srv.StartTLS()
	srv.TLS.Certificates = nil
	t.Cleanup(srv.Close)

	n.URL = srv.URL
	n.Addr = strings.TrimPrefix(srv.URL, "https://")
	return n
}

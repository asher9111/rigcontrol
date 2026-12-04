package peerapi_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"runtime"
	"testing"
	"time"

	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
)

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestInfo_MemberToMember(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta")
	a, b := g[0], g[1]

	info, err := a.Client(b).Info(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "beta" || info.Fingerprint != b.Trust.Fingerprint() || info.OS != runtime.GOOS || info.Version != peerapi.Version {
		t.Errorf("unexpected info %+v", info)
	}
	if info.RevocationVersion != b.Trust.Revocations().Version {
		t.Errorf("revocation version %d", info.RevocationVersion)
	}

	// The raw client must really speak HTTP/2.
	resp, err := a.Client(b).HTTP.Get(b.URL + "/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	err = json.NewDecoder(resp.Body).Decode(&raw)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Proto != "HTTP/2.0" {
		t.Errorf("proto = %s, want HTTP/2.0", resp.Proto)
	}
	// JSON field names are snake_case (project ruling).
	for _, k := range []string{"revocation_version", "revocation_digest"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("info JSON lacks %q: %v", k, raw)
		}
	}
}

func TestInfo_OutsiderRejected(t *testing.T) {
	g := peertest.NewGroup(t, "alpha")
	out := peertest.Outsider(t, "mallory")
	_, err := out.RawClient(g[0]).Info(ctx(t))
	var e *peerapi.Error
	if !errors.As(err, &e) {
		t.Fatalf("want *peerapi.Error, got %v", err)
	}
	if e.Code != "not_member" || e.Status != http.StatusForbidden {
		t.Errorf("got %+v", e)
	}
	if peerapi.IsUnreachable(err) {
		t.Error("an HTTP error status is not unreachable")
	}
}

func TestInfo_RevokedRejected(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta")
	a, b := g[0], g[1]
	if _, err := a.Trust.Revoke(b.Trust.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	_, err := b.Client(a).Info(ctx(t))
	var e *peerapi.Error
	if !errors.As(err, &e) || e.Code != "revoked" || e.Status != http.StatusForbidden {
		t.Fatalf("want revoked error, got %v", err)
	}
}

func TestClient_RejectsOutsiderServer(t *testing.T) {
	g := peertest.NewGroup(t, "alpha")
	out := peertest.Outsider(t, "mallory")
	_, err := g[0].Client(out).Info(ctx(t))
	if err == nil {
		t.Fatal("client must refuse a server that is not a group member")
	}
	var e *peerapi.Error
	if errors.As(err, &e) {
		t.Fatalf("handshake should fail before any HTTP response: %v", err)
	}
}

func TestTLS13Only(t *testing.T) {
	g := peertest.NewGroup(t, "alpha", "beta")
	id := g[0].Trust.Identity()
	conn, err := tls.Dial("tcp", g[1].Addr, &tls.Config{
		InsecureSkipVerify: true,
		MaxVersion:         tls.VersionTLS12,
		Certificates:       []tls.Certificate{{Certificate: [][]byte{id.Cert.Raw}, PrivateKey: id.Key}},
	})
	if err == nil {
		conn.Close()
		t.Fatal("TLS 1.2 handshake must be refused")
	}
}

func TestIsUnreachable(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close() // nothing listens any more: connection refused
	g := peertest.NewGroup(t, "alpha")
	c := peerapi.NewClient(g[0].Trust, addr)
	defer c.Close()
	_, err = c.Info(ctx(t))
	if !peerapi.IsUnreachable(err) {
		t.Errorf("refused connection should be unreachable, got %v", err)
	}
	if peerapi.IsUnreachable(nil) || peerapi.IsUnreachable(&peerapi.Error{Status: 500, Code: "internal"}) {
		t.Error("nil and HTTP errors are not unreachable")
	}
	if !peerapi.IsUnreachable(context.DeadlineExceeded) {
		t.Error("deadline exceeded is unreachable")
	}
}

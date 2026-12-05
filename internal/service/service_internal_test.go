package service

import (
	"net/http"
	"reflect"
	"testing"
	"time"
)

// The peer server reaps idle connections and slow headers, but never cuts
// off a long request or response (follow streams, multi-GB file reads).
func TestPeerHTTPServer_Timeouts(t *testing.T) {
	s := newPeerHTTPServer(http.NewServeMux(), nil)
	if s.IdleTimeout != 120*time.Second || s.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("idle %v, read header %v", s.IdleTimeout, s.ReadHeaderTimeout)
	}
	if s.ReadTimeout != 0 || s.WriteTimeout != 0 {
		t.Fatalf("read %v / write %v timeouts would cut long streams", s.ReadTimeout, s.WriteTimeout)
	}
	// A viewer link that drops silently (Wi-Fi off) must be noticed within
	// ~25 s so the live input stream ends and the rig releases held keys.
	if s.HTTP2 == nil || s.HTTP2.SendPingTimeout != 15*time.Second || s.HTTP2.PingTimeout != 10*time.Second {
		t.Fatalf("HTTP2 = %+v, want ping after 15 s idle, 10 s to answer", s.HTTP2)
	}
}

// A node listening on all interfaces reports its LAN addresses, never the
// wildcard it listens on; one bound to a host reports that host.
func TestReachableAddrs(t *testing.T) {
	lan := func() []string { return []string{"192.168.1.20:47800", "10.0.0.5:47800"} }
	for _, c := range []struct {
		host, addr string
		want       []string
	}{
		{"", "[::]:47800", lan()},
		{"0.0.0.0", "0.0.0.0:47800", lan()},
		{"::", "[::]:47800", lan()},
		{"127.0.0.1", "127.0.0.1:47800", []string{"127.0.0.1:47800"}},
		{"192.168.1.20", "192.168.1.20:47800", []string{"192.168.1.20:47800"}},
	} {
		if got := reachableAddrs(c.host, c.addr, lan); !reflect.DeepEqual(got, c.want) {
			t.Errorf("reachableAddrs(%q, %q) = %v, want %v", c.host, c.addr, got, c.want)
		}
	}
}

package netguard

import (
	"net"
	"testing"
	"time"
)

func TestAllowed(t *testing.T) {
	_, ext, _ := net.ParseCIDR("8.8.8.0/24")
	_, ula, _ := net.ParseCIDR("fd00::/8")
	tests := []struct {
		ip    string
		extra []*net.IPNet
		want  bool
	}{
		{"10.1.2.3", nil, true},
		{"172.16.5.4", nil, true},
		{"192.168.1.20", nil, true},
		{"169.254.10.1", nil, true},
		{"127.0.0.1", nil, true},
		{"::1", nil, true},
		{"fe80::1", nil, true},
		{"fd00::1", nil, false},
		{"fd00::1", []*net.IPNet{ula}, true},
		{"::ffff:10.0.0.1", nil, true},
		{"::ffff:8.8.8.8", nil, false},
		{"8.8.8.8", nil, false},
		{"2001:4860::8888", nil, false},
		{"172.32.0.1", nil, false},
		{"8.8.8.8", []*net.IPNet{ext}, true},
		{"8.8.9.8", []*net.IPNet{ext}, false},
	}
	for _, tc := range tests {
		if got := Allowed(net.ParseIP(tc.ip), tc.extra); got != tc.want {
			t.Errorf("Allowed(%s, %v) = %v, want %v", tc.ip, tc.extra, got, tc.want)
		}
	}
	if Allowed(nil, nil) {
		t.Error("nil IP must not be allowed")
	}
}

func TestWrapListener_SkipsDisallowed(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Nothing is allowed except 10.0.0.0/8 via a custom check, so loopback is
	// rejected by wrapping with a guard that denies it.
	l := wrap(inner, func(net.IP) bool { return false })
	defer l.Close()
	done := make(chan error, 1)
	go func() {
		_, err := l.Accept()
		done <- err
	}()
	c, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1)
	if _, err := c.Read(buf); err == nil {
		t.Fatal("expected the rejected connection to be closed")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("connection was not closed by the guard")
	}
	select {
	case err := <-done:
		t.Fatalf("Accept returned for a rejected peer: %v", err)
	default:
	}
	l.Close()
	if err := <-done; err == nil {
		t.Fatal("expected Accept error after Close")
	}
}

func TestWrapListener_AcceptsAllowed(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := WrapListener(inner, nil)
	defer l.Close()
	go func() {
		c, err := net.Dial("tcp", inner.Addr().String())
		if err == nil {
			c.Close()
		}
	}()
	c, err := l.Accept()
	if err != nil {
		t.Fatalf("loopback peer should be accepted: %v", err)
	}
	c.Close()
}

// Package netguard restricts the peer API to LAN addresses.
package netguard

import "net"

// Allowed reports whether ip is a loopback, link-local or private (RFC 1918,
// plus IPv6 unique-local) address, or lies in one of the extra networks.
func Allowed(ip net.IP, extra []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsPrivate() {
		return true
	}
	for _, n := range extra {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

type guardListener struct {
	net.Listener
	allow func(net.IP) bool
}

// WrapListener returns a listener that closes connections from disallowed
// peers before any TLS bytes are read, and keeps accepting.
func WrapListener(l net.Listener, extra []*net.IPNet) net.Listener {
	return wrap(l, func(ip net.IP) bool { return Allowed(ip, extra) })
}

func wrap(l net.Listener, allow func(net.IP) bool) net.Listener {
	return &guardListener{Listener: l, allow: allow}
}

func (g *guardListener) Accept() (net.Conn, error) {
	for {
		c, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if g.allow(remoteIP(c.RemoteAddr())) {
			return c, nil
		}
		c.Close()
	}
}

func remoteIP(a net.Addr) net.IP {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.IP
	}
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return nil
	}
	return net.ParseIP(host)
}

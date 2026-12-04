package netguard

import (
	"net"
	"strconv"
)

// iface is the part of a network interface LANAddrs looks at.
type iface struct {
	name  string
	flags net.Flags
	addrs []net.Addr
}

// LANAddrs returns host:port for each address other PCs on the LAN can reach
// this machine at: the IPv4 addresses of up, non-loopback interfaces that
// Allowed accepts, in interface order. Link-local and IPv6 addresses are
// returned only when there is no such IPv4 address. It is used to tell the
// user what to type on another PC when the node listens on all interfaces.
func LANAddrs(port int, extra []*net.IPNet) []string {
	nifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	ifs := make([]iface, 0, len(nifs))
	for _, ni := range nifs {
		addrs, err := ni.Addrs()
		if err != nil {
			continue
		}
		ifs = append(ifs, iface{name: ni.Name, flags: ni.Flags, addrs: addrs})
	}
	return lanAddrs(ifs, port, extra)
}

func lanAddrs(ifs []iface, port int, extra []*net.IPNet) []string {
	p := strconv.Itoa(port)
	var v4, other []string
	seen := map[string]bool{}
	for _, f := range ifs {
		if f.flags&net.FlagUp == 0 || f.flags&net.FlagLoopback != 0 {
			continue
		}
		for _, a := range f.addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || !Allowed(ip, extra) {
				continue
			}
			host := ip.String()
			if ip.To4() == nil && ip.IsLinkLocalUnicast() {
				host += "%" + f.name // link-local IPv6 needs its interface
			}
			addr := net.JoinHostPort(host, p)
			if seen[addr] {
				continue
			}
			seen[addr] = true
			if ip.To4() != nil && !ip.IsLinkLocalUnicast() {
				v4 = append(v4, addr)
			} else {
				other = append(other, addr)
			}
		}
	}
	if len(v4) > 0 {
		return v4
	}
	return other
}

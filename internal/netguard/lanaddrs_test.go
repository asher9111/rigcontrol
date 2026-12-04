package netguard

import (
	"net"
	"reflect"
	"testing"
)

func ipnet(s string) net.Addr {
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	n.IP = ip
	return n
}

func TestLANAddrs_PrefersIPv4OfUpNonLoopback(t *testing.T) {
	ifs := []iface{
		{name: "lo", flags: net.FlagUp | net.FlagLoopback, addrs: []net.Addr{ipnet("127.0.0.1/8"), ipnet("::1/128")}},
		{name: "Ethernet", flags: net.FlagUp, addrs: []net.Addr{ipnet("fe80::1/64"), ipnet("192.168.1.20/24")}},
		{name: "down", flags: 0, addrs: []net.Addr{ipnet("192.168.7.7/24")}},
		{name: "Wi-Fi", flags: net.FlagUp, addrs: []net.Addr{ipnet("10.0.0.5/8"), ipnet("169.254.3.4/16")}},
		{name: "wan", flags: net.FlagUp, addrs: []net.Addr{ipnet("8.8.8.8/24"), ipnet("2001:db8::5/64")}},
		{name: "dup", flags: net.FlagUp, addrs: []net.Addr{ipnet("192.168.1.20/24")}},
	}
	got := lanAddrs(ifs, 47800, nil)
	want := []string{"192.168.1.20:47800", "10.0.0.5:47800"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// An allowlisted public range counts as LAN.
	_, ext, _ := net.ParseCIDR("8.8.8.0/24")
	got = lanAddrs(ifs, 47800, []*net.IPNet{ext})
	if len(got) != 3 || got[2] != "8.8.8.8:47800" {
		t.Fatalf("with allowlist: %v", got)
	}
}

func TestLANAddrs_LinkLocalOnlyWhenNothingElse(t *testing.T) {
	ifs := []iface{
		{name: "Ethernet", flags: net.FlagUp, addrs: []net.Addr{ipnet("fe80::1/64"), ipnet("169.254.3.4/16")}},
	}
	got := lanAddrs(ifs, 47800, nil)
	want := []string{"[fe80::1%Ethernet]:47800", "169.254.3.4:47800"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := lanAddrs(nil, 47800, nil); len(got) != 0 {
		t.Fatalf("no interfaces: %v", got)
	}
}

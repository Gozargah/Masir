package systemdns

import (
	"net/netip"
	"slices"
	"testing"
)

func TestTheServersOfWindowsAdapters(t *testing.T) {
	addrs := func(list ...string) (out []netip.Addr) {
		for _, a := range list {
			out = append(out, netip.MustParseAddr(a))
		}
		return out
	}
	got := adapterServers([]adapter{
		{"Wi-Fi", adapterWiFi, true, true, addrs("192.168.1.1", "fe80::1%12", "fec0:0:0:ffff::1%1", "fec0:0:0:ffff::2%1", "192.168.1.1")},
		{"Masir", 53, true, true, addrs("127.0.0.1")},
		{"another VPN", 53, true, true, addrs("10.8.0.1")},
		{"Ethernet", adapterEthernet, true, true, addrs("127.0.0.1", "10.0.0.1")},
		{"a cable that isn't plugged in", adapterEthernet, false, true, addrs("10.0.1.1")},
		{"a virtual machine's switch", adapterEthernet, true, false, addrs("172.20.0.1")},
		{"a network without DNS", adapterEthernet, true, true, nil},
	})
	want := []NetworkServer{
		{netip.MustParseAddrPort("192.168.1.1:53"), "Wi-Fi"},
		{netip.MustParseAddrPort("[fe80::1%12]:53"), "Wi-Fi"},
		{netip.MustParseAddrPort("10.0.0.1:53"), "Ethernet"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

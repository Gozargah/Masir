package systemdns

import (
	"context"
	"net/netip"
	"slices"
	"testing"
)

func TestTheNetworksServersAreTheOnesOfItsInterface(t *testing.T) {
	got := serviceServers([]networkService{
		{iface: "en0", servers: []string{"192.168.1.1", "fe80::1%en0", "192.168.1.1", "nonsense"}},
		{iface: "utun4", servers: []string{"100.100.100.100"}}, // a VPN
		{iface: "", servers: []string{"10.0.0.1"}},             // not up
		{iface: "en7", servers: []string{"127.0.0.1", "10.0.0.1"}},
	})
	want := []NetworkServer{
		{netip.MustParseAddrPort("192.168.1.1:53"), "en0"},
		{netip.MustParseAddrPort("[fe80::1%en0]:53"), "en0"},
		{netip.MustParseAddrPort("10.0.0.1:53"), "en7"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// It reads the actual store, which any network may have filled, without changing it.
func TestNativeReadNetworkServers(t *testing.T) {
	servers, err := NetworkServers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		if !s.Addr.IsValid() || s.Addr.Addr().IsLoopback() || s.Interface == "" {
			t.Errorf("unusable server %+v", s)
		}
	}
}

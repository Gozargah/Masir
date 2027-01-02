package systemdns

import "net/netip"

// The kinds of adapters that a network with a sign-in can be on, as Windows numbers them.
const (
	adapterEthernet = 6  // IF_TYPE_ETHERNET_CSMACD
	adapterWiFi     = 71 // IF_TYPE_IEEE80211
)

// adapter is what Windows says about one.
type adapter struct {
	name    string
	kind    uint32
	up      bool
	gateway bool // it has a way out, unlike a virtual machine's switch
	servers []netip.Addr
}

// unusedIPv6Servers are the addresses that Windows lists for an adapter without an IPv6 DNS
// server. Nothing is there.
var unusedIPv6Servers = netip.MustParsePrefix("fec0:0:0:ffff::/64")

// adapterServers picks the DNS servers of the networks that this computer is on. Masir's own
// adapter is of another kind, and so are those of most VPNs.
func adapterServers(adapters []adapter) []NetworkServer {
	var list []NetworkServer
	for _, a := range adapters {
		if !a.up || !a.gateway || a.kind != adapterEthernet && a.kind != adapterWiFi {
			continue
		}
		for _, server := range a.servers {
			if !unusedIPv6Servers.Contains(server.WithZone("")) {
				list = addServer(list, server.String(), a.name)
			}
		}
	}
	return list
}

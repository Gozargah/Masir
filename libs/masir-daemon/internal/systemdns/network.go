package systemdns

import (
	"net/netip"
	"slices"
)

// NetworkServer is a DNS server that a network gave this computer. The system itself asks
// Masir's resolver while the tunnel runs; see package signin for who still asks these.
type NetworkServer struct {
	Addr      netip.AddrPort
	Interface string // the interface of that network; empty where the system doesn't tell
}

// addServer adds the server that text names, an address with or without a port, unless it is
// this computer, as Masir's own resolver is.
func addServer(list []NetworkServer, text, iface string) []NetworkServer {
	at, err := netip.ParseAddrPort(text)
	if ip, ipErr := netip.ParseAddr(text); ipErr == nil {
		at, err = netip.AddrPortFrom(ip, 53), nil
	}
	if err != nil {
		return list
	}
	ip := at.Addr().Unmap()
	s := NetworkServer{Addr: netip.AddrPortFrom(ip, at.Port()), Interface: iface}
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

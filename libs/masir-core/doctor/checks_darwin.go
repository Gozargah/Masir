//go:build darwin

package doctor

import (
	"net"
	"syscall"

	"golang.org/x/net/route"
)

// peerInterfaceFor finds the interface whose point-to-point peer is ip. macOS
// configures Xray's TUN as utunN inet <gateway+1> --> <gateway>: the gateway is
// the link's peer, not one of the interface's own addresses, so net.Interfaces
// alone cannot see it. Reading the routing table's interface addresses does.
func peerInterfaceFor(ip string) (string, error) {
	target := net.ParseIP(ip)
	if target == nil {
		return "", nil
	}
	rib, err := route.FetchRIB(syscall.AF_UNSPEC, syscall.NET_RT_IFLIST2, 0)
	if err != nil {
		return "", err
	}
	msgs, err := route.ParseRIB(syscall.NET_RT_IFLIST2, rib)
	if err != nil {
		return "", err
	}
	index := peerInterfaceIndex(msgs, target)
	if index == 0 {
		return "", nil
	}
	ifi, err := net.InterfaceByIndex(index)
	if err != nil || ifi.Flags&net.FlagPointToPoint == 0 {
		// Only a point-to-point link has a peer; a broadcast address in the same
		// slot of an ordinary interface is not the tunnel's gateway.
		return "", nil
	}
	return ifi.Name, nil
}

// peerInterfaceIndex returns the index of the point-to-point interface whose
// peer address is target, or 0. Pulled out so the parsing can be tested without
// a live TUN. The interface-address message carries the link's far end in the
// broadcast slot for a point-to-point link, but not the link's own flags, so the
// address equality is what identifies it.
func peerInterfaceIndex(msgs []route.Message, target net.IP) int {
	for _, m := range msgs {
		iam, ok := m.(*route.InterfaceAddrMessage)
		if !ok || len(iam.Addrs) <= syscall.RTAX_BRD {
			continue
		}
		if addr := routeAddrIP(iam.Addrs[syscall.RTAX_BRD]); addr != nil && addr.Equal(target) {
			return iam.Index
		}
	}
	return 0
}

// routeAddrIP converts the routing table's address types to net.IP.
func routeAddrIP(a route.Addr) net.IP {
	switch a := a.(type) {
	case *route.Inet4Addr:
		return net.IP(a.IP[:])
	case *route.Inet6Addr:
		return net.IP(a.IP[:])
	}
	return nil
}

// tailscaleSelfPeered reports whether iface is a point-to-point link whose peer
// address equals one of ips. Tailscale's macOS utun uses the same address at
// both ends; Masir's TUN has a distinct gateway peer, and ordinary uplinks are
// not point-to-point self-peered.
func tailscaleSelfPeered(iface net.Interface, ips []net.IP) bool {
	if iface.Flags&net.FlagPointToPoint == 0 {
		return false
	}
	rib, err := route.FetchRIB(syscall.AF_UNSPEC, syscall.NET_RT_IFLIST2, 0)
	if err != nil {
		return false
	}
	msgs, err := route.ParseRIB(syscall.NET_RT_IFLIST2, rib)
	if err != nil {
		return false
	}
	return selfPeeredIndex(msgs, iface.Index, ips)
}

func selfPeeredIndex(msgs []route.Message, index int, ips []net.IP) bool {
	for _, m := range msgs {
		iam, ok := m.(*route.InterfaceAddrMessage)
		if !ok || iam.Index != index || len(iam.Addrs) <= syscall.RTAX_BRD {
			continue
		}
		local := routeAddrIP(iam.Addrs[syscall.RTAX_IFA])
		peer := routeAddrIP(iam.Addrs[syscall.RTAX_BRD])
		if local == nil || peer == nil || !local.Equal(peer) {
			continue
		}
		for _, ip := range ips {
			if ip.Equal(local) {
				return true
			}
		}
	}
	return false
}

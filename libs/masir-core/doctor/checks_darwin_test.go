//go:build darwin

package doctor

import (
	"net"
	"syscall"
	"testing"

	"golang.org/x/net/route"
)

// Xray's TUN on macOS is utunN inet 10.10.20.2 --> 10.10.20.1: the gateway is the
// point-to-point peer, in the routing message's broadcast slot, not a local
// address. This is the shape the tunnel check must read.
func TestPeerInterfaceIndex(t *testing.T) {
	addrs := make([]route.Addr, syscall.RTAX_MAX)
	addrs[syscall.RTAX_IFA] = &route.Inet4Addr{IP: [4]byte{10, 10, 20, 2}}
	addrs[syscall.RTAX_BRD] = &route.Inet4Addr{IP: [4]byte{10, 10, 20, 1}}
	msgs := []route.Message{
		&route.InterfaceAddrMessage{Index: 42, Addrs: addrs},
	}
	if got := peerInterfaceIndex(msgs, net.ParseIP("10.10.20.1")); got != 42 {
		t.Fatalf("peerInterfaceIndex(gateway) = %d, want 42", got)
	}
	if got := peerInterfaceIndex(msgs, net.ParseIP("10.10.20.9")); got != 0 {
		t.Fatalf("peerInterfaceIndex(other) = %d, want 0", got)
	}
}

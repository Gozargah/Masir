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

func TestSelfPeeredIndex(t *testing.T) {
	addrs := make([]route.Addr, syscall.RTAX_MAX)
	addrs[syscall.RTAX_IFA] = &route.Inet4Addr{IP: [4]byte{100, 64, 1, 2}}
	addrs[syscall.RTAX_BRD] = &route.Inet4Addr{IP: [4]byte{100, 64, 1, 2}}
	msgs := []route.Message{&route.InterfaceAddrMessage{Index: 7, Addrs: addrs}}
	if !selfPeeredIndex(msgs, 7, []net.IP{net.ParseIP("100.64.1.2")}) {
		t.Fatal("self-peered Tailscale address not detected")
	}
	if selfPeeredIndex(msgs, 8, []net.IP{net.ParseIP("100.64.1.2")}) {
		t.Fatal("self-peered address matched a different interface")
	}
	addrs[syscall.RTAX_BRD] = &route.Inet4Addr{IP: [4]byte{100, 64, 1, 1}}
	if selfPeeredIndex(msgs, 7, []net.IP{net.ParseIP("100.64.1.2")}) {
		t.Fatal("a normal TUN gateway peer was treated as Tailscale")
	}
}

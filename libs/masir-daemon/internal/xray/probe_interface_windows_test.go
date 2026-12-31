package xray

import (
	"context"
	"math/bits"
	"net"
	"syscall"
	"testing"

	"github.com/xtls/xray-core/proxy/tun"
	"golang.org/x/sys/windows"
)

const unicastIf = 31 // IP_UNICAST_IF and IPV6_UNICAST_IF

// windowsBinder returns the controller a helper installs, for a TUN of the given index.
func windowsBinder(t *testing.T, tunIndex int) (*tun.InterfaceUpdater, func(string, string, syscall.RawConn) error) {
	t.Helper()
	updater := new(tun.InterfaceUpdater)
	binder, ok := any(updater).(probeSocketBinder)
	if !ok {
		t.Skip("stock dependency build")
	}
	index := func(string) (int, error) { return tunIndex, nil }
	return updater, bindOutside("tun", binder, index, func() { t.Error("the TUN counts as gone") })
}

// openBound opens a socket as a dial to peer would, without sending anything, and returns
// the interface that Windows says it is bound to.
func openBound(network, peer string, bind func(string, string, syscall.RawConn) error) (int, error) {
	bound := 0
	lc := net.ListenConfig{Control: func(network, _ string, c syscall.RawConn) error {
		if err := bind(network, peer, c); err != nil {
			return err
		}
		level := windows.IPPROTO_IP
		if network == "tcp6" || network == "udp6" {
			level = windows.IPPROTO_IPV6
		}
		var err error
		if controlErr := c.Control(func(fd uintptr) { bound, err = windows.GetsockoptInt(windows.Handle(fd), level, unicastIf) }); controlErr != nil {
			return controlErr
		}
		return err
	}}
	if network == "udp4" || network == "udp6" {
		conn, err := lc.ListenPacket(context.Background(), network, ":0")
		if err == nil {
			conn.Close()
		}
		return bound, err
	}
	l, err := lc.Listen(context.Background(), network, ":0")
	if err == nil {
		l.Close()
	}
	return bound, err
}

func TestWindowsProbeSocketsAreBound(t *testing.T) {
	const noInterface = 0x7ffffff0
	updater, bind := windowsBinder(t, noInterface)
	for network, peer := range map[string]string{
		"tcp4": "192.0.2.1:443", "udp4": "192.0.2.1:443",
		"tcp6": "[2001:db8::1]:443", "udp6": "[2001:db8::1]:443",
	} {
		t.Run(network, func(t *testing.T) {
			bound, err := openBound(network, peer, bind)
			outbound := updater.Get()
			if outbound == nil {
				t.Skip("this machine has no default route")
			}
			if err != nil {
				if network == "tcp6" || network == "udp6" {
					t.Skipf("%s has no IPv6: %v", outbound.Name, err) // refused, not sent elsewhere
				}
				t.Fatal(err)
			}
			// Windows takes the index for IPv4 in network byte order.
			if swapped := int(bits.ReverseBytes32(uint32(bound))); bound != outbound.Index && swapped != outbound.Index {
				t.Fatalf("bound to interface %d, want %d", bound, outbound.Index)
			}
		})
	}
}

// The interface the routes lead to stands in for the TUN here.
func TestWindowsProbeNeverUsesTheExcludedInterface(t *testing.T) {
	updater, _ := windowsBinder(t, 0)
	updater.Update()
	route := updater.Get()
	if route == nil {
		t.Skip("this machine has no default route")
	}
	other, bind := windowsBinder(t, route.Index)
	_, err := openBound("tcp4", "192.0.2.1:443", bind)
	if iface := other.Get(); iface == nil {
		if err == nil {
			t.Fatal("a socket without an outbound interface was left to the routes")
		}
	} else if iface.Index == route.Index {
		t.Fatal("bound to the excluded interface")
	}
}

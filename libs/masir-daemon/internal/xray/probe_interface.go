package xray

import (
	"net"
	"strings"
	"syscall"
	"time"
)

// AutoDirectControl finds the interface carrying the default route and returns
// a controller that keeps direct sockets off it when it is a Masir TUN. CLI
// helpers use it when they do not have the daemon's running state.
func AutoDirectControl() func(network, address string, c syscall.RawConn) error {
	name := defaultRouteInterfaceName()
	if !isMasirTunName(name) {
		return nil
	}
	return DirectControl(name)
}

// defaultRouteInterfaceName uses a UDP connect (which sends no packets) to ask
// the kernel which local address, and therefore interface, the default route
// would use.
func defaultRouteInterfaceName() string {
	for _, probe := range []struct {
		network string
		address string
	}{
		{"udp4", "1.1.1.1:53"},
		{"udp6", "[2606:4700:4700::1111]:53"},
	} {
		conn, err := net.DialTimeout(probe.network, probe.address, time.Second)
		if err != nil {
			continue
		}
		local, ok := conn.LocalAddr().(*net.UDPAddr)
		conn.Close()
		if !ok || local.IP == nil {
			continue
		}
		if name := interfaceNameForIP(local.IP); name != "" {
			return name
		}
	}
	return ""
}

func interfaceNameForIP(target net.IP) string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range interfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip != nil && ip.Equal(target) {
				return iface.Name
			}
		}
	}
	return ""
}

func isMasirTunName(name string) bool {
	if !strings.HasPrefix(name, "utun") || len(name) == len("utun") {
		return false
	}
	for _, r := range name[len("utun"):] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

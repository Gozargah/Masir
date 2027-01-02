package systemdns

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// networkService is what macOS's dynamic store says about a service that is up.
type networkService struct {
	iface   string
	servers []string
}

// NetworkServers lists the DNS servers that DHCP or the router gave. Masir's override, and
// servers that a person typed in, are in the store's Setup part, which isn't read here.
func NetworkServers(context.Context) ([]NetworkServer, error) {
	n, err := newNative()
	if err != nil {
		return nil, err
	}
	services, err := n.networkServices()
	return serviceServers(services), err
}

func serviceServers(services []networkService) []NetworkServer {
	var list []NetworkServer
	for _, s := range services {
		// Wi-Fi, Ethernet and phones on USB. Not a VPN: it has a DNS of its own.
		if !strings.HasPrefix(s.iface, "en") {
			continue
		}
		for _, server := range s.servers {
			list = addServer(list, server, s.iface)
		}
	}
	return list
}

func (n *native) networkServices() ([]networkService, error) {
	name := n.str("Masir network DNS")
	defer n.release(name)
	store := n.storeCreate(0, name, 0, 0)
	if store == 0 {
		return nil, n.err("open the network state")
	}
	defer n.release(store)
	pattern := n.str("State:/Network/Service/[^/]+/DNS")
	defer n.release(pattern)
	found := n.storeKeys(store, pattern)
	if found == 0 {
		return nil, n.err("list the network's DNS")
	}
	defer n.release(found)
	keys := n.strings(found)
	slices.Sort(keys)
	var services []networkService
	for _, key := range keys {
		var s networkService
		n.storeEntry(store, key, "ServerAddresses", func(v uintptr) { s.servers = n.strings(v) })
		n.storeEntry(store, strings.TrimSuffix(key, "DNS")+"IPv4", "InterfaceName", func(v uintptr) { s.iface = n.text(v) })
		services = append(services, s)
	}
	return services, nil
}

// storeEntry hands a field of a dictionary in the store to use, if it is there.
func (n *native) storeEntry(store uintptr, key, field string, use func(uintptr)) {
	k, f := n.str(key), n.str(field)
	defer n.release(k)
	defer n.release(f)
	dict := n.storeValue(store, k)
	if dict == 0 {
		return
	}
	defer n.release(dict)
	if v := n.dictGet(dict, f); v != 0 {
		use(v)
	}
}

// Dialer reaches the server over its own network. Without the binding, one that isn't on the
// local network would be asked through the tunnel.
func (s NetworkServer) Dialer() *net.Dialer {
	return &net.Dialer{Control: func(network, _ string, conn syscall.RawConn) error {
		iface, err := net.InterfaceByName(s.Interface)
		if err != nil {
			return fmt.Errorf("interface %q: %w", s.Interface, err)
		}
		level, option := unix.IPPROTO_IP, unix.IP_BOUND_IF
		if strings.HasSuffix(network, "6") {
			level, option = unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF
		}
		var bound error
		err = conn.Control(func(fd uintptr) { bound = unix.SetsockoptInt(int(fd), level, option, iface.Index) })
		if err != nil {
			return err
		}
		return bound
	}}
}

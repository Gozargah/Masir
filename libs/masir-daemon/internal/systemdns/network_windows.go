package systemdns

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// NetworkServers lists the DNS servers of the Ethernet and Wi-Fi adapters, as Windows itself
// would ask them without the tunnel. Masir doesn't change these: the tunnel's filter only
// keeps every program but Masir from asking them.
func NetworkServers(context.Context) ([]NetworkServer, error) {
	adapters, err := readAdapters()
	return adapterServers(adapters), err
}

func readAdapters() ([]adapter, error) {
	const flags = windows.GAA_FLAG_INCLUDE_GATEWAYS | windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST
	size := uint32(15 << 10) // what Microsoft suggests to begin with
	var buf []byte
	for range 4 { // the list can grow between two calls
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			buf = nil
			continue
		}
		if errors.Is(err, windows.ERROR_NO_DATA) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("list the network adapters: %w", err)
		}
		break
	}
	if buf == nil {
		return nil, errors.New("list the network adapters: the list keeps growing")
	}
	var list []adapter
	for a := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); a != nil; a = a.Next {
		found := adapter{
			name:    windows.UTF16PtrToString(a.FriendlyName),
			kind:    a.IfType,
			up:      a.OperStatus == windows.IfOperStatusUp,
			gateway: a.FirstGatewayAddress != nil,
		}
		for s := a.FirstDnsServerAddress; s != nil; s = s.Next {
			if addr, ok := socketAddr(s.Address); ok {
				found.servers = append(found.servers, addr)
			}
		}
		list = append(list, found)
	}
	return list, nil
}

func socketAddr(a windows.SocketAddress) (netip.Addr, bool) {
	if a.Sockaddr == nil {
		return netip.Addr{}, false
	}
	sa, err := a.Sockaddr.Sockaddr()
	if err != nil {
		return netip.Addr{}, false
	}
	switch sa := sa.(type) {
	case *syscall.SockaddrInet4:
		return netip.AddrFrom4(sa.Addr), true
	case *syscall.SockaddrInet6:
		addr := netip.AddrFrom16(sa.Addr)
		if addr.IsLinkLocalUnicast() && sa.ZoneId != 0 {
			addr = addr.WithZone(strconv.FormatUint(uint64(sa.ZoneId), 10))
		}
		return addr, true
	}
	return netip.Addr{}, false
}

// Dialer reaches the server over its own adapter. Without the binding, one that isn't on the
// local network would be asked through the tunnel. The tunnel's filter lets it pass, as it
// does all of Masir's own connections.
func (s NetworkServer) Dialer() *net.Dialer {
	return &net.Dialer{Control: func(network, _ string, conn syscall.RawConn) error {
		iface, err := net.InterfaceByName(s.Interface)
		if err != nil {
			return fmt.Errorf("adapter %q: %w", s.Interface, err)
		}
		const unicastInterface = 31 // IP_UNICAST_IF and IPV6_UNICAST_IF
		level, index := windows.IPPROTO_IP, networkOrder(uint32(iface.Index))
		if strings.HasSuffix(network, "6") {
			level, index = windows.IPPROTO_IPV6, uint32(iface.Index)
		}
		var bound error
		err = conn.Control(func(fd uintptr) {
			bound = windows.SetsockoptInt(windows.Handle(fd), level, unicastInterface, int(int32(index)))
		})
		if err != nil {
			return err
		}
		return bound
	}}
}

// networkOrder is how Windows wants the index for IPv4, and only for IPv4.
func networkOrder(index uint32) uint32 {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], index)
	return binary.NativeEndian.Uint32(b[:])
}

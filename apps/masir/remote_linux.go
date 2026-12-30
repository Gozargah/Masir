package main

import (
	"net/netip"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func remoteDesktop() bool { return false }

// progressOf reads the session's connection from the kernel, as `ss -ti` does; no privilege
// is needed.
func progressOf(s sshSession) (tcpProgress, bool) {
	// sshd can take IPv4 on an IPv6 socket, so the address doesn't say which list has it.
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		found, _ := netlink.SocketDiagTCPInfo(family) // an interrupted dump is still useful
		for _, f := range found {
			if f.InetDiagMsg == nil || f.TCPInfo == nil {
				continue
			}
			id := f.InetDiagMsg.ID
			local, _ := netip.AddrFromSlice(id.Source)
			remote, _ := netip.AddrFromSlice(id.Destination)
			if netip.AddrPortFrom(local.Unmap(), id.SourcePort) == withoutZone(s.server) &&
				netip.AddrPortFrom(remote.Unmap(), id.DestinationPort) == withoutZone(s.client) {
				return tcpProgress{
					acked:    f.TCPInfo.Bytes_acked,
					inFlight: uint64(f.TCPInfo.Unacked) * uint64(f.TCPInfo.Snd_mss),
				}, true
			}
		}
	}
	return tcpProgress{}, false
}

func withoutZone(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().WithZone(""), a.Port())
}

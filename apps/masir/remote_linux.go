package main

import (
	"bytes"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/Gozargah/Masir/libs/masir-core/tunroute"
)

func remoteDesktop() bool { return false }

var procDir = "/proc" // tests have their own

func processAt(pid int) (process, bool) {
	dir := filepath.Join(procDir, strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return process{}, false
	}
	// "pid (name) state parent …", and the name can hold spaces and parentheses.
	from, to := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
	if from < 0 || to < from {
		return process{}, false
	}
	p := process{name: string(stat[from+1 : to])}
	if f := strings.Fields(string(stat[to+1:])); len(f) > 1 {
		p.parent, _ = strconv.Atoi(f[1])
	}
	env, _ := os.ReadFile(filepath.Join(dir, "environ"))
	for v := range bytes.SplitSeq(env, []byte{0}) {
		name, value, _ := strings.Cut(string(v), "=")
		if value == "" || !slices.Contains(sshVariables, name) {
			continue
		}
		p.ssh = true
		if name == "SSH_CONNECTION" {
			p.sshConnection = value
		}
	}
	return p, true
}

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

// wayBack names the way that what s sends to its client takes. That isn't the way of a new
// connection to the client: while the tunnel runs, the daemon keeps replies out of it, by a
// mark or by their source address (docs/linux-tun-routing.md).
func wayBack(s sshSession) (string, bool) {
	reply := &netlink.RouteGetOptions{SrcAddr: s.server.Addr().AsSlice(), Mark: tunroute.ReplyMark}
	routes, err := netlink.RouteGetWithOptions(s.client.Addr().AsSlice(), reply)
	if err != nil || len(routes) == 0 { // a link-local client, whose interface is in the address
		return sourceToward(s.client)
	}
	return fmt.Sprintf("%d via %s", routes[0].LinkIndex, routes[0].Gw), true
}

func withoutZone(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().WithZone(""), a.Port())
}

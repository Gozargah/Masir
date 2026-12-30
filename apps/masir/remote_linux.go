package main

import (
	"bytes"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"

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

// ancestorEnv is name in the environment of the nearest process above this one that has it.
func ancestorEnv(name string) string {
	for pid := os.Getppid(); pid > 1; pid = parentOf(pid) {
		env, _ := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
		for _, kv := range bytes.Split(env, []byte{0}) {
			if v, ok := strings.CutPrefix(string(kv), name+"="); ok && v != "" {
				return v
			}
		}
	}
	return ""
}

// parentOf is the parent of pid, 0 when it can't be read.
func parentOf(pid int) int {
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	// "pid (name) state ppid ...", and the name can hold anything.
	f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(f) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(f[1])
	return ppid
}

package main

import (
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

func remoteDesktop() bool { return false }

// processAt leaves out the connection, as on macOS: without it only a person at a terminal
// can keep a tunnel, or --yes. ps is by its own path, for root.
func processAt(pid int) (process, bool) {
	out, err := ps("-o", "ppid=", "-o", "comm=", "-p", strconv.Itoa(pid))
	parent, name, ok := strings.Cut(strings.TrimSpace(string(out)), " ")
	id, bad := strconv.Atoi(parent)
	if err != nil || bad != nil || !ok {
		return process{unanswered: psSilent.Load()}, false
	}
	return process{name: strings.TrimSpace(name), parent: id}, true
}

// wayBack names the interface that what s sends to its client leaves by. The routes send a
// client on another network into the tunnel, but there the daemon recognizes replies and
// sends them on through its second routing table, unless pf keeps it from that
// (docs/freebsd.md).
func wayBack(s sshSession) (string, bool) {
	name := interfaceToward(s.client.Addr())
	if strings.HasPrefix(name, "masir") {
		if state, err := os.ReadFile(paths.InboundFile); err == nil && strings.TrimSpace(string(state)) != paths.InboundPFState {
			name = interfaceToward(s.client.Addr(), "/usr/sbin/setfib", "1")
		}
	}
	return name, name != ""
}

func interfaceToward(addr netip.Addr, through ...string) string {
	argv := append(through, "/sbin/route", "-n", "get", addr.String())
	if addr.Is6() {
		argv = append(through, "/sbin/route", "-n", "get", "-inet6", addr.String())
	}
	out, _ := command.Output(appCtx, limits.Local, exec.Command(argv[0], argv[1:]...))
	for line := range strings.Lines(string(out)) {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "interface: "); ok {
			return name
		}
	}
	return ""
}

package systemdns

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// sysClassNet is replaced in tests.
var sysClassNet = "/sys/class/net"

// NetworkServers lists the DNS servers of the links that are a network card's, as
// systemd-resolved has them. Without it, /etc/resolv.conf still names the network's: there
// the firewall rule alone brings lookups to Masir.
func NetworkServers(ctx context.Context) ([]NetworkServer, error) {
	return networkServers(ctx, func(ctx context.Context) ([]byte, error) {
		return exec.CommandContext(ctx, "resolvectl", "dns").Output()
	})
}

func networkServers(ctx context.Context, resolvectl func(context.Context) ([]byte, error)) ([]NetworkServer, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	var list []NetworkServer
	if out, err := resolvectl(ctx); err == nil {
		links := parseResolvectlLinks(string(out))
		for _, name := range slices.Sorted(maps.Keys(links)) {
			if !isNetworkCard(name) {
				continue
			}
			for _, server := range strings.Fields(links[name]) {
				// A server name for DNS over TLS comes after the address.
				server, _, _ = strings.Cut(server, "#")
				list = addServer(list, server, name)
			}
		}
		return list, nil
	}
	data, err := os.ReadFile(resolvConf)
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "nameserver" {
			list = addServer(list, f[1], "")
		}
	}
	return list, nil
}

// isNetworkCard tells Ethernet and Wi-Fi from tunnels: those have another type, or, as a TAP
// device, flags of their own.
func isNetworkCard(name string) bool {
	const ethernet = "1"
	dir := filepath.Join(sysClassNet, name)
	kind, err := os.ReadFile(filepath.Join(dir, "type"))
	if err != nil || strings.TrimSpace(string(kind)) != ethernet {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "tun_flags"))
	return errors.Is(err, fs.ErrNotExist)
}

// Dialer reaches the server outside the tunnel. The mark does that: a routing rule sends it
// to the main table, and the firewall rule lets it pass. Without the mark the question would
// come back to Masir, so a socket that can't have it isn't used.
func (s NetworkServer) Dialer() *net.Dialer {
	return &net.Dialer{Control: func(_, _ string, conn syscall.RawConn) error {
		var marked error
		err := conn.Control(func(fd uintptr) {
			marked = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, SocketMark)
		})
		if err != nil {
			return err
		}
		return marked
	}}
}

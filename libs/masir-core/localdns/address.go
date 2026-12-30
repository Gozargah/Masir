// Package localdns holds the loopback address Masir's local DNS listener
// uses. The listener itself lives in the daemon; the CLI and doctor read the
// same address here so status and diagnostics agree with what the daemon binds.
package localdns

import (
	"net"
	"runtime"
	"strings"
)

// Address returns the loopback address the local resolver listens on. Linux
// uses 127.0.2.2 so it cannot collide with a resolver on 127.0.0.1 or with
// systemd-resolved's 127.0.0.53/54 stubs (which Tailscale also ignores as base
// resolvers). macOS and Windows only bind 127.0.0.1 without a loopback alias.
func Address() string {
	if runtime.GOOS == "linux" {
		return "127.0.2.2"
	}
	return "127.0.0.1"
}

// ListenAddress is Address with the standard DNS port.
func ListenAddress() string {
	return net.JoinHostPort(Address(), "53")
}

// Endpoint is where the system's lookups go while the tunnel is up. It is ListenAddress,
// except on FreeBSD: there the system asks the tunnel's gateway, which Xray answers, and
// the daemon has no listener of its own. tunGateway is the tunnel's address with its prefix.
func Endpoint(tunGateway string) (address string, loopback bool) {
	return endpoint(runtime.GOOS, tunGateway)
}

func endpoint(goos, tunGateway string) (address string, loopback bool) {
	gateway, _, _ := strings.Cut(strings.TrimSpace(tunGateway), "/")
	if goos == "freebsd" && gateway != "" {
		return net.JoinHostPort(gateway, "53"), false
	}
	return ListenAddress(), true
}

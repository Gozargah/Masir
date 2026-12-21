package systemdns

import (
	"context"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
	"time"
)

// Verify the local route without querying an external server. Upstream reachability
// is not a prerequisite for installing system DNS (or for connecting while offline).
func checkRoutes(ctx context.Context, name string, servers []string) error {
	return checkRoutesWith(ctx, name, servers, func(ctx context.Context, path string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, path, args...).CombinedOutput()
	})
}

func checkRoutesWith(ctx context.Context, name string, servers []string, run func(context.Context, string, ...string) ([]byte, error)) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("TUN interface name is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, server := range servers {
		ip, err := netip.ParseAddr(server)
		if err != nil {
			return fmt.Errorf("DNS server %q is not a routable TUN destination", server)
		}
		if ip.IsLoopback() {
			// The OS resolver is Masir's own loopback listener; it does not
			// need a route through the TUN. The upstream TUN DNS endpoint is
			// checked separately with CheckTunRoute.
			continue
		}
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.Zone() != "" {
			return fmt.Errorf("DNS server %q is not a routable TUN destination", server)
		}
		family := "-inet"
		if ip.Is6() {
			family = "-inet6"
		}
		out, err := run(ctx, "/sbin/route", "-n", "get", family, server)
		if err != nil {
			return fmt.Errorf("route to DNS server %s: %w: %s", server, err, out)
		}
		if routeInterface(string(out)) != name {
			return fmt.Errorf("DNS server %s is not routed through %s", server, name)
		}
	}
	return nil
}

// CheckTunRoute verifies that a TUN DNS upstream address routes through name.
func CheckTunRoute(ctx context.Context, name, server string) error {
	return checkRoutes(ctx, name, []string{server})
}

func routeInterface(output string) string {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "interface:" {
			return fields[1]
		}
	}
	return ""
}

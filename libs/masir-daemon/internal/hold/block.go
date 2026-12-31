//go:build darwin || freebsd || linux || windows

package hold

import (
	"io"
	"net/netip"
	"runtime"
	"slices"
	"strings"

	"github.com/xtls/xray-core/proxy/tun"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/compose"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

// noResolver is an address in xray.HoldAddress's network, where a lookup gets no answer.
const noResolver = "192.0.2.2"

// block opens the TUN that takes the traffic. It is Xray's, as the daemon's is, so it
// works wherever that one does. What arrives there is dropped.
func block(keepDNS bool) (io.Closer, error) {
	t, err := tun.NewTun(config(runtime.GOOS, compose.TunName(), keepDNS, compose.NoIPv6()))
	if err != nil {
		return nil, err
	}
	if err := t.Start(); err != nil {
		_ = t.Close()
		return nil, err
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "freebsd" {
		return refuse(t), nil
	}
	return t, nil // Linux connections go on afterwards, and Windows ends them itself
}

func config(goos, name string, keepDNS, noIPv6 bool) *tun.Config {
	c := &tun.Config{Name: name, MTU: 1500, AutoSystemRoutingTable: routes(goos)}
	if noIPv6 { // the system refuses such a route, and one refusal fails the hold
		c.AutoSystemRoutingTable = slices.DeleteFunc(c.AutoSystemRoutingTable, func(r string) bool { return strings.Contains(r, ":") })
	}
	switch goos {
	case "linux":
		// Without an address the system picks one from another interface for new
		// connections. They keep it when the hold ends, so they go on instead of hanging.
	case "windows":
		c.Name, c.Desc = "Masir Hold", "Masir"
		c.Gateway = []string{xray.HoldAddress}
		// For a system with IPv6 half off, where the routes don't take it: see the daemon's
		// own TUN. Elsewhere it does nothing.
		c.AutoSystemWfpBlockLeak = []string{"misconfigtun"}
		if keepDNS {
			// The local network's route is more specific than any here, and that is where
			// most resolvers are. macOS and Linux keep the daemon's own override instead.
			c.AutoSystemWfpBlockLeak = append(c.AutoSystemWfpBlockLeak, "dns")
			c.DNS = []string{noResolver} // the filter needs one that it lets lookups go to
		}
	default:
		c.Gateway = []string{xray.HoldAddress}
	}
	return c
}

// routes are the daemon's own, each cut in two: the more specific route wins, whichever of
// the TUNs is there. Networks with a route of their own keep it, as they do beside the
// daemon's: the local network, Tailscale.
func routes(goos string) []string {
	whole := []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}
	if goos == "darwin" || goos == "freebsd" {
		// There Xray routes 1.0.0.0/8, 2.0.0.0/7, 4.0.0.0/6 and so on, up to 128.0.0.0/1,
		// and the same for IPv6.
		whole = nil
		for i := range 8 {
			whole = append(whole,
				netip.PrefixFrom(netip.AddrFrom4([4]byte{1 << i}), 8-i),
				netip.PrefixFrom(netip.AddrFrom16([16]byte{1 << i}), 8-i))
		}
	}
	var out []string
	for _, p := range whole {
		upper := p.Addr().AsSlice()
		upper[p.Bits()/8] |= 1 << (7 - p.Bits()%8)
		second, _ := netip.AddrFromSlice(upper)
		for _, a := range []netip.Addr{p.Addr(), second} {
			out = append(out, netip.PrefixFrom(a, p.Bits()+1).String())
		}
	}
	return out
}

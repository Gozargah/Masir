package xray

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-core/localdns"
	"github.com/xtls/xray-core/transport/internet"
)

var errNoProbeDNS = errors.New("no DNS server outside the tunnel")

// While the TUN runs, the system's resolver answers through it, whoever asks. A probe asks
// the plain DNS servers of the settings instead, as the running Xray does for the names of
// proxy servers, and its sockets leave by the physical network.

// probeDNSServers returns servers, IPs with or without a port, as addresses to dial.
// Masir's own listener isn't one: it leads into the tunnel.
func probeDNSServers(servers []string) []string {
	var out []string
	for _, s := range servers {
		if ip, err := netip.ParseAddr(s); err == nil {
			s = netip.AddrPortFrom(ip.Unmap(), 53).String()
		}
		if _, err := netip.ParseAddrPort(s); err == nil && s != localdns.ListenAddress() {
			out = append(out, s)
		}
	}
	return out
}

// useProbeDNS makes every lookup Go does in this process ask servers, on sockets that
// Xray's dialer controllers have bound.
func useProbeDNS(servers []string) {
	// Xray's own local resolver doesn't use the one below. A probe config gets a DNS
	// section instead (withProbeDNS); this is for whatever would still get there.
	if own, err := netip.ParseAddr(localdns.Address()); err == nil {
		internet.SkipDNSServers([]netip.Addr{own})
	}
	net.DefaultResolver.PreferGo = true
	net.DefaultResolver.Dial = probeDNSDialer(servers)
}

// probeDNSDialer ignores the address that Go's resolver read from the system. It stays with
// one server until that leaves a query unanswered or refuses it, and Go asks again.
func probeDNSDialer(servers []string) func(context.Context, string, string) (net.Conn, error) {
	var current atomic.Uint32
	dialer := &net.Dialer{Control: func(network, address string, c syscall.RawConn) error {
		for _, ctl := range internet.Controllers {
			if err := ctl(network, address, c); err != nil {
				return err
			}
		}
		return nil
	}}
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		if len(servers) == 0 {
			return nil, errNoProbeDNS
		}
		at := current.Load()
		next := func() { current.CompareAndSwap(at, at+1) }
		conn, err := dialer.DialContext(ctx, network, servers[int(at)%len(servers)])
		if err != nil {
			next()
			return nil, err
		}
		if udp, ok := conn.(*net.UDPConn); ok { // Go tells UDP by the type's methods
			return &probeDNSPacketConn{UDPConn: udp, unanswered: next}, nil
		}
		return conn, nil
	}
}

type probeDNSPacketConn struct {
	*net.UDPConn
	answered   atomic.Bool
	unanswered func()
}

func (c *probeDNSPacketConn) Read(b []byte) (int, error) {
	n, err := c.UDPConn.Read(b)
	if err == nil && answersQuery(b[:n]) {
		c.answered.Store(true)
	}
	return n, err
}

// answersQuery reports whether a DNS reply says something about the name: its addresses, or
// that it doesn't exist. Any other code, such as SERVFAIL or REFUSED, is about the server.
func answersQuery(reply []byte) bool {
	const headerSize, noError, noSuchName = 12, 0, 3
	if len(reply) < headerSize {
		return false
	}
	code := reply[3] & 0xf
	return code == noError || code == noSuchName
}

func (c *probeDNSPacketConn) Close() error {
	if !c.answered.Load() {
		c.unanswered()
	}
	return c.UDPConn.Close()
}

// withProbeDNS gives a config the DNS section for lookups that Xray does itself, as for
// WireGuard's endpoint or an outbound with a domainStrategy. "+local" has it dial the
// servers directly: a probe has no routes, so they would be asked through the tested proxy.
func withProbeDNS(cfg []byte, servers []string) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(cfg, &top); err != nil {
		return nil, err
	}
	for key := range top {
		if strings.EqualFold(key, "dns") {
			delete(top, key)
		}
	}
	urls := make([]string, len(servers))
	for i, s := range servers {
		urls[i] = "udp+local://" + s
	}
	section, err := json.Marshal(map[string]any{"servers": urls})
	if err != nil {
		return nil, err
	}
	top["dns"] = section
	return json.Marshal(top)
}

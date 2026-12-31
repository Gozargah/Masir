// Package linuxroutes sends a Linux machine's traffic into the tunnel and keeps the
// connections that came in from the network out of it. See docs/linux-tun-routing.md.
package linuxroutes

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/tunroute"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

const (
	mainTable = 254

	// Tailscale marks its own packets and sends them to the main table, ahead of everything.
	tailscaleMark = 0x80000
	tailscaleMask = 0xff0000

	markTable = "masir_tun" // its name; a table has a family too

	// tunnelMark, on a connection, means that it belongs to the tunnel although its first
	// packet came in from outside, so its replies aren't marked.
	tunnelMark = 0x1000
)

// rule is a policy routing rule, as far as Masir's own go. Rules can be compared.
type rule struct {
	v6         bool
	priority   int
	from       netip.Prefix // the zero value is everything
	mark, mask uint32
	not        bool // the mark must not match
	table      int
	noDefault  bool // ignore the table's default routes (suppress_prefixlength 0)
	other      bool // has conditions that Masir never uses, so it is somebody else's
}

func (r rule) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d:", r.priority)
	if r.not {
		b.WriteString(" not")
	}
	if r.from.IsValid() {
		fmt.Fprintf(&b, " from %s", r.from)
	}
	if r.mark != 0 || r.mask != 0 {
		fmt.Fprintf(&b, " fwmark %#x/%#x", r.mark, r.mask)
	}
	fmt.Fprintf(&b, " lookup %d", r.table)
	if r.noDefault {
		b.WriteString(" suppress_prefixlength 0")
	}
	return b.String()
}

// wantedRules are the rules one address family needs, in the order to add them: the last
// one is what turns traffic to the tunnel. have is what the system has now. addresses are
// the machine's own, for when replies can't be marked.
//
// A packet with the reply mark meets none of them, so it is routed as if Masir weren't
// there. That holds for a machine with several networks and rules of its own too.
func wantedRules(v6 bool, have []rule, addresses []netip.Addr) []rule {
	var rules []rule
	for _, a := range addresses {
		if a.Is6() == v6 {
			rules = append(rules, rule{v6: v6, priority: tunroute.PriorityAddress,
				from: netip.PrefixFrom(a, a.BitLen()), table: mainTable})
		}
	}
	rules = append(rules,
		rule{v6: v6, priority: tunroute.PrioritySocket, mark: systemdns.SocketMark, mask: 0xffffffff, table: mainTable},
		rule{v6: v6, priority: tunroute.PriorityLocal, not: true, mark: tunroute.ReplyMark, mask: tunroute.ReplyMark, table: mainTable, noDefault: true},
	)
	// Tailscale's packets would find the main table's default route before they get to the
	// tunnel's rule, so the same pair goes in front of Tailscale's.
	first := -1
	for _, r := range have {
		if r.mark == tailscaleMark && r.mask == tailscaleMask && (first < 0 || r.priority < first) {
			first = r.priority
		}
	}
	if first > 2 {
		// The mask includes the reply bit, which has to be clear.
		const mask = tailscaleMask | tunroute.ReplyMark
		rules = append(rules,
			rule{v6: v6, priority: first - 2, mark: tailscaleMark, mask: mask, table: mainTable, noDefault: true},
			rule{v6: v6, priority: first - 1, mark: tailscaleMark, mask: mask, table: tunroute.Table})
	}
	return append(rules,
		rule{v6: v6, priority: tunroute.PriorityTunnel, not: true, mark: tunroute.ReplyMark, mask: tunroute.ReplyMark, table: tunroute.Table})
}

// ours reports whether a rule in the system is one that wantedRules makes, now or in an
// earlier run that ended without removing it.
func ours(r rule) bool {
	if r.other {
		return false
	}
	if r.table == tunroute.Table {
		return true
	}
	switch r.priority {
	case tunroute.PriorityAddress:
		return r == rule{v6: r.v6, priority: r.priority, from: r.from, table: mainTable} && r.from.IsSingleIP()
	case tunroute.PrioritySocket, tunroute.PriorityLocal:
		return slices.Contains(wantedRules(r.v6, nil, nil), r)
	}
	return r.mark == tailscaleMark && r.mask == tailscaleMask|tunroute.ReplyMark
}

// ports are the local ports of the connections and services that exist already. A
// machine without a firewall tracks no connections before the tunnel starts, so the first
// packet that is seen of an old one may go either way, and doesn't tell who opened it.
type ports struct {
	tcpServers, tcpClients []uint16
	udpServers, udpClients []uint16
}

// markRules are the chains of the nftables table that marks the replies to connections from the network,
// for services of this machine and for ones it forwards to, such as a container's
// published port.
//
// Only replies need the mark. Packets that come in find their way without it, and marking
// those would change a mark that somebody else's rules may look at. strict is for the
// kernel's strict reverse path filter, which looks up the way back of each packet that
// comes in and drops it if that is the tunnel.
func markRules(tun string, p ports, foreign []rule, strict bool) string {
	var pre, out []string
	both := func(line string) { pre, out = append(pre, line), append(out, line) }

	pre = append(pre,
		fmt.Sprintf(`iifname %q ct direction original ct mark set ct mark or %#x`, tun, tunnelMark),
		fmt.Sprintf(`iifname { "lo", %q } accept`, tun))
	out = append(out,
		`oifname "lo" accept`,
		// These have a rule of their own, and the DNS firewall looks for this exact mark.
		fmt.Sprintf(`meta mark %#x accept`, systemdns.SocketMark))
	if strict {
		pre = append(pre, fmt.Sprintf(`fib daddr type local meta mark set meta mark or %#x`, tunroute.ReplyMark))
	}
	// With another bit, the routing rules that look for these marks would decide differently.
	for _, r := range foreign {
		both(fmt.Sprintf(`meta mark and %#x == %#x accept`, r.mask, r.mark))
	}

	// Connections from before the tunnel. What this machine opened moves into the tunnel.
	if s := set(p.tcpClients); s != "" {
		pre = append(pre, fmt.Sprintf(`fib daddr type local tcp dport %s tcp flags & syn == 0 ct state new ct mark set ct mark or %#x`, s, tunnelMark))
	}
	if s := set(p.udpClients); s != "" {
		pre = append(pre, fmt.Sprintf(`fib daddr type local udp dport %s ct state new ct mark set ct mark or %#x`, s, tunnelMark))
	}
	if s := set(p.udpServers); s != "" {
		// The service spoke first and went into the tunnel. Its peer still writes to it here.
		pre = append(pre, fmt.Sprintf(`udp dport %s ct direction reply ct mark set ct mark or %#x`, s, tunroute.ReplyMark))
	}
	if s := set(p.tcpServers); s != "" {
		out = append(out, fmt.Sprintf(`tcp sport %s tcp flags & syn == 0 ct state { new, invalid } meta mark set meta mark or %#[2]x ct mark set ct mark or %#[2]x`, s, tunroute.ReplyMark))
	}
	out = append(out, fmt.Sprintf(`ct mark and %#[1]x != 0 meta mark set meta mark or %#[1]x accept`, tunroute.ReplyMark))

	both(fmt.Sprintf(`ct direction reply ct mark and %#x == 0 meta mark set meta mark or %#x`, tunnelMark, tunroute.ReplyMark))

	return fmt.Sprintf(`	chain prerouting {
		type filter hook prerouting priority -140; policy accept;
		%s
	}
	chain output {
		type route hook output priority -140; policy accept;
		%s
	}
`, strings.Join(pre, "\n\t\t"), strings.Join(out, "\n\t\t"))
}

// markForms are the tables to mark replies with, the best first. A kernel can be built
// without the inet family, which covers IPv4 and IPv6 in one table. The rules are the same.
func markForms(ipv6 bool) [][]string {
	split := []string{"ip " + markTable}
	if ipv6 {
		split = append(split, "ip6 "+markTable)
	}
	return [][]string{{"inet " + markTable}, split}
}

// tablesWith is what nft reads to add tables that all have the same content.
func tablesWith(tables []string, content string) string {
	var b strings.Builder
	for _, t := range tables {
		fmt.Fprintf(&b, "table %s {\n%s}\n", t, content)
	}
	return b.String()
}

func set(ports []uint16) string {
	if len(ports) == 0 {
		return ""
	}
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = strconv.Itoa(int(p))
	}
	return "{ " + strings.Join(s, ", ") + " }"
}

// foreignMarks are the rules of others that compare the reply bit, so that adding it to a
// packet's mark changes whether they match. They come before Masir's, so their packets are
// routed already. An inverted one counts too: wg-quick's "not fwmark" sends into its tunnel
// whatever doesn't have WireGuard's exact mark, and with another bit that is WireGuard's own
// packets.
func foreignMarks(have []rule) []rule {
	var found []rule
	for _, r := range have {
		if r.mark != 0 && r.mask&tunroute.ReplyMark != 0 && !ours(r) &&
			!slices.ContainsFunc(found, func(f rule) bool { return f.mark == r.mark && f.mask == r.mask }) {
			found = append(found, r)
		}
	}
	return found
}

// localPorts reads the kernel's socket tables, as in /proc/net/tcp and /proc/net/udp.
// ephemeral are the ports that the kernel gives to sockets that didn't ask for one.
func localPorts(tcp, udp []string, ephemeral [2]uint16) ports {
	const listening = "0A"
	servers, tcpClients := map[uint16]bool{}, map[uint16]bool{}
	udpServers, udpClients := map[uint16]bool{}, map[uint16]bool{}
	eachSocket(tcp, func(local, remote uint16, state string) {
		if state == listening {
			servers[local] = true
		} else if remote != 0 {
			tcpClients[local] = true
		}
	})
	for p := range servers {
		delete(tcpClients, p) // accepted, not opened
	}
	eachSocket(udp, func(local, remote uint16, _ string) {
		// Most programs that ask for no port of their own are clients, except for mosh's
		// server, whose range overlaps.
		fixed := local < ephemeral[0] || local > ephemeral[1] || local >= 60000 && local <= 61000
		switch {
		case remote != 0:
			udpClients[local] = true
		case fixed:
			udpServers[local] = true
		}
	})
	for p := range udpServers {
		delete(udpClients, p)
	}
	return ports{sorted(servers), sorted(tcpClients), sorted(udpServers), sorted(udpClients)}
}

func eachSocket(tables []string, f func(local, remote uint16, state string)) {
	for _, table := range tables {
		for line := range strings.Lines(table) {
			fields := strings.Fields(line)
			if len(fields) < 4 {
				continue
			}
			local, ok1 := hexPort(fields[1])
			remote, ok2 := hexPort(fields[2])
			if ok1 && ok2 && local != 0 {
				f(local, remote, fields[3])
			}
		}
	}
}

func hexPort(address string) (uint16, bool) {
	_, port, ok := strings.Cut(address, ":")
	n, err := strconv.ParseUint(port, 16, 16)
	return uint16(n), ok && err == nil
}

func sorted(m map[uint16]bool) []uint16 {
	s := make([]uint16, 0, len(m))
	for p := range m {
		s = append(s, p)
	}
	slices.Sort(s)
	return s
}

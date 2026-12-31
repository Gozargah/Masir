package systemdns

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// firewallTable is the table's name. A table has a family too, see firewallForm.
const firewallTable = "masir_dns"

// firewallForm is one way to write the firewall rule. Kernels can be built without the inet
// family, which covers IPv4 and IPv6 in one table, and without reject.
type firewallForm struct {
	families []string // a table for each
	verdict  string   // what happens to a lookup that can't be redirected
}

func (f firewallForm) String() string { return strings.Join(f.families, "+") + " with " + f.verdict }

// tables are the names of the form's tables, as nft writes them.
func (f firewallForm) tables() []string {
	var names []string
	for _, family := range f.families {
		names = append(names, family+" "+firewallTable)
	}
	return names
}

// firewallForms are the forms to try, the best first. Each one covers every address family
// that the system has.
func firewallForms(ipv6 bool) []firewallForm {
	split := []string{"ip"}
	if ipv6 {
		split = append(split, "ip6")
	}
	return []firewallForm{
		{[]string{"inet"}, "reject"},
		{split, "reject"},
		{[]string{"inet"}, "drop"},
		{split, "drop"},
	}
}

// ipv6Setting is missing when the kernel runs without IPv6, see compose.NoIPv6. Where IPv6 is
// only turned off, an interface can still get it later.
var ipv6Setting = "/proc/sys/net/ipv6/conf/default/disable_ipv6"

func hasIPv6() bool {
	_, err := os.Stat(ipv6Setting)
	return !errors.Is(err, os.ErrNotExist)
}

// rules keeps DNS inside the tunnel; other VPNs keep theirs. What a program asks
// the network's own resolver goes to Masir's instead, so it still gets an answer.
//
// systemd-resolved is refused rather than redirected. It asks that resolver about names
// under the network's search domain, on a socket bound to the link, which can't be
// redirected and would wait for an answer. Routes can't stop it either: Linux ignores
// them for a bound socket.
//
// skip holds the rules for what must not be redirected. nft installs all of it or nothing.
func (f firewallForm) rules(resolver, skip string) string {
	var tables []string
	for _, family := range f.families {
		tables = append(tables, tableRules(family, f.verdict, resolver, skip))
	}
	return strings.Join(tables, "\n")
}

func tableRules(family, verdict, resolver, skip string) string {
	table := family + " " + firewallTable
	if family == "ip6" {
		// The same as inet does with IPv6: Masir's resolver has no IPv6 address to redirect
		// to, so there is no hijack chain, and nothing but these is let through.
		return fmt.Sprintf(`add table %[1]s
delete table %[1]s
table %[1]s {
	chain output {
		type filter hook output priority 0; policy accept;
		meta mark %#[2]x accept
		oif lo accept
		ip6 daddr ::1 accept
		meta oifkind { "tun", "wireguard", "ovpn", "xfrm" } accept
		meta l4proto { tcp, udp } th dport 53 %[3]s
	}
	chain leaving {
		type filter hook postrouting priority 0; policy accept;
		oif != lo ip6 daddr ::1 drop
	}
}`, table, SocketMark, verdict)
	}
	ipv4, dnat := "", "dnat to"
	if family == "inet" {
		ipv4, dnat = "meta nfproto ipv4 ", "dnat ip to"
	}
	return fmt.Sprintf(`add table %[1]s
delete table %[1]s
table %[1]s {
	chain hijack {
		type nat hook output priority -100; policy accept;
		%[4]s
		meta mark %#[2]x accept
		oif lo accept
		meta oifkind { "tun", "wireguard", "ovpn", "xfrm" } accept
		%[5]smeta l4proto { tcp, udp } th dport 53 %[6]s %[3]s
	}
	chain output {
		type filter hook output priority 0; policy accept;
		meta mark %#[2]x accept
		oif lo accept
		ip daddr 127.0.0.0/8 accept
		meta oifkind { "tun", "wireguard", "ovpn", "xfrm" } accept
		meta l4proto { tcp, udp } th dport 53 %[7]s
	}
	chain leaving {
		type filter hook postrouting priority 0; policy accept;
		oif != lo ip daddr 127.0.0.0/8 drop
	}
}`, table, SocketMark, resolver, skip, ipv4, dnat, verdict)
}

// errIPv6Open means that nft refused every form of the rule on a system that has IPv6.
var errIPv6Open = errors.New("this system has IPv6, and nftables can't keep its lookups in the tunnel")

// tryBlockOutside is for systemd-resolved, with which the tunnel still works without the
// rule: ordinary lookups go through it anyway. IPv6 that the kernel can't keep in is the
// exception that fails the connection.
func (m *Manager) tryBlockOutside(ctx context.Context, resolver string) error {
	err := m.blockOutside(ctx, resolver)
	if errors.Is(err, errIPv6Open) {
		return fmt.Errorf("set up the DNS firewall rule: %w", err)
	}
	if err != nil {
		log.Printf("system DNS: %v", err)
	}
	return nil
}

func (m *Manager) blockOutside(ctx context.Context, resolver string) error {
	var skip []string
	// The user may come from somewhere other than /etc/passwd, which id knows about.
	if out, err := m.run(ctx, "", "id", "-u", "systemd-resolve"); err == nil {
		skip = append(skip, "meta skuid "+strings.TrimSpace(string(out))+" accept")
	} else {
		log.Printf("system DNS: find systemd-resolved's user: %v", err)
	}
	// Masir's resolver forwards to the TUN. If that went away, a redirect would send its
	// queries back to itself.
	if prefix := tunPrefix(m.iface); prefix != "" {
		skip = append(skip, "ip daddr "+prefix+" accept")
	}
	m.noted(true) // first, so that a daemon killed in between doesn't leave the rule unnoticed
	form, err := m.install(ctx, resolver, strings.Join(skip, "\n\t\t"))
	if err != nil {
		if len(m.tables) == 0 {
			m.noted(false)
		}
		return fmt.Errorf("can't block lookups outside the tunnel: %w", err)
	}
	m.tables = form.tables()
	return nil
}

// install adds the rule in the first form that the kernel takes.
func (m *Manager) install(ctx context.Context, resolver, skip string) (firewallForm, error) {
	// load says whether nft itself refused the rules. Without nft, or if it hangs, another
	// form is no better, and would only be weaker than the one this kernel may support.
	load := func(f firewallForm) (refused bool, err error) {
		ctx, cancel := context.WithTimeout(ctx, commandTimeout)
		defer cancel()
		// Tables of another form go in the same step, or nobody would know about them anymore.
		old := slices.DeleteFunc(slices.Clone(m.tables), func(t string) bool { return slices.Contains(f.tables(), t) })
		out, err := m.run(ctx, removal(old)+f.rules(resolver, skip), "nft", "-f", "-")
		if err == nil {
			return false, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return !errors.Is(err, exec.ErrNotFound), fmt.Errorf("%w: %s", err, NftProblem(out))
	}
	ipv6 := hasIPv6()
	var err error
	for i, f := range firewallForms(ipv6) {
		var refused bool
		if refused, err = load(f); err == nil {
			if i > 0 {
				log.Printf("system DNS: this kernel doesn't support the usual DNS firewall rule; using %s", f)
			}
			return f, nil
		}
		if !refused {
			return firewallForm{}, err
		}
	}
	if ipv6 {
		return firewallForm{}, fmt.Errorf("%w: %w", errIPv6Open, err)
	}
	return firewallForm{}, fmt.Errorf("nftables refused every form of the rule: %w", err)
}

func tunPrefix(name string) string {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return ""
	}
	addrs, _ := iface.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			return (&net.IPNet{IP: n.IP.Mask(n.Mask), Mask: n.Mask}).String()
		}
	}
	return ""
}

// unblockOutside is removeTables for when nothing depends on the result: without nft the
// rule can't be removed, and that must not keep masir on.
func (m *Manager) unblockOutside() error {
	if err := m.removeTables(); !errors.Is(err, exec.ErrNotFound) {
		return err
	}
	return nil // the note stays if there is one: the rule may still be there
}

// presentTables lists Masir's tables in the firewall, whichever form added them.
func (m *Manager) presentTables(ctx context.Context) ([]string, error) {
	out, err := m.run(ctx, "", "nft", "list", "tables")
	if err != nil {
		return nil, fmt.Errorf("list the firewall's tables: %w: %s", err, NftProblem(out))
	}
	var present []string
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) == 3 && f[0] == "table" && f[2] == firewallTable && slices.Contains([]string{"inet", "ip", "ip6"}, f[1]) {
			present = append(present, f[1]+" "+f[2])
		}
	}
	return present, nil
}

// removal is what nft reads to remove tables. Adding one first makes that succeed when it
// isn't there.
func removal(tables []string) string {
	var b strings.Builder
	for _, t := range tables {
		fmt.Fprintf(&b, "add table %[1]s\ndelete table %[1]s\n", t)
	}
	return b.String()
}

// removeTables succeeds only when the tables that Masir added are certainly gone. It also
// removes those of an earlier daemon, which may have used another form.
func (m *Manager) removeTables() error {
	ctx := context.Background()
	tables, err := m.presentTables(ctx)
	if err != nil && len(m.tables) == 0 {
		if errors.Is(err, exec.ErrNotFound) {
			return err
		}
		log.Printf("system DNS: can't check for the DNS firewall rule: %v", err)
		return nil // usually there is none, so don't keep masir on for it
	}
	// If nft couldn't list these, they would stay and send lookups to a resolver that
	// closes next.
	for _, t := range m.tables {
		if !slices.Contains(tables, t) {
			tables = append(tables, t)
		}
	}
	if len(tables) > 0 {
		if out, err := m.run(ctx, removal(tables), "nft", "-f", "-"); err != nil {
			return fmt.Errorf("remove the DNS firewall rule: %w: %s", err, NftProblem(out))
		}
	}
	m.tables = nil
	m.noted(false)
	return nil
}

// keepBlocked puts the rule back when something removed a table of it, as a reload of the
// system's own firewall does. The caller holds m.mu.
func (m *Manager) keepBlocked(ctx context.Context) {
	present, err := m.presentTables(ctx)
	if err != nil || !slices.ContainsFunc(m.tables, func(t string) bool { return !slices.Contains(present, t) }) {
		return
	}
	log.Print("system DNS: the firewall rule was removed; adding it again")
	if err := m.tryBlockOutside(ctx, m.servers[0]); err != nil {
		log.Printf("system DNS: %v", err)
	}
}

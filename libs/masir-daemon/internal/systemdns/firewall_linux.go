package systemdns

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os/exec"
	"strings"
)

const firewallTable = "inet masir_dns"

// firewallRules keeps DNS inside the tunnel; other VPNs keep theirs. What a program asks
// the network's own resolver goes to Masir's instead, so it still gets an answer.
//
// systemd-resolved is refused rather than redirected. It asks that resolver about names
// under the network's search domain, on a socket bound to the link, which can't be
// redirected and would wait for an answer. Routes can't stop it either: Linux ignores
// them for a bound socket.
//
// skip holds the rules for what must not be redirected.
func firewallRules(resolver, skip string) string {
	return fmt.Sprintf(`add table %[1]s
delete table %[1]s
table %[1]s {
	chain hijack {
		type nat hook output priority -100; policy accept;
		%[4]s
		meta mark %#[2]x accept
		oif lo accept
		meta oifkind { "tun", "wireguard", "ovpn", "xfrm" } accept
		meta nfproto ipv4 meta l4proto { tcp, udp } th dport 53 dnat ip to %[3]s
	}
	chain output {
		type filter hook output priority 0; policy accept;
		meta mark %#[2]x accept
		oif lo accept
		ip daddr 127.0.0.0/8 accept
		meta oifkind { "tun", "wireguard", "ovpn", "xfrm" } accept
		meta l4proto { tcp, udp } th dport 53 reject
	}
	chain leaving {
		type filter hook postrouting priority 0; policy accept;
		oif != lo ip daddr 127.0.0.0/8 drop
	}
}`, firewallTable, SocketMark, resolver, skip)
}

// tryBlockOutside doesn't fail the connection: with systemd-resolved the tunnel still
// works without nft, and ordinary lookups still go through it.
func (m *Manager) tryBlockOutside(ctx context.Context, resolver string) {
	if err := m.blockOutside(ctx, resolver); err != nil {
		log.Printf("system DNS: %v", err)
	}
}

func (m *Manager) blockOutside(ctx context.Context, resolver string) error {
	var skip []string
	// The user may come from somewhere other than /etc/passwd, which id knows about.
	if out, err := m.run(ctx, "id", "-u", "systemd-resolve"); err == nil {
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
	if out, err := m.run(ctx, "nft", firewallRules(resolver, strings.Join(skip, "\n\t\t"))); err != nil {
		if !m.blocked {
			m.noted(false)
		}
		return fmt.Errorf("can't block lookups outside the tunnel: %w: %s", err, strings.TrimSpace(string(out)))
	}
	m.blocked = true
	return nil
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

func (m *Manager) unblockOutside() error {
	if m.blocked {
		// Masir added it, so there is no need to look first. If nft couldn't say, the rule
		// would stay and send lookups to a resolver that closes next.
		if err := m.deleteTable(); !errors.Is(err, exec.ErrNotFound) {
			return err
		}
	}
	ctx := context.Background()
	if out, err := m.run(ctx, "nft", "list table "+firewallTable); err != nil {
		// Usually it isn't there, or there is no nft. Don't keep masir on for anything else.
		if errors.Is(err, exec.ErrNotFound) {
			return nil // without a rule there is no note either; with one, it may still be there
		}
		if !strings.Contains(string(out), "No such file") {
			log.Printf("system DNS: can't check for the DNS firewall rule: %v: %s", err, strings.TrimSpace(string(out)))
			return nil
		}
		m.noted(false)
		return nil
	}
	return m.deleteTable()
}

// deleteTable succeeds only when the table is certainly gone.
func (m *Manager) deleteTable() error {
	out, err := m.run(context.Background(), "nft", "delete table "+firewallTable)
	if err != nil && !strings.Contains(string(out), "No such file") {
		return fmt.Errorf("remove the DNS firewall rule: %w: %s", err, strings.TrimSpace(string(out)))
	}
	m.noted(false)
	return nil
}

// keepBlocked puts the table back when something removed it, as a reload of the system's
// own firewall does. The caller holds m.mu.
func (m *Manager) keepBlocked(ctx context.Context) {
	out, err := m.run(ctx, "nft", "list table "+firewallTable)
	if err == nil || !strings.Contains(string(out), "No such file") {
		return
	}
	log.Print("system DNS: the firewall rule was removed; adding it again")
	m.tryBlockOutside(ctx, m.servers[0])
}

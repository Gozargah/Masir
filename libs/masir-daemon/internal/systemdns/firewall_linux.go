package systemdns

import (
	"context"
	"fmt"
	"log"
	"strings"
)

// SocketMark is on every socket Xray opens. Its bits stay clear of those that Tailscale
// (0xff0000), WireGuard (0xca6c) and Kubernetes (0xc000) use.
const SocketMark = 0x353

const firewallTable = "inet masir_dns"

// firewallRules refuses DNS outside the tunnel. systemd-resolved asks a network's own
// resolver about names under that network's search domain, and a lookup that failed is
// tried again there, so names would leave the tunnel in plain text. Routes can't stop it:
// Linux ignores them for a socket bound to a link. Other VPNs keep their DNS.
var firewallRules = fmt.Sprintf(`add table %[1]s
delete table %[1]s
table %[1]s {
	chain output {
		type filter hook output priority filter; policy accept;
		meta mark %#[2]x accept
		oif lo accept
		meta oifkind { "tun", "wireguard", "ovpn", "xfrm" } accept
		meta l4proto { tcp, udp } th dport 53 reject
	}
}`, firewallTable, SocketMark)

// blockOutside doesn't fail the connection: without nft the tunnel still works, and
// ordinary lookups still go through it.
func (m *Manager) blockOutside(ctx context.Context) {
	if out, err := m.run(ctx, "nft", firewallRules); err != nil {
		log.Printf("system DNS: can't block lookups outside the tunnel: %v: %s", err, strings.TrimSpace(string(out)))
	}
}

func (m *Manager) unblockOutside() error {
	ctx := context.Background()
	if _, err := m.run(ctx, "nft", "list table "+firewallTable); err != nil {
		return nil // not there, or no nft
	}
	if out, err := m.run(ctx, "nft", "delete table "+firewallTable); err != nil {
		return fmt.Errorf("remove the DNS firewall rule: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

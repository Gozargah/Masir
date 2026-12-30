package xray

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	proxyman "github.com/xtls/xray-core/app/proxyman/outbound"
	"github.com/xtls/xray-core/core"
)

// Xray keeps connections open and shares them: the DNS client's to the DoH server, and those
// of XHTTP, gRPC and QUIC to the proxy server. When the network under them changes they often
// die without a word, and Xray notices only after a minute of silence. Until then every
// lookup fails, though a new connection would work.
//
// So Masir opens new ones when they can't be trusted: an address of this machine is gone, the
// machine slept, or DNS went silent. All three look the same on every system, so nothing here
// is written per platform.
const (
	networkCheck = 2 * time.Second
	// A check this late means the machine slept, not that it was busy.
	sleptAfter = 15 * time.Second
	// When DNS stays silent, the line is overloaded or there is no network. Reconnecting
	// more often helps neither.
	stallRetry = time.Minute
)

// HoldAddress is that of the TUN which holds traffic while an update restarts the daemon, on
// systems where it needs one. It is reserved for documentation, so no network uses it. It goes
// away once the new daemon's tunnel runs, which isn't a network change.
const HoldAddress = "192.0.2.1/30"

// localAddrs is replaced in tests.
var localAddrs = net.InterfaceAddrs

type reconnectCause int

const (
	networkChanged reconnectCause = iota
	dnsStalled
)

// watchNetwork runs until ctx ends, which it does when inst stops.
func (c *Core) watchNetwork(ctx context.Context, inst *instance) {
	ticker := time.NewTicker(networkCheck)
	defer ticker.Stop()
	known, _ := c.networkAddrs(inst)
	last := wallClock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		addrs, ok := c.networkAddrs(inst)
		now := wallClock()
		slept := now.Sub(last) > sleptAfter
		last = now
		lost := ok && lostAddr(known, addrs)
		if ok {
			known = addrs
		}
		switch {
		case slept:
			c.reconnect(inst, networkChanged, "the computer slept")
		case lost:
			c.reconnect(inst, networkChanged, "the network changed")
		}
	}
}

// wallClock is the time without Go's monotonic part, which stands still during sleep on
// some systems.
func wallClock() time.Time { return time.Now().Round(0) }

// networkAddrs lists the addresses connections to the network can come from. It waits for a
// change in progress, so that Masir's own tunnel is always recognized as such.
func (c *Core) networkAddrs(inst *instance) ([]netip.Addr, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.inst != inst {
		return nil, false
	}
	list, err := localAddrs()
	if err != nil {
		return nil, false
	}
	return usableAddrs(list, tunnelPrefixes(c.cur.inbounds)), true
}

func usableAddrs(list []net.Addr, tunnel []netip.Prefix) []netip.Addr {
	var addrs []netip.Addr
	for _, a := range list {
		prefix, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		addr := prefix.Addr().Unmap()
		if !addr.IsGlobalUnicast() ||
			slices.ContainsFunc(tunnel, func(p netip.Prefix) bool { return p.Contains(addr) }) {
			continue
		}
		addrs = append(addrs, addr)
	}
	return addrs
}

// tunnelPrefixes are the networks of the TUN inbounds and of an update's hold. Turning the
// tunnel on or off changes this machine's addresses, but not its network.
func tunnelPrefixes(inbounds []item) []netip.Prefix {
	prefixes := []netip.Prefix{netip.MustParsePrefix(HoldAddress).Masked()}
	for _, in := range inbounds {
		var tun struct {
			Protocol string `json:"protocol"`
			Settings struct {
				Gateway []string `json:"gateway"`
			} `json:"settings"`
		}
		if json.Unmarshal(in.JSON, &tun) != nil || !strings.EqualFold(tun.Protocol, "tun") {
			continue
		}
		for _, gateway := range tun.Settings.Gateway {
			if p, err := netip.ParsePrefix(gateway); err == nil {
				prefixes = append(prefixes, p.Masked())
			}
		}
	}
	return prefixes
}

// lostAddr reports whether an address is gone. A new one alone breaks nothing: connections
// stay on the network they were opened on.
func lostAddr(before, now []netip.Addr) bool {
	return slices.ContainsFunc(before, func(a netip.Addr) bool { return !slices.Contains(now, a) })
}

// reconnect makes new connections start afresh. Those already open keep the outbound they
// use until they end, so one that still works isn't cut.
func (c *Core) reconnect(inst *instance, cause reconnectCause, why string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inst != inst {
		return
	}
	if cause == dnsStalled {
		if !c.stalled.IsZero() && time.Since(c.stalled) < stallRetry {
			return
		}
		c.stalled = time.Now()
	}
	log.Printf("xray: %s; opening new connections", why)
	for _, o := range c.cur.outbounds {
		if err := inst.renewOutbound(o, cause); err != nil {
			log.Printf("xray: outbound %s keeps its connections: %v", o.Tag, err)
		}
	}
	if err := c.renewDNS(); err != nil {
		log.Printf("xray: DNS keeps its connection: %v", err)
	}
}

func (c *Core) renewDNS() (err error) {
	defer recoverXray(&err)
	if c.inst.dns == nil || len(c.liveDNSConfig) == 0 || c.inst.dns.resetConnections() {
		return nil
	}
	client, err := prepareDNS(c.inst, c.liveDNSConfig)
	if err != nil {
		return err
	}
	c.inst.dns.swap(client)
	return nil
}

// renewOutbound replaces an outbound by one like it that has no connections yet. The new one
// is ready before the old one leaves, so a failure changes nothing.
func (i *instance) renewOutbound(o item, cause reconnectCause) (err error) {
	defer recoverXray(&err)
	var kind struct {
		Protocol string `json:"protocol"`
	}
	if err := json.Unmarshal(o.JSON, &kind); err != nil {
		return err
	}
	protocol := strings.ToLower(kind.Protocol)
	switch protocol {
	case "freedom", "direct", "blackhole", "block", "dns", "loopback":
		return nil // they share no connections
	case "wireguard":
		if cause == dnsStalled {
			return nil // it shakes hands again by itself
		}
	}
	old := i.Outbound.GetHandler(o.Tag)
	if old == nil {
		return nil
	}
	built, err := buildOutbound(o.JSON)
	if err != nil {
		return err
	}
	next, err := proxyman.NewHandler(i.Ctx, built, i.Policy, i.Stats, core.NewOutboundProxy)
	if err != nil {
		return err
	}
	i.removeOutbound(o.Tag)
	if err := i.Outbound.AddHandler(i.Ctx, next); err != nil {
		_ = next.Close()
		return fmt.Errorf("replace: %w", err)
	}
	if protocol == "wireguard" {
		// Two tunnels with one key would take the server's session from each other.
		_ = old.Close()
	}
	return nil
}

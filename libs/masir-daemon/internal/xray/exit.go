package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"

	"github.com/xtls/xray-core/app/outbound"
	proxyman "github.com/xtls/xray-core/app/proxyman/outbound"
	corenet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
)

const (
	// ProxyTag is the selected server's outbound, unless it is a profile.
	ProxyTag = "proxy"
	// ExitTag is the exit hop: the outbound that proxied traffic leaves through once it is
	// past the selected server.
	ExitTag = "masir-exit"
	// ExitServerTag marks the exit hop's own connection on its way to a selected profile.
	// The profile's router picks the server, so the rule named this is the only one that
	// leads there, and only that connection carries the tag.
	ExitServerTag = "masir-exit-server"
	// ExitServerPrefix starts the outbound the exit hop dials through when a profile is
	// selected. The rest names the profile's revision, so that a new one is a new path.
	ExitServerPrefix = ExitServerTag + "/"
)

// DialExit opens a connection that leaves through the exit hop, or fails. No rule applies.
func (c *Core) DialExit(ctx context.Context, network, addr string) (net.Conn, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.cur == nil || !c.cur.hasOutbound(ExitTag) {
		return nil, ErrNoSelection
	}
	return c.dialTagLocked(ctx, ExitTag, network, addr)
}

// DialExitServer opens a connection through the selected server that skips the exit hop:
// for registering with the exit's provider, and for telling a dead server from a dead exit.
// Nothing else may use it, since it leaves from the server's own address.
func (c *Core) DialExitServer(ctx context.Context, network, addr string) (net.Conn, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.hasSelectionLocked() {
		return nil, ErrNoSelection
	}
	for _, o := range c.cur.outbounds {
		if o.Tag == ProxyTag || strings.HasPrefix(o.Tag, ExitServerPrefix) {
			return c.dialTagLocked(ctx, o.Tag, network, addr)
		}
	}
	// A profile without an exit hop. Its router picks the server, and never "direct".
	return c.dialSelectedLocked(ctx, network, addr)
}

// ResetExit builds the exit hop again, with a new connection to the server. The hop keeps
// one connection for as long as it lives, and that one can be dead without either end
// knowing: after a sleep or a change of network, or when a balancer has moved on.
func (c *Core) ResetExit(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur == nil || c.inst == nil {
		return ErrNotRunning
	}
	for _, o := range c.cur.outbounds {
		if o.Tag == ExitTag {
			c.inst.cutOutbound(ctx, ExitTag)
			return c.addOutbound(ctx, o)
		}
	}
	return nil
}

// HasSelection reports whether Xray runs with a selected server.
func (c *Core) HasSelection() bool { return Selected{Core: c}.Running() }

func (c *Core) dialTagLocked(ctx context.Context, tag, network, addr string) (net.Conn, error) {
	dest, err := corenet.ParseDestination(network + ":" + addr)
	if err != nil {
		return nil, err
	}
	return core.Dial(session.SetForcedOutboundTagToContext(ctx, tag), c.inst.Instance, dest)
}

func (p *Profile) hasOutbound(tag string) bool {
	return slices.ContainsFunc(p.outbounds, func(o item) bool { return o.Tag == tag })
}

// exitDialer is the outbound the exit hop connects through, or "" without an exit hop.
func (p *Profile) exitDialer() string {
	i := slices.IndexFunc(p.outbounds, func(o item) bool { return o.Tag == ExitTag })
	if i < 0 {
		return ""
	}
	var o struct {
		StreamSettings struct {
			Sockopt struct {
				DialerProxy string `json:"dialerProxy"`
			} `json:"sockopt"`
		} `json:"streamSettings"`
	}
	_ = json.Unmarshal(p.outbounds[i].JSON, &o)
	return o.StreamSettings.Sockopt.DialerProxy
}

// ExitPath names the exit hop with the outbound it goes through, and changes when either
// does. It is "" without a hop that lets traffic out. It holds keys: compare it, never show it.
func (p *Profile) ExitPath() string {
	dialer := p.exitDialer()
	if dialer == "" {
		return ""
	}
	outbounds := byTag(p.outbounds)
	return string(outbounds[ExitTag].JSON) + string(outbounds[dialer].JSON)
}

// exitChange is what a live apply has to do about the exit hop.
//
// The hop holds one long connection through the server it was built on, and a handler that
// is drained keeps such a connection for as long as it lasts. So a new server means a new
// hop, and it can't share the old one's life: two would use the same keys, and the provider
// answers whichever spoke last.
type exitChange struct {
	remove bool // the old hop goes, with its connections
	// starting means proxied traffic may no longer leave from the server. That includes the
	// connections that already do.
	starting bool
}

func planExit(old, next *Profile) exitChange {
	before, after := byTag(old.outbounds), byTag(next.outbounds)
	was, had := before[ExitTag]
	will, has := after[ExitTag]
	if !had {
		return exitChange{starting: has}
	}
	same := has && bytes.Equal(was.JSON, will.JSON) &&
		bytes.Equal(before[old.exitDialer()].JSON, after[next.exitDialer()].JSON)
	return exitChange{remove: !same}
}

// selectedOutbound reports an outbound that carries the selected server's traffic.
func selectedOutbound(tag string) bool {
	return tag == ProxyTag || strings.HasPrefix(tag, "masir-profile/") && strings.Contains(tag, "/active-")
}

// Close closes the exit hop before the rest. Xray closes its outbounds under a lock that a
// WireGuard outbound needs to find the server it dials through. One that is just connecting
// would wait for that lock, and Close for it, for ever.
func (i *instance) Close() error {
	if h := i.Outbound.GetHandler(ExitTag); h != nil {
		_ = h.Close()
	}
	return i.Instance.Close()
}

// cutOutbound removes an outbound and ends its connections, where removeOutbound lets them
// finish.
func (i *instance) cutOutbound(ctx context.Context, tag string) {
	_ = i.Outbound.RemoveHandler(ctx, tag)
}

// cutDrained ends the connections of outbounds that were already removed and are finishing.
func (i *instance) cutDrained() {
	for _, h := range i.drained {
		_ = h.Close()
	}
	i.drained = nil
}

// rememberDrained keeps h until its last connection ends, so that cutDrained can reach it.
func (i *instance) rememberDrained(h outbound.Handler) {
	i.drained = append(slices.DeleteFunc(i.drained, func(h outbound.Handler) bool {
		p, ok := h.(*proxyman.Handler)
		return ok && p.Ctx.Err() != nil
	}), h)
}

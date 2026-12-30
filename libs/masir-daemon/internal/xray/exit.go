package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"

	"github.com/xtls/xray-core/app/outbound"
	proxyman "github.com/xtls/xray-core/app/proxyman/outbound"
	routesession "github.com/xtls/xray-core/app/router/session"
	"github.com/xtls/xray-core/common/buf"
	corenet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/net/cnc"
	"github.com/xtls/xray-core/common/pipe"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
	xruntime "github.com/xtls/xray-core/core/runtime"
)

const (
	// ProxyTag is the selected server's outbound, unless it is a profile.
	ProxyTag = "proxy"
	// ExitProxyTag is its name while there is an exit hop. A connection that was on its way to
	// ProxyTag when the hop came on must find nothing there. For the same reason the outbounds
	// of a selected profile have other tags then; see compose.Build.
	ExitProxyTag = "masir-exit-proxy"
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
	// exitTrialTag is a second exit hop, next to the one that runs, to find out whether it
	// would work. No rule leads to it.
	exitTrialTag = "masir-exit-trial"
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

// ErrNoServer means the selected config leaves from this machine and not from a server.
var ErrNoServer = errors.New("the selected config has no proxy server in it")

// IsServer reports whether an outbound of this protocol leaves through a proxy server.
func IsServer(protocol string) bool {
	switch strings.ToLower(protocol) {
	case "", "freedom", "direct", "blackhole", "block", "dns", "loopback":
		return false
	}
	return true
}

// DialExitServer opens a connection through the selected server that skips the exit hop:
// for registering with the exit's provider, and for telling a dead server from a dead exit.
// Nothing else may use it, since it leaves from the server's own address.
//
// It never leaves from this machine's address. Xray looks an outbound up by its tag some time
// after a dial has returned, and by then the tag can belong to another config. So the server
// is looked up here, and the connection stays with it whatever is selected next.
func (c *Core) DialExitServer(ctx context.Context, network, addr string) (net.Conn, error) {
	dest, err := corenet.ParseDestination(network + ":" + addr)
	if err != nil {
		return nil, err
	}
	ctx = session.ContextWithOutbounds(ctx, []*session.Outbound{{OriginalTarget: dest, Target: dest}})
	// The server looks names up, so choosing it waits for no DNS answer.
	ctx = session.ContextWithContent(ctx, &session.Content{SkipDNSResolve: true})
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.hasSelectionLocked() {
		return nil, ErrNoSelection
	}
	tag, err := c.exitServerLocked(ctx)
	if err != nil {
		return nil, err
	}
	handler := c.inst.Outbound.GetHandler(tag)
	if handler == nil {
		return nil, ErrNoSelection
	}
	limits := pipe.OptionsFromContext(ctx)
	upReader, upWriter := pipe.New(limits...)
	downReader, downWriter := pipe.New(limits...)
	go handler.Dispatch(xruntime.ContextWithInstance(ctx, c.inst.Instance), &buf.Link{Reader: upReader, Writer: downWriter})
	return cnc.NewConnection(cnc.ConnectionInputMulti(upWriter), cnc.ConnectionOutputMulti(downReader)), nil
}

// exitServerLocked is the outbound of the selected server for the connection in ctx.
func (c *Core) exitServerLocked(ctx context.Context) (string, error) {
	if i := slices.IndexFunc(c.cur.outbounds, func(o item) bool { return o.Tag == ProxyTag || o.Tag == ExitProxyTag }); i >= 0 {
		var o struct {
			Protocol string `json:"protocol"`
		}
		if err := json.Unmarshal(c.cur.outbounds[i].JSON, &o); err != nil || !IsServer(o.Protocol) {
			return "", ErrNoServer
		}
		return c.cur.outbounds[i].Tag, nil
	}
	// A profile's router picks the server, and for these two tags never "direct".
	inbound := &session.Inbound{Tag: SelectedInboundTag}
	if c.cur.hasOutbound(ExitTag) {
		inbound.Tag = ExitServerTag
	}
	route, err := c.inst.routes.PickRoute(routesession.AsRoutingContext(session.ContextWithInbound(ctx, inbound)))
	if err != nil {
		return "", err
	}
	return route.GetOutboundTag(), nil
}

// ExitSession stands for the exit hop with the connection it has, and is another one when the
// hop is built again. Nil without a hop.
type ExitSession outbound.Handler

// ExitSession is the hop that new connections use now.
func (c *Core) ExitSession() ExitSession {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.inst == nil {
		return nil
	}
	return c.inst.Outbound.GetHandler(ExitTag)
}

// ResetExit builds the exit hop again, with a new connection to the server. The hop keeps
// one connection for as long as it lives, and that one can be dead without either end
// knowing: after a sleep or a change of network, or when a balancer has moved on.
//
// session is the hop that was found dead. One that has taken its place since is left alone:
// reconnecting after a change of network makes one, while a check still waits for the old.
func (c *Core) ResetExit(ctx context.Context, session ExitSession) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur == nil || c.inst == nil {
		return ErrNotRunning
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.inst.Outbound.GetHandler(ExitTag) != session {
		return nil
	}
	ctx = context.WithoutCancel(ctx) // a hop that is taken away has to come back
	for _, o := range c.cur.outbounds {
		if o.Tag == ExitTag {
			c.inst.cutOutbound(ctx, ExitTag)
			return c.addOutbound(ctx, o)
		}
	}
	return nil
}

// ErrBusy means a trial is under way.
var ErrBusy = errors.New("another exit hop is being tried")

// TryExit runs use with a dialer that leaves through hop, an outbound nothing else goes
// through, and removes hop when use returns. The exit hop that runs, and everything that goes
// through it, is left alone: WARP lets one device have two tunnels.
func (c *Core) TryExit(ctx context.Context, hop json.RawMessage, use func(dial func(ctx context.Context, network, addr string) (net.Conn, error)) error) error {
	c.mu.Lock()
	inst := c.inst
	if inst == nil {
		c.mu.Unlock()
		return ErrNotRunning
	}
	if inst.Outbound.GetHandler(exitTrialTag) != nil {
		c.mu.Unlock()
		return ErrBusy
	}
	var tagged map[string]json.RawMessage
	err := json.Unmarshal(hop, &tagged)
	if err == nil {
		tagged["tag"], _ = json.Marshal(exitTrialTag)
		hop, _ = json.Marshal(tagged)
		err = c.addOutbound(ctx, item{Tag: exitTrialTag, JSON: hop})
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.inst == inst {
			inst.cutOutbound(ctx, exitTrialTag)
		}
	}()
	return use(func(ctx context.Context, network, addr string) (net.Conn, error) {
		c.mu.RLock()
		defer c.mu.RUnlock()
		if c.inst != inst {
			return nil, ErrNotRunning
		}
		return c.dialTagLocked(ctx, exitTrialTag, network, addr)
	})
}

// HasExit reports whether proxied traffic leaves through an exit hop, or not at all.
func (c *Core) HasExit() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cur != nil && c.cur.hasOutbound(ExitTag)
}

// CutSelected takes the selected server away from what runs, and the other outbounds that
// also names. What the rules send there is refused then, and everything else goes on, the
// tunnel included. It builds nothing, so it works when no other config does. The next Apply
// brings the server back.
func (c *Core) CutSelected(ctx context.Context, also func(tag string) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inst == nil {
		return
	}
	next := *c.cur
	next.outbounds = slices.DeleteFunc(slices.Clone(c.cur.outbounds), func(o item) bool {
		return selectedOutbound(o.Tag) || also(o.Tag)
	})
	c.cutServers(ctx, func(tag string) bool { return !next.hasOutbound(tag) })
	// A provider's health checks may go out directly, and there is no hop to say otherwise.
	next.observers = nil
	c.inst.observers.retain(&next)
	c.cur = &next
}

// cutServers ends the connections of the outbounds that gone names, and of all that were
// removed before and are finishing.
func (c *Core) cutServers(ctx context.Context, gone func(tag string) bool) {
	for _, o := range c.cur.outbounds {
		if gone(o.Tag) {
			c.inst.cutOutbound(ctx, o.Tag)
			if isProfileOutbound(o.Tag) {
				c.markSpent(o.Tag) // until it is added again
			}
		}
	}
	for tag := range c.retired {
		c.inst.cutOutbound(ctx, tag)
		c.markSpent(tag)
	}
	c.retired = nil
	c.inst.cutDrained()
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

// ExitDialer is the outbound the exit hop connects through, or "" without an exit hop.
func (p *Profile) ExitDialer() string {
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
	dialer := p.ExitDialer()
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
// hop, and the old one goes at once: it would keep connections on a server that the person
// has left.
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
		bytes.Equal(before[old.ExitDialer()].JSON, after[next.ExitDialer()].JSON)
	return exitChange{remove: !same}
}

// selectedOutbound reports an outbound that carries the selected server's traffic.
func selectedOutbound(tag string) bool {
	return tag == ProxyTag || strings.HasPrefix(tag, "masir-profile/") && strings.Contains(tag, "/active-")
}

// Close closes the exit hop before the rest. Xray closes its outbounds under the lock that
// looking one up takes, and a hop that is still sending may be waiting for its server's.
func (i *instance) Close() error {
	for _, tag := range []string{ExitTag, exitTrialTag} {
		if h := i.Outbound.GetHandler(tag); h != nil {
			_ = h.Close()
		}
	}
	return i.Instance.Close()
}

// cutOutbound removes an outbound and ends its connections, where removeOutbound lets them
// finish.
func (i *instance) cutOutbound(ctx context.Context, tag string) {
	_ = i.Outbound.RemoveHandler(ctx, tag)
}

// cutExit removes the exit hop and ends its connections, also those of the hops that a change
// of network replaced: they still go through the old server and device.
func (i *instance) cutExit(ctx context.Context) {
	i.cutOutbound(ctx, ExitTag)
	i.finishing = slices.DeleteFunc(i.finishing, func(h outbound.Handler) bool {
		if h.Tag() != ExitTag {
			return false
		}
		_ = h.Close()
		return true
	})
}

// cutDrained ends the connections of outbounds that were already removed and are finishing.
func (i *instance) cutDrained() {
	for _, h := range i.finishing {
		_ = h.Close()
	}
	i.finishing = nil
}

// rememberDrained keeps h until its last connection ends, so that cutDrained can reach it.
func (i *instance) rememberDrained(h outbound.Handler) {
	i.finishing = append(slices.DeleteFunc(i.finishing, func(h outbound.Handler) bool {
		p, ok := h.(*proxyman.Handler)
		return ok && p.Ctx.Err() != nil
	}), h)
}

package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/steps"
	"github.com/xtls/xray-core/app/router"
	"github.com/xtls/xray-core/common/geodata"
	corenet "github.com/xtls/xray-core/common/net"
	xserial "github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
	_ "github.com/xtls/xray-core/main/distro/all" // registers all protocols/transports
)

// Core owns the single Xray instance. Everything else in masird talks to this, never to *core.Instance.
type Core struct {
	assetDir string // where geoip.dat and geosite.dat live

	mu            sync.RWMutex
	inst          *instance
	cur           *Profile
	generation    uint64
	retired       map[string]retiredOutbound
	spent         map[string]time.Time // removed profile outbounds whose counters remain; see ForgetCounters
	retireTimer   *time.Timer
	liveDNSConfig json.RawMessage
	systemDNS     systemDNS
	stalled       time.Time          // when connections were last opened afresh for DNS
	stopWatch     context.CancelFunc // ends watchNetwork for inst

	prepareMu sync.Mutex // taken before mu; one Prepare at a time
	standby   *standby   // nil while Xray runs
}

type systemDNS interface {
	before(*Profile) error
	after(context.Context, *Profile) error
	close() error
}

// New takes the directory holding geoip.dat/geosite.dat (e.g. the bundle's Resources/).
func New(assetDir string) *Core {
	if assetDir != "" {
		_ = os.Setenv("XRAY_LOCATION_ASSET", assetDir)
	}
	return &Core{assetDir: assetDir}
}

// AssetDir is where Xray reads geoip.dat and geosite.dat.
func (c *Core) AssetDir() string { return c.assetDir }

// ReloadGeodata makes the running Xray use new geo files. Xray caches what it loaded,
// so rebuilding the config alone would keep the old data.
func ReloadGeodata() error {
	return errors.Join(geodata.IPReg.Reload(), geodata.DomainReg.Reload())
}

// Apply is the single entry point for changes. It restarts Xray or patches it live.
// If p can't run at all, the previous profile is brought back and the error returned.
func (c *Core) Apply(ctx context.Context, p *Profile) error {
	c.mu.Lock() // held for the whole apply so changes cannot interleave
	defer c.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	prev := c.cur
	if c.systemDNS != nil {
		if beforeErr := c.systemDNS.before(p); beforeErr != nil {
			// before() can have cleared DNS for the previous inbound before failing
			// to restore it. Reinstate the still-running profile, or stop Xray if
			// even that fails so no tunnel runs without its DNS.
			if c.inst != nil {
				if aerr := c.systemDNS.after(context.WithoutCancel(ctx), c.cur); aerr != nil {
					return errors.Join(beforeErr, aerr, c.stopLocked())
				}
			}
			return beforeErr
		}
		steps.Mark(ctx, "DNS off")
	}
	err := c.applyLocked(ctx, p)
	steps.Mark(ctx, "routing")
	if err != nil && c.inst != nil && c.systemDNS != nil {
		// A live apply can fail before removing the old inbound, after before()
		// suspended DNS. Reinstate DNS for the profile that still runs.
		err = errors.Join(err, c.systemDNS.after(context.WithoutCancel(ctx), c.cur))
	}
	if err == nil && c.systemDNS != nil {
		if dnsErr := c.systemDNS.after(ctx, p); dnsErr != nil {
			err = errors.Join(dnsErr, c.stopLocked())
		}
	}
	if err != nil && c.inst == nil && prev != nil {
		if rerr := c.restartLocked(context.WithoutCancel(ctx), prev); rerr != nil {
			return errors.Join(err, rerr)
		}
		if c.systemDNS != nil {
			if rerr := c.systemDNS.after(context.WithoutCancel(ctx), prev); rerr != nil {
				return errors.Join(err, rerr, c.stopLocked())
			}
		}
	}
	return err
}

// applyLocked is the only place that changes c.cur, so c.cur always describes what Xray runs.
func (c *Core) applyLocked(ctx context.Context, p *Profile) error {
	// Changing where proxied traffic leaves needs the rules replaced in one step. Stock Xray
	// can't do that while it runs.
	exits := c.cur != nil && (p.hasOutbound(ExitTag) || c.cur.hasOutbound(ExitTag))
	if c.inst == nil || p.needsRestart(c.cur) || exits && !c.inst.liveRules {
		return c.restartLocked(ctx, p)
	}
	if err := c.applyLiveLocked(ctx, c.cur, p); err != nil {
		// Live state is now partially applied. Rebuild from scratch rather than guess.
		if restartErr := c.restartLocked(context.WithoutCancel(ctx), p); restartErr != nil {
			return errors.Join(err, restartErr, c.stopLocked())
		}
		return nil
	}
	c.cur = p
	return nil
}

func (c *Core) Running() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.inst != nil
}

func (c *Core) GetVersion() string {
	return core.Version()
}

// SelectedInboundTag marks connections that may only leave through the selected server.
// The composer adds one rule for it, named the same, and only while a server is selected.
const SelectedInboundTag = "masir-selected"

// DNSUpstreamRuleTag names the rule for Masir's DNS over HTTPS requests. Like
// SelectedInboundTag's, it may not lead to a provider's direct outbound.
const DNSUpstreamRuleTag = "masir-dns-upstream"

// ErrNoSelection means Xray isn't running with a selected server.
var ErrNoSelection = errors.New("no server is selected and running")

// Selected reaches the network only through the selected server, and past it the exit hop
// when there is one. Unlike Core.Dial it ignores the routing mode and the user's rules, and
// it never falls back to direct.
type Selected struct{ Core *Core }

// Running reports whether a connection can be made through the selected server.
func (s Selected) Running() bool {
	s.Core.mu.RLock()
	defer s.Core.mu.RUnlock()
	return s.Core.hasSelectionLocked()
}

// Dial opens a connection through the selected server, or fails.
func (s Selected) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c := s.Core
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.hasSelectionLocked() {
		return nil, ErrNoSelection
	}
	return c.dialSelectedLocked(ctx, network, addr)
}

func (c *Core) dialSelectedLocked(ctx context.Context, network, addr string) (net.Conn, error) {
	dest, err := corenet.ParseDestination(network + ":" + addr)
	if err != nil {
		return nil, err
	}
	return core.Dial(session.ContextWithInbound(ctx, &session.Inbound{Tag: SelectedInboundTag}), c.inst.Instance, dest)
}

func (c *Core) hasSelectionLocked() bool {
	if c.inst == nil || c.cur == nil {
		return false
	}
	return slices.ContainsFunc(c.cur.rules, func(r item) bool { return r.Tag == SelectedInboundTag })
}

// Dial opens a connection through the running Xray, following its routing rules.
func (c *Core) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	inst := c.inst
	if inst == nil {
		return nil, ErrNotRunning
	}
	dest, err := corenet.ParseDestination(network + ":" + addr)
	if err != nil {
		return nil, err
	}
	return core.Dial(ctx, inst.Instance, dest)
}

func (c *Core) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropStandby()
	return c.stopLocked()
}

// CloseHeld is Close for a daemon whose successor is about to start, while something else
// keeps traffic from leaving. It leaves the system's DNS to that successor.
func (c *Core) CloseHeld() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d, ok := c.systemDNS.(interface{ leave() }); ok {
		d.leave()
	}
	c.dropStandby()
	return c.stopLocked()
}

// Settle waits for what Close leaves running after it returns. The process must not exit
// before it.
func (c *Core) Settle() {
	c.mu.RLock()
	dns := c.systemDNS
	c.mu.RUnlock()
	if s, ok := dns.(interface{ settle() }); ok {
		s.settle()
	}
}

func (c *Core) restartLocked(ctx context.Context, p *Profile) (err error) {
	defer recoverXray(&err)
	raw, err := p.bootstrap()
	if err != nil {
		return err
	}
	inst := c.takeStandby(raw)
	defer func() {
		// Half started, it can hold the ports the previous profile needs back.
		if r := recover(); r != nil {
			switch {
			case inst == nil:
			case c.inst == inst:
				_ = c.stopLocked()
			default:
				_ = inst.Close()
			}
			panic(r)
		}
	}()
	var cfg *core.Config
	if inst == nil {
		if cfg, err = loadConfig(bytes.NewReader(raw)); err != nil {
			return fmt.Errorf("xray config: %w", err)
		}
	}
	if err := c.stopLocked(); err != nil {
		if inst != nil {
			_ = inst.Close()
		}
		return err
	}
	if inst == nil {
		if inst, err = newInstance(cfg); err != nil {
			return err
		}
	}
	if err := inst.routes.configureScopes(inst, p); err != nil {
		_ = inst.Close()
		return err
	}
	steps.Mark(ctx, "build")

	if inst.dns != nil {
		inst.dns.stalled = func() { c.reconnect(inst, dnsStalled, "DNS stopped answering") }
	}
	if err := inst.Start(); err != nil {
		_ = inst.Close()
		return err
	}
	steps.Mark(ctx, "tunnel")
	if err := inst.observers.configure(inst, p); err != nil {
		_ = inst.Close()
		return err
	}
	c.liveDNSConfig = p.base["dns"]
	c.inst, c.cur = inst, p
	c.generation++
	if err := c.setFallback(ctx, p.fallback); err != nil {
		c.stopLocked()
		return err
	}
	watch, stop := context.WithCancel(context.Background())
	c.stalled, c.stopWatch = time.Time{}, stop
	go c.watchNetwork(watch, inst)
	return nil
}

func (c *Core) stopLocked() error {
	var err error
	if c.systemDNS != nil {
		err = c.systemDNS.close()
	}
	c.generation++
	if c.stopWatch != nil {
		c.stopWatch()
		c.stopWatch = nil
	}
	if c.retireTimer != nil {
		c.retireTimer.Stop()
		c.retireTimer = nil
	}
	c.retired, c.spent = nil, nil
	c.liveDNSConfig = nil
	if c.inst != nil {
		_ = c.inst.Close()
	}
	c.inst, c.cur = nil, nil
	return err
}

// applyLiveLocked order: sync inbounds, add/replace outbounds, swap rules, then drop outbounds nothing needs.
// The fallback goes last: retargeting its balancer is atomic, so the mode changes all at once.
//
// The exit hop is the exception. What it replaces is removed before the rules change and
// added after, so for that moment proxied traffic is refused. It never takes the old way out.
func (c *Core) applyLiveLocked(ctx context.Context, old, next *Profile) (err error) {
	defer recoverXray(&err)
	table, err := next.replacementRouting(old)
	if err != nil {
		return err
	}

	if err := c.syncInbounds(ctx, old.inbounds, next.inbounds); err != nil {
		return err
	}
	steps.Mark(ctx, "tunnel")

	oldOut := byTag(old.outbounds)
	nextOut := byTag(next.outbounds)

	exit := planExit(old, next)
	if exit.remove {
		c.inst.cutOutbound(ctx, ExitTag)
	}
	if exit.starting {
		for _, o := range old.outbounds {
			if _, keep := nextOut[o.Tag]; selectedOutbound(o.Tag) || !keep && isProfileOutbound(o.Tag) {
				c.inst.cutOutbound(ctx, o.Tag)
				delete(oldOut, o.Tag)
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
		// The old health checks may go out directly. Balancers do without results until the
		// new ones have some.
		c.inst.observers.retain(next)
	}
	var late []item

	var leaving []item
	for _, o := range old.outbounds {
		if _, keep := nextOut[o.Tag]; !keep && isProfileOutbound(o.Tag) {
			leaving = append(leaving, o)
		}
	}
	if err := c.refreshBootstrapDNS(next, leaving); err != nil {
		return err
	}

	for _, o := range next.outbounds {
		if o.Tag == ExitTag && (exit.remove || exit.starting) {
			late = append(late, o)
			continue
		}
		if retired, ok := c.retired[o.Tag]; ok && bytes.Equal(retired.item.JSON, o.JSON) {
			delete(c.retired, o.Tag)
			continue
		}

		prev, exists := oldOut[o.Tag]
		if exists && bytes.Equal(prev.JSON, o.JSON) {
			continue
		}
		if exists { // no "update" in the API: replace = remove + add (brief gap for that tag)
			if err := c.removeOutbound(ctx, o.Tag); err != nil {
				return err
			}
		}
		if err := c.addOutbound(ctx, o); err != nil {
			return err
		}
	}

	if (len(old.scopes) > 0 || len(next.scopes) > 0) && !bytes.Equal(marshal(old.scopes), marshal(next.scopes)) {
		if err := c.inst.routes.configureScopes(c.inst, next); err != nil {
			return err
		}
	}

	c.inst.routes.publication.Lock()
	c.inst.routes.staging = true
	c.inst.routes.publication.Unlock()

	if !bytes.Equal(marshal(old.observers), marshal(next.observers)) {
		if err := c.inst.observers.configure(c.inst, next); err != nil {
			return err
		}
	}

	if err := c.publishRouting(ctx, old, next, table); err != nil {
		return err
	}
	for _, o := range late {
		if err := c.addOutbound(ctx, o); err != nil {
			return err
		}
	}

	retiredAny := false
	for _, o := range old.outbounds {
		if _, removed := oldOut[o.Tag]; !removed || o.Tag == ExitTag {
			continue // cut above
		}
		if _, keep := nextOut[o.Tag]; !keep {
			if isProfileOutbound(o.Tag) {
				c.retireOutboundDeferred(o)
				retiredAny = true
				continue
			}
			if err := c.removeOutbound(ctx, o.Tag); err != nil {
				return err
			}
		}
	}
	if retiredAny {
		c.reapRetired()
	}
	return nil
}

// Publish rules and the exact fallback together. Route lookups retain the old
// scopes and observers until the table swap has excluded their lookups.
func (c *Core) publishRouting(ctx context.Context, old, next *Profile, table *router.Config) error {
	scoped := c.inst.routes
	defer c.finishRoutingPublication(next)
	if table != nil {
		outer, err := c.inst.newRouter(table)
		if err != nil {
			return err
		}
		if err := outer.Start(); err != nil {
			return err
		}
		if next.fallback.balancer != "" {
			if err := outer.SetOverrideTarget(next.fallback.balancer, next.fallback.target); err != nil {
				_ = outer.Close()
				return err
			}
		}
		scoped.publication.Lock()
		previous := scoped.Router
		scoped.Router = outer
		scoped.retainScopes(next)
		scoped.publishTable()
		cleanup := scoped.onIdle
		scoped.onIdle = func() {
			if cleanup != nil {
				cleanup()
			}
			_ = previous.Close()
		}
		scoped.publication.Unlock()
		return nil
	}

	// Only the tail that differs is rewritten: Xray appends rules in order, so leaving
	// the unchanged head alone keeps the order and leaves its rules untouched.
	if n := commonPrefix(old.rules, next.rules); n < len(old.rules) || n < len(next.rules) {
		for i := len(old.rules) - 1; i >= n; i-- {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := c.inst.routes.RemoveRule(old.rules[i].Tag); err != nil {
				return err
			}
		}
		for _, r := range next.rules[n:] {
			if err := c.addRule(ctx, r); err != nil {
				return err
			}
		}
	}

	if old.fallback != next.fallback {
		if err := c.setFallback(ctx, next.fallback); err != nil {
			return err
		}
	}

	return nil
}

func (c *Core) finishRoutingPublication(next *Profile) {
	scoped, slot := c.inst.routes, c.inst.observers
	scoped.publication.Lock()
	defer scoped.publication.Unlock()
	scoped.staging = false
	scoped.observersOnIdle = func() { slot.retain(next) }
	scoped.cleanupPending.Store(true)
	scoped.cleanupIfIdle()
}

// setFallback points the catch-all's balancer at an outbound. One call, so no rule is
// removed and no connection notices; the balancer's selector is only the start-up value.
func (c *Core) setFallback(ctx context.Context, f fallback) error {
	if f.balancer == "" {
		return nil
	}
	// The mode is daemon state: finish the atomic override even if the caller cancelled.
	return c.inst.routes.SetOverrideTarget(f.balancer, f.target)
}

// Removals go first so a re-added inbound can take over the port of the one it replaces.
func (c *Core) syncInbounds(ctx context.Context, old, next []item) error {
	oldIn, nextIn := byTag(old), byTag(next)
	for _, in := range old {
		if n, keep := nextIn[in.Tag]; !keep || !bytes.Equal(n.JSON, in.JSON) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := c.inst.removeInbound(ctx, in.Tag); err != nil {
				return err
			}
		}
	}
	for _, in := range next {
		if prev, exists := oldIn[in.Tag]; exists && bytes.Equal(prev.JSON, in.JSON) {
			continue
		}
		built, err := buildInbound(in.JSON)
		if err != nil {
			return fmt.Errorf("inbound %q: %w", in.Tag, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := core.AddInboundHandler(c.inst.Instance, built); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) addOutbound(ctx context.Context, o item) error {
	built, err := buildOutbound(o.JSON)
	if err != nil {
		return fmt.Errorf("outbound %q: %w", o.Tag, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	delete(c.spent, o.Tag) // it goes on counting where it left off
	return core.AddOutboundHandler(c.inst.Instance, built)
}

func (c *Core) removeOutbound(ctx context.Context, tag string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.inst.removeOutbound(tag)
	return nil
}

func (c *Core) addRule(ctx context.Context, r item) error {
	built, err := buildRule(r.JSON)
	if err != nil {
		return fmt.Errorf("rule %q: %w", r.Tag, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.inst.routes.AddRule(xserial.ToTypedMessage(built), true) // append preserves rule order
}

func byTag(items []item) map[string]item {
	m := make(map[string]item, len(items))
	for _, it := range items {
		m[it.Tag] = it
	}
	return m
}

func sameItems(a, b []item) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Tag != b[i].Tag || !bytes.Equal(a[i].JSON, b[i].JSON) {
			return false
		}
	}
	return true
}

// commonPrefix is how many leading items are identical, tag and JSON. A change only
// rewrites the rules after it, so an unchanged rule is never removed and re-added.
func commonPrefix(a, b []item) int {
	n := 0
	for n < len(a) && n < len(b) && a[n].Tag == b[n].Tag && bytes.Equal(a[n].JSON, b[n].JSON) {
		n++
	}
	return n
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

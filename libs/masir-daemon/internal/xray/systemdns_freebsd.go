package xray

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

// EnableSystemDNS is called only by the privileged daemon, after it owns its socket.
// Xray's TUN changes the system's DNS itself here; see systemdns.Manager for the rest.
//
// It cleans up after a crashed daemon. With adopt the previous one left the system's DNS for
// this one (see CloseHeld), and RecoverSystemDNS has to follow.
func (c *Core) EnableSystemDNS(adopt bool, _ func() bool) error {
	m, err := systemdns.New()
	if err != nil {
		return err
	}
	clean := m.Recover
	if adopt {
		clean = m.Adopt
	}
	// Another user's daemon with a tunnel doesn't keep this one from starting.
	if err := clean(); err != nil && !errors.Is(err, systemdns.ErrInUse) {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.systemDNS = &tunDNSGuard{manager: m, opened: noteInbound}
	return nil
}

// RecoverSystemDNS restores the system's DNS unless a tunnel is using it.
func (c *Core) RecoverSystemDNS() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g, ok := c.systemDNS.(*tunDNSGuard); ok && g.gateway == "" {
		return g.manager.Recover()
	}
	return nil
}

// CheckHeldRoute has nothing to check: Xray sent a query through the TUN before it changed
// the system's DNS.
func (c *Core) CheckHeldRoute(context.Context) error { return nil }

// tunDNSGuard surrounds a TUN whose DNS Xray sets up itself.
type tunDNSGuard struct {
	manager interface {
		Start(context.Context) error
		Started(context.Context) error
		Stop()
		Leave(server string) error
		Recover() error
	}
	gateway string // where the system's lookups go while the TUN runs
	// opening is set from before until the TUN that is about to open closes the previous
	// one. The right to change the DNS must not lapse in between.
	opening bool
	// opened runs once a TUN is up.
	opened func(context.Context)
}

func (g *tunDNSGuard) before(p *Profile) error {
	raw, _, _, _, err := tunDNS(p)
	if err != nil || raw == "" {
		return err
	}
	if err := g.manager.Start(context.Background()); err != nil {
		return fmt.Errorf("set up the tunnel: %w", err)
	}
	g.opening = true
	return nil
}

func (g *tunDNSGuard) after(ctx context.Context, p *Profile) error {
	g.opening = false
	raw, _, _, gateway, err := tunDNS(p)
	if err != nil {
		return err
	}
	if raw == "" {
		return g.close()
	}
	// Again, for a profile that came back after another one failed.
	if err := g.manager.Start(ctx); err != nil {
		return fmt.Errorf("set up the tunnel: %w", err)
	}
	for _, s := range gateway {
		if a, err := netip.ParsePrefix(s); err == nil && a.Addr().Is4() {
			g.gateway = a.Addr().String()
			break
		}
	}
	if g.opened != nil {
		g.opened(ctx)
	}
	return g.manager.Started(ctx)
}

// leave keeps the system's lookups pointed at a tunnel that is about to close.
func (g *tunDNSGuard) leave() {
	if g.gateway == "" {
		return
	}
	if err := g.manager.Leave(g.gateway); err != nil {
		log.Printf("system DNS: %v; names may be asked outside the tunnel until the next daemon runs", err)
	}
}

func (g *tunDNSGuard) close() error {
	g.gateway = ""
	if g.opening {
		g.opening = false
		return nil
	}
	g.manager.Stop()
	return nil
}

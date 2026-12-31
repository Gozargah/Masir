//go:build darwin || linux || windows

package xray

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/localdns"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/steps"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

// EnableSystemDNS is called only by the privileged daemon, after it owns its
// socket. Tests and temporary latency-test instances never alter system DNS.
//
// It restores what a crashed daemon left, unless adopt says that the previous one left it
// for this one (see CloseHeld). Then RecoverSystemDNS has to follow. held reports whether
// something else has the routes for now, to keep traffic in.
func (c *Core) EnableSystemDNS(adopt bool, held func() bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, err := systemdns.New()
	if err != nil {
		return err
	}
	routes := tunRoutes()
	if adopt {
		m.Adopt()
	} else if err := m.Recover(); err == nil {
		routes.recover()
	} else if runtime.GOOS != "linux" || !errors.Is(err, systemdns.ErrInUse) {
		return err // on Linux another user's daemon never kept this one from starting
	}
	dns := &macDNS{
		manager: m,
		startLocal: func(listen, upstream string) (localServer, error) {
			return localdns.Start(listen, upstream)
		},
		checkLocal: localdns.Check,
		checkRoute: func(ctx context.Context, name, server string) error {
			err := systemdns.CheckTunRoute(ctx, name, server)
			if err != nil && held() {
				return errRouteHeld // the route leads there on purpose, and here afterwards
			}
			return err
		},
	}
	c.systemDNS = dns
	if routes != nil {
		c.systemDNS = &routedDNS{routes: routes, dns: dns}
	}
	return nil
}

// takeover is what has the system's DNS, or nil.
func (c *Core) takeover() *macDNS {
	d := c.systemDNS
	if r, ok := d.(*routedDNS); ok {
		d = r.dns
	}
	m, _ := d.(*macDNS)
	return m
}

// errRouteHeld says that a route can only be checked once traffic isn't held anymore.
var errRouteHeld = errors.New("traffic is held")

// CheckHeldRoute makes the check of the TUN's DNS route that Start had to leave out. The
// tunnel runs by now, so what to do about a route that leads elsewhere is up to the caller.
func (c *Core) CheckHeldRoute(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.takeover()
	if m == nil || m.unchecked == nil || m.active == "" {
		return nil
	}
	check := m.unchecked
	m.unchecked = nil
	return check(ctx)
}

// RecoverSystemDNS restores the system's DNS, and its routes, unless a tunnel uses them.
func (c *Core) RecoverSystemDNS() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.takeover()
	if m == nil || m.active != "" || m.pending {
		return nil
	}
	if err := m.manager.Recover(); err != nil {
		return err
	}
	if r, ok := c.systemDNS.(*routedDNS); ok {
		r.routes.recover()
	}
	return nil
}

type localServer interface{ Close() error }

type macDNS struct {
	manager interface {
		Start(context.Context, string, []string) error
		Stop() error
		Recover() error
		Leave()
	}
	startLocal func(listen, upstream string) (localServer, error)
	checkLocal func(listen string) error
	// unchecked is checkRoute for the running tunnel, when it couldn't be done yet.
	unchecked  func(context.Context) error
	checkRoute func(context.Context, string, string) error
	server     localServer
	active     string
	pending    bool // a restore failed; DNS may need to be stopped or reapplied
}

func tunDNS(p *Profile) (raw string, name string, servers []string, gateway []string, err error) {
	for _, in := range p.inbounds {
		if in.Tag != "tun-in" {
			continue
		}
		var config struct {
			Protocol string `json:"protocol"`
			Settings struct {
				Name    string   `json:"name"`
				DNS     []string `json:"dns"`
				Gateway []string `json:"gateway"`
			} `json:"settings"`
		}
		if err := json.Unmarshal(in.JSON, &config); err != nil {
			return "", "", nil, nil, err
		}
		if config.Protocol == "tun" {
			return string(in.JSON), config.Settings.Name, config.Settings.DNS, config.Settings.Gateway, nil
		}
	}
	return "", "", nil, nil, nil
}

func (m *macDNS) before(p *Profile) error {
	raw, _, _, _, err := tunDNS(p)
	if err != nil {
		return err
	}
	if m.pending || (m.active != "" && raw != m.active) {
		if err := m.close(); err != nil {
			return err
		} // restore before removing or replacing the inbound
	}
	// Check the local resolver port before Xray brings the TUN up, so a busy
	// 127.0.0.1:53 fails without briefly taking over the system routes.
	if raw != "" && m.server == nil && m.checkLocal != nil {
		if err := m.checkLocal(localdns.ListenAddress()); err != nil {
			return fmt.Errorf("configure system DNS: %w", err)
		}
	}
	return nil
}

func (m *macDNS) after(ctx context.Context, p *Profile) error {
	raw, name, _, gateway, err := tunDNS(p)
	if err != nil || raw == "" {
		return err
	}
	if raw == m.active && !m.pending {
		return nil
	}
	if len(gateway) == 0 {
		return fmt.Errorf("configure system DNS: TUN has no gateway")
	}
	upstream, err := localdns.Endpoint(gateway[0])
	if err != nil {
		return fmt.Errorf("configure system DNS: %w", err)
	}
	m.unchecked = nil
	if m.checkRoute != nil {
		check := func(ctx context.Context) error {
			return m.checkRoute(ctx, name, strings.TrimSuffix(upstream, ":53"))
		}
		if err := check(ctx); errors.Is(err, errRouteHeld) {
			m.unchecked = check
		} else if err != nil {
			return fmt.Errorf("configure system DNS: %w", err)
		}
		steps.Mark(ctx, "DNS route")
	}
	if m.startLocal != nil && m.server == nil {
		srv, err := m.startLocal(localdns.ListenAddress(), upstream)
		if err != nil {
			return fmt.Errorf("configure system DNS: %w", err)
		}
		m.server = srv
		steps.Mark(ctx, "DNS listener")
	}
	// A failed Stop may have restored the OS DNS while keeping the journal, or
	// left the override in place. Start retries the retained restore and then
	// reinstalls DNS for the profile that is still running.
	if err := m.manager.Start(ctx, name, []string{localdns.Address()}); err != nil {
		// Restore the OS resolver before closing the listener: manager.Start
		// may have changed it before failing, and its own rollback may fail.
		if stopErr := m.manager.Stop(); stopErr != nil {
			m.pending = true
			log.Printf("system DNS: restore after failed start: %v", stopErr)
			return errors.Join(fmt.Errorf("configure system DNS: %w", err), fmt.Errorf("restore system DNS: %w", stopErr))
		}
		m.active = ""
		m.pending = false
		if m.server != nil {
			if cerr := m.server.Close(); cerr != nil {
				m.pending = true
				return errors.Join(fmt.Errorf("configure system DNS: %w", err), fmt.Errorf("close local DNS: %w", cerr))
			}
			m.server = nil
		}
		return fmt.Errorf("configure system DNS: %w", err)
	}
	m.active = raw
	m.pending = false
	return nil
}

// reserve makes sure that no other daemon has the DNS, and keeps it so until close.
func (m *macDNS) reserve() error {
	if r, ok := m.manager.(interface{ Reserve() error }); ok {
		return r.Reserve()
	}
	return nil
}

// settle waits for the OS cache flush that follows a change of the resolver.
func (m *macDNS) settle() {
	if s, ok := m.manager.(interface{ Settle() }); ok {
		s.Settle()
	}
}

// leave closes the local resolver without giving the system's DNS back.
func (m *macDNS) leave() {
	if m.active == "" || m.pending {
		return // nothing taken over, or a restore that close has to finish
	}
	m.manager.Leave()
	if m.server != nil {
		if err := m.server.Close(); err != nil {
			log.Printf("system DNS: close local DNS: %v", err)
		}
		m.server = nil
	}
	m.active = ""
}

func (m *macDNS) close() error {
	err := m.manager.Stop()
	if err != nil {
		// Keep active/pending so before() retries Stop and after() retries Start
		// even for the same TUN inbound that was already active.
		m.pending = true
		log.Printf("system DNS: %v (recovery journal retained)", err)
		return err
	}
	if m.server != nil {
		if cerr := m.server.Close(); cerr != nil {
			m.pending = true
			return fmt.Errorf("close local DNS: %w", cerr)
		}
		m.server = nil
	}
	m.active = ""
	m.pending = false
	return nil
}

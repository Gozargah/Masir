//go:build linux

package systemdns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// Manager owns Masir's systemd-resolved link settings while the TUN runs.
// Tailscale's link is never modified: when Tailscale is in primary mode (its
// link has ~. / default-route), Masir's link keeps its loopback DNS server but
// stops being a default route, so resolved sends queries to Tailscale which
// forwards non-tailnet names back to Masir's loopback resolver.
type Manager struct {
	mu      sync.Mutex
	iface   string
	servers []string
	primary bool // last applied Tailscale-primary state
	active  bool
	cancel  context.CancelFunc
	done    chan struct{}
	run     func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func New() (*Manager, error) {
	return &Manager{run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}}, nil
}

func (m *Manager) Recover() error { return nil }

func (m *Manager) resolvectl(ctx context.Context, action string, args ...string) error {
	all := append([]string{action}, args...)
	out, err := m.run(ctx, "resolvectl", all...)
	if err != nil {
		return fmt.Errorf("resolvectl %s: %w: %s", strings.Join(all, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *Manager) Start(ctx context.Context, name string, servers []string) error {
	if len(servers) == 0 {
		return errors.New("TUN has no DNS servers")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active {
		if m.iface == name && slices.Equal(m.servers, servers) {
			return nil
		}
		return errors.New("system DNS already active with a different link")
	}
	if err := m.resolvectl(ctx, "dns", name, servers[0]); err != nil {
		return err
	}
	m.iface = name
	m.servers = slices.Clone(servers)
	m.active = true
	primary, err := m.detectTailscalePrimary(ctx)
	if err != nil {
		_ = m.resolvectl(context.Background(), "revert", name)
		m.active = false
		m.iface, m.servers = "", nil
		return err
	}
	if err := m.applyMode(ctx, name, primary); err != nil {
		_ = m.resolvectl(context.Background(), "revert", name)
		m.active = false
		m.iface, m.servers = "", nil
		return err
	}
	m.primary = primary
	watchCtx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.done = make(chan struct{})
	go m.watch(watchCtx, name)
	return nil
}

func (m *Manager) applyMode(ctx context.Context, name string, tailscalePrimary bool) error {
	if tailscalePrimary {
		if err := m.resolvectl(ctx, "default-route", name, "no"); err != nil {
			return err
		}
		return m.resolvectl(ctx, "domain", name, "")
	}
	if err := m.resolvectl(ctx, "domain", name, "~."); err != nil {
		return err
	}
	return m.resolvectl(ctx, "default-route", name, "yes")
}

func (m *Manager) watch(ctx context.Context, name string) {
	defer close(m.done)
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.mu.Lock()
			if m.active && m.iface == name {
				primary, err := m.detectTailscalePrimary(ctx)
				if err == nil && primary != m.primary {
					if err := m.applyMode(ctx, name, primary); err == nil {
						m.primary = primary
					}
				}
			}
			m.mu.Unlock()
		}
	}
}

func (m *Manager) Stop() error {
	m.mu.Lock()
	if !m.active {
		m.mu.Unlock()
		return nil
	}
	cancel, done := m.cancel, m.done
	name := m.iface
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err := m.resolvectl(context.Background(), "revert", name)
	if err != nil {
		return fmt.Errorf("revert systemd-resolved link %s: %w", name, err)
	}
	m.active = false
	m.iface, m.servers = "", nil
	m.cancel, m.done = nil, nil
	return nil
}

func (m *Manager) detectTailscalePrimary(ctx context.Context) (bool, error) {
	iface := tailscaleInterface()
	if iface == "" {
		return false, nil
	}
	defaults, err := m.resolvectlLinks(ctx, "default-route")
	if err != nil {
		return false, err
	}
	if defaults[iface] == "yes" {
		return true, nil
	}
	domains, err := m.resolvectlLinks(ctx, "domain")
	if err != nil {
		return false, err
	}
	for _, d := range strings.Fields(domains[iface]) {
		if d == "~." {
			return true, nil
		}
	}
	return false, nil
}

// resolvectlLinks parses the "Link N (name): value" lines printed by
// resolvectl dns/domain/default-route.
func (m *Manager) resolvectlLinks(ctx context.Context, action string) (map[string]string, error) {
	out, err := m.run(ctx, "resolvectl", action)
	if err != nil {
		return nil, fmt.Errorf("resolvectl %s: %w: %s", action, err, strings.TrimSpace(string(out)))
	}
	res := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		open := strings.Index(line, "(")
		close := strings.Index(line, "):")
		if !strings.HasPrefix(line, "Link ") || open < 0 || close < open {
			continue
		}
		name := line[open+1 : close]
		res[name] = strings.TrimSpace(line[close+2:])
	}
	return res, nil
}

var tailscaleInterface = findTailscaleInterface

func findTailscaleInterface() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	_, ula, _ := net.ParseCIDR("fd7a:115c:a1e0::/48")
	for _, iface := range ifs {
		if iface.Name == "tailscale0" {
			return iface.Name
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err != nil {
				continue
			}
			if cgnat.Contains(ip) || ula.Contains(ip) {
				return iface.Name
			}
		}
	}
	return ""
}

// CheckTunRoute verifies that server routes through the TUN interface.
func CheckTunRoute(ctx context.Context, name, server string) error {
	out, err := exec.CommandContext(ctx, "ip", "-4", "route", "get", server).CombinedOutput()
	if err != nil {
		return fmt.Errorf("route to TUN DNS %s: %w: %s", server, err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(" "+string(out)+" ", " dev "+name+" ") {
		return fmt.Errorf("TUN DNS %s is not routed through %s", server, name)
	}
	return nil
}

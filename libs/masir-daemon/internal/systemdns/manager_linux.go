//go:build linux

package systemdns

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	corelocaldns "github.com/Gozargah/Masir/libs/masir-core/localdns"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// Manager owns Masir's systemd-resolved link settings while the TUN runs.
// Tailscale's link is never modified: when Tailscale is in primary mode (its
// link has ~. / default-route), Masir's link keeps its loopback DNS server but
// stops being a default route, so resolved sends queries to Tailscale which
// forwards non-tailnet names back to Masir's loopback resolver.
type Manager struct {
	mu       sync.Mutex
	iface    string
	servers  []string
	primary  bool // last successfully applied Tailscale-primary state
	synced   bool // applied mode matches primary
	active   bool
	unlinked bool     // no systemd-resolved: the firewall rule alone brings lookups to Masir
	tables   []string // the firewall rule's tables: they were there, so they have to stay
	stopping bool
	cancel   context.CancelFunc
	done     chan struct{}
	run      func(ctx context.Context, stdin, name string, args ...string) ([]byte, error)
	// lock is the machine-wide right to change these settings. A Manager has it from the
	// beginning of Start until they are gone, or left to the next daemon.
	lock   func() (func(), error)
	unlock func()
	// note records whether the firewall rule may be there, for those who can't list the
	// firewall's tables: the rule outlives a daemon that is killed. See package leftover.
	note func(there bool)
}

const commandTimeout = 5 * time.Second

func New() (*Manager, error) {
	return &Manager{
		run: func(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
			if _, ok := ctx.Deadline(); !ok {
				// A command that hangs must not outlive this process: it could undo what
				// the next daemon sets up.
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, commandTimeout)
				defer cancel()
			}
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Stdin = strings.NewReader(stdin)
			return cmd.CombinedOutput()
		},
		lock: func() (func(), error) { return lockFile(paths.PrivilegedRunDir, "dns.lock", 0, 0o755) },
		note: noteRule,
	}, nil
}

func noteRule(there bool) {
	file := filepath.Join(paths.PrivilegedRunDir, leftover.DNSNote)
	var err error
	if there {
		err = os.WriteFile(file, nil, 0o644) // the lock made sure that only root can write there
	} else if err = os.Remove(file); errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		log.Printf("system DNS: %v", err)
	}
}

func (m *Manager) noted(there bool) {
	if m.note != nil { // tests may have none
		m.note(there)
	}
}

func (m *Manager) acquire() error {
	if m.unlock != nil || m.lock == nil { // tests have no lock
		return nil
	}
	unlock, err := m.lock()
	if err == nil {
		m.unlock = unlock
	}
	return err
}

// release gives the right up unless the settings are still there.
func (m *Manager) release() {
	if m.unlock != nil && !m.active {
		m.unlock()
		m.unlock = nil
	}
}

// Recover reverts any link still pointing at Masir's loopback resolver after
// an interrupted takeover (for example a failed rollback followed by a daemon
// restart), and removes the firewall rule a crash left behind. If resolvectl is
// unavailable there is no link to recover. It leaves alone what another process set up.
func (m *Manager) Recover() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.acquire(); err != nil {
		return err
	}
	defer m.release()
	errs := []error{m.unblockOutside()}
	// One limit for all links, so that whoever ends the process if this hangs knows when.
	ctx, cancel := context.WithTimeout(context.Background(), 4*commandTimeout)
	defer cancel()
	out, err := m.run(ctx, "", "resolvectl", "dns")
	if err != nil {
		return errors.Join(errs...)
	}
	for name, value := range parseResolvectlLinks(string(out)) {
		if !strings.Contains(" "+value+" ", " "+corelocaldns.Address()+" ") {
			continue
		}
		if err := m.resolvectl(ctx, "revert", name); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) resolvectl(ctx context.Context, action string, args ...string) error {
	all := append([]string{action}, args...)
	out, err := m.run(ctx, "", "resolvectl", all...)
	if err != nil {
		return fmt.Errorf("resolvectl %s: %w: %s", strings.Join(all, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Reserve takes the machine-wide right to change the DNS ahead of Start, for what has to be
// set up before it. Stop gives it up.
func (m *Manager) Reserve() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.acquire()
}

func (m *Manager) Start(ctx context.Context, name string, servers []string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("TUN interface name is empty")
	}
	if len(servers) == 0 {
		return errors.New("TUN has no DNS servers")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.acquire(); err != nil {
		return err
	}
	defer m.release()
	if m.active {
		if m.stopping {
			return errors.New("system DNS is being stopped")
		}
		if m.iface != name || !slices.Equal(m.servers, servers) {
			return errors.New("system DNS already active with a different link")
		}
		if m.watching() {
			return nil
		}
		if m.unlinked {
			if err := m.blockOutside(ctx, servers[0]); err != nil {
				return err
			}
			m.startWatch(name)
			return nil
		}
		// The watcher exited after a failed Stop/revert. Reapply the link
		// settings and restart monitoring before treating this as a no-op.
		if err := m.resolvectl(ctx, "dns", name, servers[0]); err != nil {
			return err
		}
		primary, err := m.detectTailscalePrimary(ctx)
		if err != nil {
			return err
		}
		if err := m.applyMode(ctx, name, primary); err != nil {
			m.synced = false
			return err
		}
		m.primary = primary
		m.synced = true
		if err := m.tryBlockOutside(ctx, servers[0]); err != nil {
			return err
		}
		m.startWatch(name)
		return nil
	}
	if err := m.resolvectl(ctx, "dns", name, servers[0]); err != nil {
		if _, listErr := m.run(ctx, "", "resolvectl", "dns"); listErr == nil {
			return err // systemd-resolved works, so this link is the problem
		}
		return m.startUnlinked(ctx, name, servers)
	}
	m.iface = name
	m.servers = slices.Clone(servers)
	m.active = true
	m.synced = false
	primary, err := m.detectTailscalePrimary(ctx)
	if err != nil {
		return m.rollbackStart(name, err)
	}
	if err := m.applyMode(ctx, name, primary); err != nil {
		return m.rollbackStart(name, err)
	}
	m.primary = primary
	m.synced = true
	if err := m.tryBlockOutside(ctx, servers[0]); err != nil {
		return m.rollbackStart(name, err)
	}
	m.startWatch(name)
	return nil
}

// startUnlinked is Start for a system without systemd-resolved. Programs then ask the
// servers in /etc/resolv.conf themselves: Xray answers what goes into the TUN, and the
// firewall rule brings the rest to Masir's resolver. Without the rule, lookups to a
// resolver on the local network would leave the tunnel, so it is required here.
func (m *Manager) startUnlinked(ctx context.Context, name string, servers []string) error {
	if onlyResolvedStub() {
		// Lookups go to an address where nothing answers, and loopback isn't redirected.
		return errors.New("systemd-resolved isn't running, but /etc/resolv.conf still points to it")
	}
	m.iface = name // blockOutside reads the TUN's addresses
	if err := m.blockOutside(ctx, servers[0]); err != nil {
		m.iface = ""
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("system DNS needs systemd-resolved or nftables: %w", err)
		}
		return fmt.Errorf("set up the DNS firewall rule: %w", err)
	}
	log.Print("system DNS: systemd-resolved isn't running; the firewall rule alone keeps lookups in the tunnel")
	m.servers = slices.Clone(servers)
	m.active, m.unlinked = true, true
	m.startWatch(name)
	return nil
}

var resolvConf = "/etc/resolv.conf"

// onlyResolvedStub reports whether every name server is systemd-resolved's own.
func onlyResolvedStub() bool {
	data, err := os.ReadFile(resolvConf)
	if err != nil {
		// Its file is missing when it hasn't run since boot, and the link to it stays.
		target, linkErr := os.Readlink(resolvConf)
		return linkErr == nil && strings.Contains(target, "systemd/resolve/")
	}
	stub := false
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		if f[1] != "127.0.0.53" && f[1] != "127.0.0.54" {
			return false
		}
		stub = true
	}
	return stub
}

// rollbackStart reverts a partially applied link. A failed revert keeps the
// link recorded as active so Stop or Recover can retry it.
func (m *Manager) rollbackStart(name string, cause error) error {
	if err := m.resolvectl(context.Background(), "revert", name); err != nil {
		m.synced = false
		return errors.Join(cause, fmt.Errorf("revert systemd-resolved link %s: %w", name, err))
	}
	m.active = false
	m.iface, m.servers = "", nil
	m.synced = false
	m.cancel, m.done = nil, nil
	return cause
}

func (m *Manager) startWatch(name string) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.cancel, m.done = cancel, done
	go m.watch(ctx, name, done)
}

func (m *Manager) watching() bool {
	if m.cancel == nil || m.done == nil {
		return false
	}
	select {
	case <-m.done:
		return false
	default:
		return true
	}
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

func (m *Manager) watch(ctx context.Context, name string, done chan struct{}) {
	defer close(done)
	t := time.NewTicker(watchInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.mu.Lock()
			if m.active && m.iface == name && len(m.tables) > 0 {
				m.keepBlocked(ctx)
			}
			if m.active && m.iface == name && !m.unlinked {
				primary, err := m.detectTailscalePrimary(ctx)
				if err == nil && (!m.synced || primary != m.primary) {
					if err := m.applyMode(ctx, name, primary); err == nil {
						m.primary = primary
						m.synced = true
					} else {
						// Retry on the next tick even if the detected mode does
						// not change, because applyMode can fail halfway.
						m.synced = false
					}
				}
			}
			m.mu.Unlock()
		}
	}
}

// Leave ends the takeover but keeps the firewall rule, for the daemon that starts next to
// Adopt. Until then names don't resolve, which is the point: the network's own resolver
// would be asked outside the tunnel. The link's settings end with the link.
func (m *Manager) Leave() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancel, m.done = nil, nil
	m.active, m.unlinked, m.synced = false, false, false
	m.tables = nil
	m.iface, m.servers = "", nil
	m.release()
}

// Adopt has nothing to prepare: Start replaces the rule in one step, and without a Start,
// Recover removes it.
func (m *Manager) Adopt() {}

func (m *Manager) Stop() error {
	m.mu.Lock()
	if !m.active {
		m.release() // there may have been only a Reserve
		m.mu.Unlock()
		return nil
	}
	if m.stopping {
		m.mu.Unlock()
		return errors.New("system DNS stop already in progress")
	}
	m.stopping = true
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
	defer m.release()
	m.stopping = false
	m.cancel, m.done = nil, nil
	m.synced = false
	if m.unlinked {
		// Every lookup is redirected to a listener that closes next, so the rule has to be
		// gone for certain.
		if err := m.removeTables(); err != nil {
			return err // still active, so a later Stop tries again
		}
		m.active, m.unlinked = false, false
		m.iface, m.servers = "", nil
		return nil
	}
	if err := m.unblockOutside(); err != nil {
		return err // still active, so a later Stop tries again
	}
	if err := m.resolvectl(context.Background(), "revert", name); err != nil {
		// Keep active/iface/servers so a later Stop retries the revert.
		return fmt.Errorf("revert systemd-resolved link %s: %w", name, err)
	}
	m.active = false
	m.iface, m.servers = "", nil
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
	out, err := m.run(ctx, "", "resolvectl", action)
	if err != nil {
		return nil, fmt.Errorf("resolvectl %s: %w: %s", action, err, strings.TrimSpace(string(out)))
	}
	return parseResolvectlLinks(string(out)), nil
}

func parseResolvectlLinks(out string) map[string]string {
	res := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		open := strings.Index(line, "(")
		close := strings.Index(line, "):")
		if !strings.HasPrefix(line, "Link ") || open < 0 || close < open {
			continue
		}
		name := line[open+1 : close]
		res[name] = strings.TrimSpace(line[close+2:])
	}
	return res
}

var tailscaleInterface = findTailscaleInterface

var watchInterval = 2 * time.Second

func findTailscaleInterface() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	_, ula, _ := net.ParseCIDR("fd7a:115c:a1e0::/48")
	for _, iface := range ifs {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		if strings.Contains(strings.ToLower(iface.Name), "tailscale") {
			return iface.Name
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err != nil {
				continue
			}
			if ula.Contains(ip) {
				return iface.Name
			}
		}
	}
	return ""
}

// CheckTunRoute verifies that server routes through the TUN interface.
func CheckTunRoute(ctx context.Context, name, server string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("TUN interface name is empty")
	}
	out, err := command.CombinedOutput(ctx, limits.Local, exec.Command("ip", "-4", "route", "get", server))
	if err != nil {
		return fmt.Errorf("route to TUN DNS %s: %w: %s", server, err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(" "+string(out)+" ", " dev "+name+" ") {
		return fmt.Errorf("TUN DNS %s is not routed through %s", server, name)
	}
	return nil
}

// Package systemdns owns macOS network-service DNS overrides while Xray's TUN runs.
// It deliberately does not implement a firewall or change split-DNS resolvers.
package systemdns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/steps"
)

type service struct {
	ID       string
	Servers  []string // configured addresses; nil means automatic, never DHCP's effective list
	Managed  bool     // enabled physical service in the current network location
	Disabled bool     // DNS protocol exists but is marked inactive (__INACTIVE__)
	Missing  bool     // the service has no DNS protocol entity yet
}

// change is one edit for a service: install addresses, or put back the state the
// journal recorded before the override.
type change struct {
	Servers []string
	Enabled bool
	Remove  bool // delete the DNS protocol entity the override created
}

type backend interface {
	// edit holds the preferences lock through read, mutation, commit and apply.
	edit(context.Context, func([]service, func(string, change) error) error) error
	watch(context.Context, chan<- struct{}) (func(), error)
}

type record struct {
	Original  []string `json:"original"`
	Installed []string `json:"installed"`
	Disabled  bool     `json:"disabled,omitempty"` // original DNS protocol was inactive
	Added     bool     `json:"added,omitempty"`    // override created the DNS protocol entity
	Pending   bool     `json:"pending,omitempty"`  // commit/apply has not yet succeeded
}

// revert is the change that restores what the journal recorded for a service.
func revert(r record) change {
	if r.Added {
		return change{Remove: true}
	}
	return change{Servers: r.Original, Enabled: !r.Disabled}
}

// Manager serializes preferences edits, journals before mutation, and holds a
// machine-wide lock so two users' daemons cannot restore each other's overrides.
type Manager struct {
	mu          sync.Mutex
	b           backend
	dir         string
	records     map[string]record
	journal     map[string]record // what recovery.json holds; nil when that isn't known
	ignored     map[string]bool   // an external DNS edit wins for this tunnel session
	adopt       bool              // the next Start takes over what Leave left
	servers     []string
	unlock      func()
	cancel      context.CancelFunc
	watchEnd    func()
	done        chan struct{}
	lock        func(string) (func(), error)
	checkRoutes func(context.Context, string, []string) error
	flushCache  func()
	flushMu     sync.Mutex
	flushed     chan struct{}                 // closed when the latest flush is done; nil before the first
	flushWaits  bool                          // the latest flush hasn't begun
	saveHook    func(map[string]record) error // tests inject journal failures
}

func New() (*Manager, error) {
	b, err := newNative()
	if err != nil {
		return nil, err
	}
	return &Manager{
		b:           b,
		dir:         "/var/db/masir-dns",
		lock:        rootLock,
		checkRoutes: checkRoutes,
		flushCache:  flushDNSCache,
	}, nil
}

func rootLock(dir string) (func(), error) { return lockDirectory(dir, 0) }

func lockDirectory(dir string, uid int) (func(), error) { return lockFile(dir, "lock", uid, 0700) }

func flushDNSCache() {
	// configd applies a committed change on its own; the flush only drops answers
	// cached from before it. Each command gets its own deadline so a slow
	// dscacheutil cannot consume the budget for the HUP that matters.
	for _, argv := range [][]string{
		{"/usr/bin/dscacheutil", "-flushcache"},
		{"/usr/bin/killall", "-HUP", "mDNSResponder"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
		cancel()
	}
}

// flushSoon flushes without making the caller wait for two commands: the resolver has
// already changed. One flush runs at a time and at most one waits behind it: a flush that
// hasn't begun follows every change so far.
func (m *Manager) flushSoon() {
	if m.flushCache == nil {
		return
	}
	m.flushMu.Lock()
	defer m.flushMu.Unlock()
	if m.flushWaits {
		return
	}
	before, done := m.flushed, make(chan struct{})
	m.flushed, m.flushWaits = done, true
	go func() {
		defer close(done)
		if before != nil {
			<-before
		}
		m.flushMu.Lock()
		m.flushWaits = false
		m.flushMu.Unlock()
		m.flushCache()
	}()
}

// settleTimeout is less than a daemon taking over waits for this one to answer its
// shutdown. The commands normally take a few hundredths of a second.
const settleTimeout = 3 * time.Second

// Settle waits for the latest flush. A process that exits without it can leave answers
// from the tunnel in the OS cache.
func (m *Manager) Settle() {
	m.flushMu.Lock()
	flushed := m.flushed
	m.flushMu.Unlock()
	if flushed == nil {
		return
	}
	select {
	case <-flushed:
	case <-time.After(settleTimeout):
		log.Printf("system DNS: the cache flush is still running after %s", settleTimeout)
	}
}

// Recover is also called on an idle/proxy-only daemon start. Persistent overrides
// from a crash must not depend on turning the tunnel back on to be restored.
func (m *Manager) Recover() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.acquire(); err != nil {
		return err
	}
	defer m.release()
	return m.restore()
}

// Leave ends the takeover but keeps the resolver as it is, for the daemon that starts next
// to Adopt. Until then names don't resolve, which is the point: the network's own resolver
// would be asked outside the tunnel. The journal still says what to restore.
func (m *Manager) Leave() {
	m.stopWatch()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records, m.journal = map[string]record{}, nil
	m.release()
}

// Adopt makes the next Start take over what the previous daemon left, instead of restoring
// it first. Without a Start, Recover restores it.
func (m *Manager) Adopt() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.adopt = true
}

// adoptable reports whether the journal is of an override to servers.
func (m *Manager) adoptable(servers []string) bool {
	for _, r := range m.records {
		if !slices.Equal(r.Installed, servers) {
			return false
		}
	}
	return m.adopt && len(m.records) > 0
}

func (m *Manager) Start(ctx context.Context, name string, servers []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		if slices.Equal(m.servers, servers) {
			return nil
		}
		return errors.New("system DNS already active with different servers")
	}
	if len(servers) == 0 {
		return errors.New("TUN has no DNS servers")
	}
	if err := m.acquire(); err != nil {
		return err
	}
	adopted := m.adoptable(servers)
	m.adopt = adopted // for the first reconcile
	defer func() { m.adopt = false }()
	if !adopted {
		if err := m.restore(); err != nil {
			m.release()
			return err
		}
	}
	// Check local routing before taking over the resolver; no upstream DNS probe.
	if err := m.checkRoutes(ctx, name, servers); err != nil {
		m.release()
		return err
	}
	steps.Mark(ctx, "DNS lock")
	m.servers = slices.Clone(servers)
	m.ignored = map[string]bool{}
	watchCtx, cancel := context.WithCancel(context.Background())
	events := make(chan struct{}, 1)
	end, err := m.b.watch(watchCtx, events)
	if err == nil {
		err = m.reconcile(ctx)
	}
	if err != nil {
		cancel()
		if end != nil {
			end()
		}
		err = errors.Join(err, m.restore())
		m.release()
		return err
	}
	if adopted {
		m.flushSoon() // the OS has just seen this resolver not answer
	}
	m.cancel, m.watchEnd, m.done = cancel, end, make(chan struct{})
	go func() {
		defer close(m.done)
		timer := time.NewTimer(time.Hour)
		timer.Stop()
		defer timer.Stop()
		var retry <-chan time.Time
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-events:
			case <-retry:
			}
			m.mu.Lock()
			if watchCtx.Err() == nil {
				if err := m.reconcile(watchCtx); err != nil {
					log.Printf("system DNS: network change: %v; retrying", err)
					timer.Reset(2 * time.Second)
					retry = timer.C
				} else {
					timer.Stop()
					retry = nil
				}
			}
			m.mu.Unlock()
		}
	}()
	return nil
}

func (m *Manager) acquire() error {
	if m.unlock != nil {
		return nil
	}
	unlock, err := m.lock(m.dir)
	if err != nil {
		return err
	}
	m.unlock = unlock
	m.journal = nil
	m.records = map[string]record{}
	raw, err := os.ReadFile(filepath.Join(m.dir, "recovery.json"))
	if err == nil {
		err = json.Unmarshal(raw, &m.records)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		m.release()
		return fmt.Errorf("read DNS recovery journal: %w", err)
	}
	if m.records == nil {
		m.records = map[string]record{}
	}
	return nil
}

func (m *Manager) release() {
	if m.unlock != nil {
		m.unlock()
		m.unlock = nil
	}
}

func (m *Manager) stopWatch() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil {
		return
	}
	m.cancel()
	end, done := m.watchEnd, m.done
	m.mu.Unlock()
	end()
	<-done
	m.mu.Lock()
	m.cancel, m.watchEnd, m.done = nil, nil, nil
}

func (m *Manager) Stop() error {
	m.stopWatch()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unlock == nil && len(m.records) == 0 {
		return nil
	}
	if m.unlock == nil {
		if err := m.acquire(); err != nil {
			return err
		}
	}
	if err := m.restore(); err != nil {
		// Keep the machine lock and retained journal so a later Stop/Recover
		// retries the restore instead of forgetting ownership of the override.
		return err
	}
	m.release()
	return nil
}

func matchesInstalled(s service, r record) bool {
	return !s.Disabled && slices.Equal(s.Servers, r.Installed)
}

func matchesOriginal(s service, r record) bool {
	return s.Disabled == r.Disabled && slices.Equal(s.Servers, r.Original)
}

func (m *Manager) reconcile(ctx context.Context) error {
	next := map[string]record{}
	changed := false
	err := m.b.edit(ctx, func(services []service, set func(string, change) error) error {
		pendingNew := false
		for _, s := range services {
			r, owned := m.records[s.ID]
			if m.adopt && !matchesInstalled(s, r) {
				owned = false // edited since the last tunnel, and this is a new one
			}
			if owned && !matchesInstalled(s, r) &&
				!(matchesOriginal(s, r) && (r.Pending || !s.Managed)) {
				// Do not fight another VPN, an administrator, or the user. In particular,
				// a later stop must not restore over their replacement configuration.
				m.ignored[s.ID] = true
				log.Printf("system DNS: service %s changed externally; leaving it alone until TUN reconnects", s.ID)
				continue
			}
			if !s.Managed {
				if owned {
					if err := set(s.ID, revert(r)); err != nil {
						return err
					}
					changed = true
				}
				continue
			}
			if m.ignored[s.ID] {
				continue
			}
			if !owned {
				r = record{Original: slices.Clone(s.Servers), Disabled: s.Disabled, Added: s.Missing, Installed: slices.Clone(m.servers), Pending: true}
				m.records[s.ID] = r
				pendingNew = true
			}
			next[s.ID] = r
		}
		if pendingNew {
			if err := m.save(); err != nil { // durable before preferences can change
				return err
			}
			steps.Mark(ctx, "DNS journal")
		}
		for _, s := range services {
			if !s.Managed || m.ignored[s.ID] {
				continue
			}
			r := next[s.ID]
			if r.Pending || !matchesInstalled(s, r) {
				if err := set(s.ID, change{Servers: r.Installed, Enabled: true}); err != nil {
					return err
				}
				changed = true
			}
			r.Pending = false
			next[s.ID] = r
		}
		return nil
	})
	if err != nil {
		return err // retain recovery records if commit/apply failed
	}
	if len(next) == 0 && len(m.ignored) == 0 {
		log.Printf("system DNS: no enabled physical network services found to override")
	}
	m.records = next
	// Recovery restores a record whether or not it is pending, so a journal that differs
	// only in that is as good, and each write waits for the disk.
	if !sameRecovery(m.journal, next) {
		if err := m.save(); err != nil {
			return err
		}
		steps.Mark(ctx, "DNS journal")
	}
	if changed {
		m.flushSoon()
	}
	return nil
}

func (m *Manager) restore() error {
	if len(m.records) == 0 {
		return nil
	}
	changed := false
	if err := m.b.edit(context.Background(), func(services []service, set func(string, change) error) error {
		for _, s := range services {
			if r, ok := m.records[s.ID]; ok && (matchesInstalled(s, r) || matchesOriginal(s, r)) {
				// Re-apply even when preferences already show Original: a previous
				// restore may have committed but failed to apply to the running OS.
				if err := set(s.ID, revert(r)); err != nil {
					return err
				}
				changed = true
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("restore macOS DNS: %w", err)
	}
	empty := map[string]record{}
	if err := m.saveRecords(empty); err != nil {
		return err
	}
	m.records = empty
	if changed {
		m.flushSoon()
	}
	return nil
}

// sameRecovery reports whether two journals would restore the same thing.
func sameRecovery(a, b map[string]record) bool {
	return a != nil && maps.EqualFunc(a, b, func(x, y record) bool {
		return slices.Equal(x.Original, y.Original) && slices.Equal(x.Installed, y.Installed) &&
			x.Disabled == y.Disabled && x.Added == y.Added
	})
}

func (m *Manager) save() error {
	return m.saveRecords(m.records)
}

func (m *Manager) saveRecords(records map[string]record) error {
	if m.saveHook != nil {
		if err := m.saveHook(records); err != nil {
			return err
		}
	}
	m.journal = nil
	raw, err := json.Marshal(records)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(m.dir, ".dns-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(m.dir, "recovery.json"))
	}
	if err == nil {
		d, e := os.Open(m.dir)
		if e != nil {
			return e
		}
		err = errors.Join(d.Sync(), d.Close())
	}
	if err == nil {
		m.journal = maps.Clone(records)
	}
	return err
}

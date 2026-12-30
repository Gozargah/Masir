package systemdns

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

type fakeBackend struct {
	mu         sync.Mutex
	services   []service
	events     chan<- struct{}
	failSet    string
	failCommit bool
	failApply  bool
	beforeSet  func()
}

func (b *fakeBackend) edit(_ context.Context, fn func([]service, func(string, change) error) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := slices.Clone(b.services)
	err := fn(next, func(id string, c change) error {
		if b.beforeSet != nil {
			b.beforeSet()
		}
		if b.failSet == id {
			return errors.New("set failed")
		}
		for i := range next {
			if next[i].ID != id {
				continue
			}
			if c.Remove {
				next[i].Servers, next[i].Disabled, next[i].Missing = nil, false, true
				return nil
			}
			if next[i].Missing {
				if len(c.Servers) == 0 && c.Enabled {
					return nil
				}
				next[i].Missing = false
			}
			next[i].Servers = slices.Clone(c.Servers)
			next[i].Disabled = !c.Enabled
			return nil
		}
		return errors.New("unknown service")
	})
	if err != nil {
		return err
	}
	if b.failCommit {
		return errors.New("commit failed")
	}
	b.services = next
	if b.failApply {
		return errors.New("apply failed after commit")
	}
	return nil
}
func (b *fakeBackend) watch(ctx context.Context, events chan<- struct{}) (func(), error) {
	b.events = events
	return func() {}, nil
}
func testManager(t *testing.T, b *fakeBackend) *Manager {
	t.Helper()
	m := &Manager{
		b:           b,
		dir:         t.TempDir(),
		checkRoutes: func(context.Context, string, []string) error { return nil },
		lock:        func(dir string) (func(), error) { return lockDirectory(dir, os.Geteuid()) },
		flushCache:  func() {},
	}
	t.Cleanup(func() {
		if err := m.Stop(); err != nil {
			t.Error(err)
		}
	})
	return m
}

var captureDNS = []string{"1.1.1.1"}

func start(t *testing.T, m *Manager) {
	t.Helper()
	if err := m.Start(context.Background(), "utun10", captureDNS); err != nil {
		t.Fatal(err)
	}
}
func TestRestoreAutomaticAndManualIPv6DNS(t *testing.T) {
	manual := []string{"10.0.0.1", "fe80::1%en0"}
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}, {ID: "ethernet", Servers: manual, Managed: true}, {ID: "vpn", Servers: []string{"10.1.1.1"}}}}
	m := testManager(t, b)
	b.beforeSet = func() {
		raw, err := os.ReadFile(filepath.Join(m.dir, "recovery.json"))
		if err != nil || len(raw) == 0 {
			t.Fatal("DNS changed before journal", err)
		}
	}
	start(t, m)
	if !slices.Equal(b.services[0].Servers, captureDNS) || !slices.Equal(b.services[1].Servers, captureDNS) {
		t.Fatal(b.services)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if b.services[0].Servers != nil || !slices.Equal(b.services[1].Servers, manual) || b.services[2].Servers[0] != "10.1.1.1" {
		t.Fatal(b.services)
	}
}
func TestCrashRecoveryDoesNotClobberExternalEdits(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}, {ID: "ethernet", Servers: []string{"8.8.8.8"}, Managed: true}}}
	m := testManager(t, b)
	start(t, m)
	m.cancel()
	m.watchEnd()
	<-m.done
	m.cancel = nil
	m.release()
	b.services[1].Servers = []string{"9.9.9.9"}
	next := testManager(t, b)
	next.dir = m.dir
	if err := next.Recover(); err != nil {
		t.Fatal(err)
	}
	if b.services[0].Servers != nil || b.services[1].Servers[0] != "9.9.9.9" {
		t.Fatal(b.services)
	}
}
func TestPartialApplyRestoresAndLeavesOriginalDNS(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{false: "set", true: "commit"}[commit], func(t *testing.T) {
			b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}, {ID: "ethernet", Managed: true}}}
			m := testManager(t, b)
			if commit {
				b.failCommit = true
			} else {
				b.failSet = "ethernet"
			}
			if err := m.Start(context.Background(), "utun10", captureDNS); err == nil {
				t.Fatal("expected apply failure")
			}
			b.failCommit = false
			b.failSet = ""
			if err := m.Recover(); err != nil {
				t.Fatal(err)
			}
			for _, s := range b.services {
				if s.Servers != nil {
					t.Fatal(b.services)
				}
			}
		})
	}
}
func TestNetworkReconcileNewServiceLocationAndExternalChange(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	start(t, m)
	b.services[0].Managed = false
	b.services = append(b.services, service{ID: "ethernet", Servers: []string{"10.2.2.2"}, Managed: true})
	m.mu.Lock()
	err := m.reconcile(context.Background())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if b.services[0].Servers != nil || !slices.Equal(b.services[1].Servers, captureDNS) {
		t.Fatal(b.services)
	}
	b.services[1].Servers = []string{"9.9.9.9"}
	m.mu.Lock()
	err = m.reconcile(context.Background())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if b.services[1].Servers[0] != "9.9.9.9" {
		t.Fatal("external edit overwritten")
	}
}
func TestRouteFailureDoesNotChangeDNS(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	m.checkRoutes = func(context.Context, string, []string) error { return errors.New("not TUN") }
	if err := m.Start(context.Background(), "utun10", []string{"1.1.1.1"}); err == nil {
		t.Fatal("expected route failure")
	}
	if b.services[0].Servers != nil {
		t.Fatal("DNS changed")
	}
}
func TestMachineWideLock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockDirectory(dir, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if u, err := lockDirectory(dir, os.Geteuid()); err == nil {
		u()
		t.Fatal("second manager acquired lock")
	}
}
func TestRouteInterface(t *testing.T) {
	if got := routeInterface("gateway: 10.10.20.1\n interface: utun10\n flags: <UP>\n"); got != "utun10" {
		t.Fatal(got)
	}
}

func TestNetworkCommitFailureCanRetryWithoutLosingOwnership(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	start(t, m)
	b.services = append(b.services, service{ID: "ethernet", Managed: true})
	b.failCommit = true
	m.mu.Lock()
	err := m.reconcile(context.Background())
	m.mu.Unlock()
	if err == nil {
		t.Fatal("commit failure hidden")
	}
	b.failCommit = false
	m.mu.Lock()
	err = m.reconcile(context.Background())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.services[1].Servers, captureDNS) || m.ignored["ethernet"] {
		t.Fatal("pending override treated as external edit")
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if b.services[1].Servers != nil {
		t.Fatal("original DNS not restored")
	}
}

func TestRecoveryReappliesOriginalAfterCommitSucceededButApplyFailed(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}, failApply: true}
	m := testManager(t, b)
	if err := m.Start(context.Background(), "utun10", captureDNS); err == nil {
		t.Fatal("expected apply failure")
	}
	b.failApply = false
	sets := 0
	b.beforeSet = func() { sets++ }
	if err := m.Recover(); err != nil {
		t.Fatal(err)
	}
	if sets == 0 {
		t.Fatal("recovery failed to reapply committed original preferences")
	}
	if b.services[0].Servers != nil {
		t.Fatal("automatic DNS not restored")
	}
}
func TestNetworkNotificationCapturesNewService(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	start(t, m)
	applied := make(chan struct{})
	var once sync.Once
	b.mu.Lock()
	b.services = append(b.services, service{ID: "ethernet", Managed: true})
	b.beforeSet = func() { once.Do(func() { close(applied) }) }
	b.mu.Unlock()
	b.events <- struct{}{}
	select {
	case <-applied:
	case <-time.After(3 * time.Second):
		t.Fatal("network notification was not reconciled")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !slices.Equal(b.services[1].Servers, captureDNS) {
		t.Fatal("new Ethernet service not captured")
	}
}

func TestDisabledDNSProtocolIsEnabledAndRestored(t *testing.T) {
	b := &fakeBackend{services: []service{
		{ID: "wifi", Servers: []string{"1.1.1.1"}, Managed: true, Disabled: true},
		{ID: "eth", Servers: nil, Managed: true, Disabled: true},
	}}
	m := testManager(t, b)
	start(t, m)
	for _, s := range b.services {
		if s.Disabled || !slices.Equal(s.Servers, captureDNS) {
			t.Fatalf("service %s not enabled with capture DNS: %+v", s.ID, s)
		}
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if !b.services[0].Disabled || !slices.Equal(b.services[0].Servers, []string{"1.1.1.1"}) {
		t.Fatalf("wifi disabled state/servers not restored: %+v", b.services[0])
	}
	if !b.services[1].Disabled || b.services[1].Servers != nil {
		t.Fatalf("eth disabled state/servers not restored: %+v", b.services[1])
	}
}

func TestAddedDNSProtocolIsRemovedOnStop(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true, Missing: true}}}
	m := testManager(t, b)
	start(t, m)
	if b.services[0].Missing || !slices.Equal(b.services[0].Servers, captureDNS) {
		t.Fatalf("DNS protocol not added: %+v", b.services[0])
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if !b.services[0].Missing || b.services[0].Servers != nil {
		t.Fatalf("added DNS protocol not removed: %+v", b.services[0])
	}
}

func TestExternalDisableOfDNSProtocolIsLeftAlone(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	start(t, m)
	b.services[0].Disabled = true
	m.mu.Lock()
	err := m.reconcile(context.Background())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !m.ignored["wifi"] {
		t.Fatal("external disable not detected")
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if !b.services[0].Disabled {
		t.Fatal("external disable overwritten on stop")
	}
}

func TestCacheFlushRunsOnApplyAndRestoreOnlyWhenChanged(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	flushes := 0
	m.flushCache = func() { flushes++ }
	start(t, m)
	m.Settle()
	if flushes != 1 {
		t.Fatalf("flushes after start = %d, want 1", flushes)
	}
	// A no-op reconcile should not flush again.
	m.mu.Lock()
	err := m.reconcile(context.Background())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	m.Settle()
	if flushes != 1 {
		t.Fatalf("flushes after no-op reconcile = %d, want 1", flushes)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	m.Settle()
	if flushes != 2 {
		t.Fatalf("flushes after stop = %d, want 2", flushes)
	}
}

// recovery.json must describe the override whenever the OS has it, though a start writes
// it only once: that is all a crashed daemon's successor has.
func TestStartWritesTheJournalOnceAndItRestores(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Servers: []string{"8.8.8.8"}, Managed: true}}}
	m := testManager(t, b)
	saves := 0
	m.saveHook = func(map[string]record) error { saves++; return nil }
	start(t, m)
	if saves != 1 {
		t.Fatalf("journal writes during start = %d, want 1", saves)
	}
	reconcile := func(want int) {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		if err := m.reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		if saves != want {
			t.Fatalf("journal writes = %d, want %d", saves, want)
		}
	}
	reconcile(1) // nothing changed
	b.services = append(b.services, service{ID: "ethernet", Managed: true})
	reconcile(2) // a new service
	b.services[1].Servers = []string{"9.9.9.9"}
	reconcile(3) // no longer ours: a crash must not restore it

	// Crash: the lock goes with the process, the journal stays.
	m.cancel()
	m.watchEnd()
	<-m.done
	m.cancel = nil
	m.release()
	next := testManager(t, b)
	next.dir = m.dir
	if err := next.Recover(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.services[0].Servers, []string{"8.8.8.8"}) || !slices.Equal(b.services[1].Servers, []string{"9.9.9.9"}) {
		t.Fatalf("after recovery: %+v", b.services)
	}
}

func TestStopDoesNotWaitForTheCacheFlush(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	began, release := make(chan struct{}, 9), make(chan struct{})
	flushes := 0
	m.flushCache = func() { began <- struct{}{}; <-release; flushes++ }
	start(t, m)
	<-began
	// However often the resolver changes meanwhile, one flush follows the last change.
	for range 3 {
		if err := m.Stop(); err != nil {
			t.Fatal(err)
		}
		start(t, m)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	close(release)
	m.Settle()
	if flushes != 2 {
		t.Fatalf("flushes after settling = %d, want the running one and one more", flushes)
	}
}

func TestPhysicalInterfaceClassification(t *testing.T) {
	cases := []struct {
		types []string
		want  bool
	}{
		{[]string{"IEEE80211"}, true},
		{[]string{"Ethernet"}, true},
		{[]string{"Bridge"}, true},
		{[]string{"WWAN"}, true},
		{[]string{"Bluetooth"}, true},
		{[]string{"FireWire"}, true},
		{[]string{"Bond"}, true},
		{[]string{"VLAN"}, true},
		{[]string{"Modem"}, true},
		{[]string{"Serial"}, true},
		{[]string{"PPP", "Ethernet"}, true},
		{[]string{"PPP", "IEEE80211"}, true},
		{[]string{"PPP", "Modem"}, true},
		{[]string{"PPP", "L2TP", "IPv4"}, false},
		{[]string{"PPP", "PPTP", "IPv4"}, false},
		{[]string{"PPP"}, false},
		{[]string{"VPN"}, false},
		{[]string{"IPSec"}, false},
		{[]string{"L2TP"}, false},
		{[]string{"6to4"}, false},
		{[]string{"IPv4"}, false},
		{nil, false},
	}
	for _, tc := range cases {
		if got := isPhysicalInterfaceTypes(tc.types...); got != tc.want {
			t.Errorf("isPhysicalInterfaceTypes(%q) = %v, want %v", tc.types, got, tc.want)
		}
	}
}

func TestFailedStopAfterRestoreCommitKeepsJournalAndRetries(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	start(t, m)
	m.mu.Lock()
	m.saveHook = func(records map[string]record) error {
		if len(records) == 0 {
			return errors.New("journal write failed")
		}
		return nil
	}
	m.mu.Unlock()
	if err := m.Stop(); err == nil {
		t.Fatal("expected journal save failure")
	}
	// The OS preferences were restored before clearing the journal failed.
	if b.services[0].Servers != nil {
		t.Fatalf("DNS override was not reverted: %v", b.services[0].Servers)
	}
	m.mu.Lock()
	if m.unlock == nil || len(m.records) == 0 {
		m.mu.Unlock()
		t.Fatalf("retry state lost: unlock=%v records=%d", m.unlock != nil, len(m.records))
	}
	m.saveHook = nil
	m.mu.Unlock()
	raw, err := os.ReadFile(filepath.Join(m.dir, "recovery.json"))
	if err != nil || string(raw) == "{}" || len(raw) == 0 {
		t.Fatalf("recovery journal cleared despite save failure: %q, %v", raw, err)
	}
	// Start (used by Core.Apply's recovery path for the still-running profile)
	// retries the retained restore and reinstalls DNS.
	if err := m.Start(context.Background(), "utun10", captureDNS); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.services[0].Servers, captureDNS) {
		t.Fatalf("DNS not reapplied after failed stop: %v", b.services[0].Servers)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if b.services[0].Servers != nil {
		t.Fatalf("original DNS not restored: %v", b.services[0].Servers)
	}
	raw, err = os.ReadFile(filepath.Join(m.dir, "recovery.json"))
	if err != nil || string(raw) != "{}" {
		t.Fatalf("recovery journal = %q, %v; want cleared", raw, err)
	}
}

func TestFailedStopRetainsRecoveryAndRetries(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Managed: true}}}
	m := testManager(t, b)
	start(t, m)
	b.failCommit = true
	if err := m.Stop(); err == nil {
		t.Fatal("expected restore failure")
	}
	raw, err := os.ReadFile(filepath.Join(m.dir, "recovery.json"))
	if err != nil || string(raw) == "{}" {
		t.Fatalf("recovery journal was cleared after failed stop: %q, %v", raw, err)
	}
	if !slices.Equal(b.services[0].Servers, captureDNS) {
		t.Fatalf("DNS override unexpectedly changed: %v", b.services[0].Servers)
	}
	// Also cover a released lock with a retained in-memory/journal record.
	m.mu.Lock()
	m.release()
	m.mu.Unlock()
	b.failCommit = false
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if b.services[0].Servers != nil {
		t.Fatalf("original DNS not restored on retry: %v", b.services[0].Servers)
	}
	raw, err = os.ReadFile(filepath.Join(m.dir, "recovery.json"))
	if err != nil || string(raw) != "{}" {
		t.Fatalf("recovery journal = %q, %v; want cleared", raw, err)
	}
}

func TestTheNextDaemonAdoptsWhatThePreviousLeft(t *testing.T) {
	manual := []string{"8.8.8.8"}
	left := func(t *testing.T) (*fakeBackend, *Manager) {
		b := &fakeBackend{services: []service{{ID: "wifi", Servers: manual, Managed: true}}}
		m := testManager(t, b)
		start(t, m)
		m.Leave()
		if err := m.Stop(); err != nil { // the daemon's own cleanup follows
			t.Fatal(err)
		}
		if !slices.Equal(b.services[0].Servers, captureDNS) {
			t.Fatal("leaving gave the resolver back", b.services)
		}
		next := testManager(t, b)
		next.dir = m.dir
		return b, next
	}
	t.Run("adopt", func(t *testing.T) {
		b, next := left(t)
		b.beforeSet = func() {
			if !slices.Equal(b.services[0].Servers, captureDNS) {
				t.Error("the network's resolver came back in between")
			}
		}
		next.Adopt()
		start(t, next)
		b.beforeSet = nil
		if err := next.Stop(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(b.services[0].Servers, manual) {
			t.Fatal("the original resolver is lost", b.services)
		}
	})
	t.Run("no tunnel comes", func(t *testing.T) {
		b, next := left(t)
		next.Adopt()
		if err := next.Recover(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(b.services[0].Servers, manual) {
			t.Fatal(b.services)
		}
	})
	t.Run("other resolver", func(t *testing.T) {
		b, next := left(t)
		next.Adopt()
		if err := next.Start(context.Background(), "utun10", []string{"9.9.9.9"}); err != nil {
			t.Fatal(err)
		}
		if err := next.Stop(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(b.services[0].Servers, manual) {
			t.Fatal("the original resolver is lost", b.services)
		}
	})
}

func TestAdoptingTakesOverAServiceEditedInBetween(t *testing.T) {
	b := &fakeBackend{services: []service{{ID: "wifi", Servers: []string{"8.8.8.8"}, Managed: true}, {ID: "ethernet", Managed: true}}}
	m := testManager(t, b)
	start(t, m)
	m.Leave()
	edited := []string{"9.9.9.9"}
	b.services[0].Servers = edited
	next := testManager(t, b)
	next.dir = m.dir
	next.Adopt()
	start(t, next)
	if !slices.Equal(b.services[0].Servers, captureDNS) || !slices.Equal(b.services[1].Servers, captureDNS) {
		t.Fatal("the new tunnel leaves a service out", b.services)
	}
	if err := next.Stop(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.services[0].Servers, edited) || b.services[1].Servers != nil {
		t.Fatal("the edit is lost", b.services)
	}
}

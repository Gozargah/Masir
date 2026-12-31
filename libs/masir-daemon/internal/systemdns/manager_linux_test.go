//go:build linux

package systemdns

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type fakeResolvectl struct {
	mu      sync.Mutex
	calls   []string
	links   map[string]string // action -> "Link N (name): value"
	outputs map[string]string
	errs    map[string]error
	blocked bool // the firewall table exists
}

func (f *fakeResolvectl) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := name + " " + strings.Join(args, " ")
	if name == "id" {
		return []byte("193\n"), nil
	}
	if name == "nft" {
		return f.nft(key)
	}
	f.calls = append(f.calls, key)
	if err := f.errs[key]; err != nil {
		return nil, err
	}
	if len(args) == 1 {
		if out, ok := f.links[args[0]]; ok {
			return []byte(out), nil
		}
	}
	return []byte(f.outputs[key]), nil
}

func (f *fakeResolvectl) nft(key string) ([]byte, error) {
	if err := f.errs[key]; err != nil {
		return nil, err
	}
	switch key {
	case "nft list table inet masir_dns":
		if !f.blocked {
			return []byte("Error: No such file or directory"), errors.New("exit status 1")
		}
	case "nft delete table inet masir_dns":
		f.blocked = false
	case "nft " + firewallRules("127.0.2.2", "meta skuid 193 accept"):
		f.blocked = true
	default:
		return nil, errors.New("unexpected " + key)
	}
	return nil, nil
}

func (f *fakeResolvectl) setErr(key string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errs == nil {
		f.errs = map[string]error{}
	}
	if err == nil {
		delete(f.errs, key)
	} else {
		f.errs[key] = err
	}
}

func (f *fakeResolvectl) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func waitCalls(t *testing.T, f *fakeResolvectl, want string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, c := range f.calls {
			if c == want {
				f.mu.Unlock()
				return
			}
		}
		f.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q; calls=%q", want, f.take())
}

func TestManagerDemotesMasirLinkWhenTailscaleIsPrimary(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "tailscale0" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{links: map[string]string{
		"default-route": "Link 5 (tailscale0): yes\n",
		"domain":        "Link 5 (tailscale0): ~.\n",
	}}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"resolvectl dns utun10 127.0.2.2",
		"resolvectl default-route",
		"resolvectl default-route utun10 no",
		"resolvectl domain utun10 ",
	}
	if got := f.take(); !slices.Equal(got, want) {
		t.Fatalf("start calls = %q, want %q", got, want)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if got := f.take(); !slices.Equal(got, []string{"resolvectl revert utun10"}) {
		t.Fatalf("stop calls = %q", got)
	}
}

func TestManagerKeepsMasirDefaultWhenTailscaleIsSplit(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "tailscale0" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{links: map[string]string{
		"default-route": "Link 5 (tailscale0): no\n",
		"domain":        "Link 5 (tailscale0): tailfc1d37.ts.net ts.net\n",
	}}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"resolvectl dns utun10 127.0.2.2",
		"resolvectl default-route",
		"resolvectl domain",
		"resolvectl domain utun10 ~.",
		"resolvectl default-route utun10 yes",
	}
	if got := f.take(); !slices.Equal(got, want) {
		t.Fatalf("start calls = %q, want %q", got, want)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestResolvectlLinksParsing(t *testing.T) {
	f := &fakeResolvectl{links: map[string]string{
		"dns": "Global:\nLink 2 (eth0): 192.168.5.2\nLink 4 (masir0): 127.0.2.2\n",
	}}
	m := &Manager{run: f.run}
	got, err := m.resolvectlLinks(context.Background(), "dns")
	if err != nil {
		t.Fatal(err)
	}
	if got["eth0"] != "192.168.5.2" || got["masir0"] != "127.0.2.2" {
		t.Fatalf("parsed = %v", got)
	}
}

func TestManagerRejectsEmptyInterfaceName(t *testing.T) {
	m := &Manager{run: (&fakeResolvectl{}).run}
	if err := m.Start(context.Background(), "", []string{"127.0.2.2"}); err == nil {
		t.Fatal("empty TUN interface name accepted")
	}
	if err := CheckTunRoute(context.Background(), "", "10.10.20.2"); err == nil {
		t.Fatal("CheckTunRoute accepted an empty interface name")
	}
}

func TestManagerStartRollbackRetainsFailedRevert(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "tailscale0" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{
		errs: map[string]error{
			"resolvectl default-route": errors.New("resolvectl failed"),
			"resolvectl revert utun10": errors.New("revert failed"),
		},
	}
	m := &Manager{run: f.run}
	err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"})
	if err == nil || !strings.Contains(err.Error(), "resolvectl failed") || !strings.Contains(err.Error(), "revert failed") {
		t.Fatalf("Start error = %v, want both startup and revert failures", err)
	}
	if !m.active || m.iface != "utun10" {
		t.Fatalf("active=%v iface=%q, want dirty link retained", m.active, m.iface)
	}
	f.take()
	f.setErr("resolvectl revert utun10", nil)
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop retry: %v", err)
	}
	if m.active || m.iface != "" {
		t.Fatalf("active=%v iface=%q, want cleared after retry", m.active, m.iface)
	}
	if got := f.take(); !slices.Equal(got, []string{"resolvectl revert utun10"}) {
		t.Fatalf("stop retry calls = %q", got)
	}
}

func TestManagerStartRollbackClearsStateWhenRevertSucceeds(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "tailscale0" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{errs: map[string]error{"resolvectl default-route": errors.New("resolvectl failed")}}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err == nil {
		t.Fatal("expected startup error")
	}
	if m.active || m.iface != "" {
		t.Fatalf("active=%v iface=%q, want cleared after successful revert", m.active, m.iface)
	}
}

func TestManagerRecoversStaleLoopbackLink(t *testing.T) {
	f := &fakeResolvectl{outputs: map[string]string{
		"resolvectl dns": "Global:\nLink 2 (eth0): 192.168.5.2\nLink 4 (masir0): 127.0.2.2\n",
	}}
	m := &Manager{run: f.run}
	if err := m.Recover(); err != nil {
		t.Fatal(err)
	}
	if got := f.take(); !slices.Equal(got, []string{"resolvectl dns", "resolvectl revert masir0"}) {
		t.Fatalf("recover calls = %q", got)
	}
}

func TestManagerStartAfterFailedStopRestartsWatcher(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "tailscale0" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{
		links: map[string]string{
			"default-route": "Link 5 (tailscale0): yes\n",
			"domain":        "Link 5 (tailscale0): ~.\n",
		},
	}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	f.take()
	f.setErr("resolvectl revert utun10", errors.New("busy"))
	if err := m.Stop(); err == nil {
		t.Fatal("expected failed Stop")
	}
	if !m.active || m.iface != "utun10" || m.cancel != nil {
		t.Fatalf("after failed Stop: active=%v iface=%q cancel=%v", m.active, m.iface, m.cancel != nil)
	}
	f.take()
	f.setErr("resolvectl revert utun10", nil)
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatalf("recovery Start: %v", err)
	}
	if m.cancel == nil {
		t.Fatal("recovery Start did not restart watcher")
	}
	want := []string{
		"resolvectl dns utun10 127.0.2.2",
		"resolvectl default-route",
		"resolvectl default-route utun10 no",
		"resolvectl domain utun10 ",
	}
	if got := f.take(); !slices.Equal(got, want) {
		t.Fatalf("recovery calls = %q, want %q", got, want)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestManagerWatcherRetriesPartialModeAfterPrimaryChangesBack(t *testing.T) {
	oldIface := tailscaleInterface
	oldInterval := watchInterval
	tailscaleInterface = func() string { return "tailscale0" }
	watchInterval = 10 * time.Millisecond
	defer func() {
		tailscaleInterface = oldIface
		watchInterval = oldInterval
	}()

	f := &fakeResolvectl{links: map[string]string{
		"default-route": "Link 5 (tailscale0): yes\n",
		"domain":        "Link 5 (tailscale0): ~.\n",
	}}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	f.take()

	// Tailscale leaves primary mode, but enabling Masir's default route fails
	// after the catch-all domain was installed.
	f.mu.Lock()
	f.links["default-route"] = "Link 5 (tailscale0): no\n"
	f.links["domain"] = "Link 5 (tailscale0): tailfc1d37.ts.net\n"
	f.mu.Unlock()
	f.setErr("resolvectl default-route utun10 yes", errors.New("failed"))
	waitCalls(t, f, "resolvectl domain utun10 ~.")

	// Tailscale returns to primary before the next successful update. The
	// watcher must still reapply primary mode rather than trust its cached
	// primary value.
	f.mu.Lock()
	f.links["default-route"] = "Link 5 (tailscale0): yes\n"
	f.links["domain"] = "Link 5 (tailscale0): ~.\n"
	f.mu.Unlock()
	f.setErr("resolvectl default-route utun10 yes", nil)
	f.setErr("resolvectl default-route utun10 no", nil)
	waitCalls(t, f, "resolvectl default-route utun10 no")
	waitCalls(t, f, "resolvectl domain utun10 ")
}

func TestLookupsOutsideTheTunnelAreBlockedWhileItRuns(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{}
	m := &Manager{run: f.run}
	start := func() {
		t.Helper()
		if err := m.Start(context.Background(), "masir-none", []string{"127.0.2.2"}); err != nil {
			t.Fatal(err)
		}
	}
	start()
	if !f.blocked {
		t.Fatal("lookups can leave the tunnel")
	}
	// A rule left behind would break DNS while masir is off, so Stop has to try again.
	const remove = "nft delete table inet masir_dns"
	f.setErr(remove, errors.New("busy"))
	if err := m.Stop(); err == nil {
		t.Fatal("Stop hid that the rule is still there")
	}
	f.setErr(remove, nil)
	if err := m.Stop(); err != nil || f.blocked {
		t.Fatalf("Stop = %v, blocked = %v", err, f.blocked)
	}

	f.blocked = true // left by a crash
	f.links = map[string]string{"dns": "Link 4 (masir0): 127.0.2.2\n"}
	f.setErr(remove, errors.New("busy"))
	f.take()
	if err := (&Manager{run: f.run}).Recover(); err == nil {
		t.Fatal("Recover hid that the rule is still there")
	}
	if got := f.take(); !slices.Contains(got, "resolvectl revert masir0") {
		t.Fatalf("Recover left the link alone: %q", got)
	}
	f.setErr(remove, nil)
	f.links = nil
	if err := (&Manager{run: f.run}).Recover(); err != nil || f.blocked {
		t.Fatalf("Recover = %v, blocked = %v", err, f.blocked)
	}

	f.setErr("nft "+firewallRules("127.0.2.2", "meta skuid 193 accept"), errors.New("nft is not installed"))
	start()
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
}

// The resolver closes after Stop, so a rule that stayed would end every lookup.
func TestStopRemovesTheRuleWhenNftCantListIt(t *testing.T) {
	const list, remove = "nft list table inet masir_dns", "nft delete table inet masir_dns"
	f := &fakeResolvectl{}
	m := &Manager{run: f.run}
	start := func() {
		t.Helper()
		if err := m.Start(context.Background(), "masir-none", []string{"127.0.2.2"}); err != nil || !f.blocked {
			t.Fatalf("start: %v, rule %v", err, f.blocked)
		}
	}
	start()
	f.setErr(list, errors.New("exit status 1"))
	if err := m.Stop(); err != nil || f.blocked {
		t.Fatalf("Stop = %v, rule %v", err, f.blocked)
	}

	// Somebody uninstalled nft meanwhile. That can't keep masir on.
	start()
	missing := &exec.Error{Name: "nft", Err: exec.ErrNotFound}
	f.setErr(list, missing)
	f.setErr(remove, missing)
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop without nft = %v", err)
	}
}

// withoutResolved is a system where resolvectl fails and programs ask nameserver.
func withoutResolved(t *testing.T, nameserver string) (*Manager, *fakeResolvectl) {
	t.Helper()
	oldConf, oldInterval := resolvConf, watchInterval
	t.Cleanup(func() { resolvConf, watchInterval = oldConf, oldInterval })
	resolvConf = filepath.Join(t.TempDir(), "resolv.conf")
	watchInterval = 5 * time.Millisecond
	if err := os.WriteFile(resolvConf, []byte("# comment\nnameserver "+nameserver+"\noptions edns0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeResolvectl{}
	f.setErr("resolvectl dns utun10 127.0.2.2", errors.New("exit status 1"))
	f.setErr("resolvectl dns", errors.New("exit status 1"))
	return &Manager{run: f.run}, f
}

func (f *fakeResolvectl) table(set ...bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(set) > 0 {
		f.blocked = set[0]
	}
	return f.blocked
}

func TestManagerWithoutSystemdResolvedUsesTheFirewallRule(t *testing.T) {
	m, f := withoutResolved(t, "192.168.1.1")
	start := func() error { return m.Start(context.Background(), "utun10", []string{"127.0.2.2"}) }

	// systemd-resolved answers, so it is this link that failed.
	f.setErr("resolvectl dns", nil)
	if err := start(); err == nil || m.active {
		t.Fatalf("err = %v, active = %v", err, m.active)
	}
	f.setErr("resolvectl dns", errors.New("exit status 1"))
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if !f.table() {
		t.Fatal("no firewall rule")
	}

	// A firewall reload removes the table; the watcher puts it back.
	f.table(false)
	for deadline := time.Now().Add(2 * time.Second); !f.table(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the removed firewall rule did not come back")
		}
	}

	// Not knowing whether the table is gone keeps the manager responsible for it.
	const remove = "nft delete table inet masir_dns"
	f.setErr(remove, errors.New("netlink failed"))
	if err := m.Stop(); err == nil || !m.active {
		t.Fatalf("err = %v, active = %v", err, m.active)
	}
	f.setErr(remove, nil)
	f.take()
	if err := m.Stop(); err != nil || m.active {
		t.Fatalf("err = %v, active = %v", err, m.active)
	}
	if calls := f.take(); f.table() || slices.Contains(calls, "resolvectl revert utun10") {
		t.Fatalf("rule still there = %v, stop calls = %q", f.table(), calls)
	}
}

// With systemd-resolved too: it would ask the network's resolver about names under the
// network's search domain.
func TestARemovedFirewallRuleComesBackBesideSystemdResolved(t *testing.T) {
	oldTailscale, oldInterval := tailscaleInterface, watchInterval
	defer func() { tailscaleInterface, watchInterval = oldTailscale, oldInterval }()
	tailscaleInterface = func() string { return "" }
	watchInterval = 5 * time.Millisecond

	f := &fakeResolvectl{}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "masir-none", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	f.table(false)
	for deadline := time.Now().Add(2 * time.Second); !f.table(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the removed firewall rule did not come back")
		}
	}
	if err := m.Stop(); err != nil || f.table() {
		t.Fatalf("Stop = %v, rule still there = %v", err, f.table())
	}
}

func TestOnlyResolvedStub(t *testing.T) {
	withoutResolved(t, "127.0.0.53\nnameserver 192.168.1.1")
	if onlyResolvedStub() {
		t.Error("a second name server can still answer")
	}
	if err := os.Remove(resolvConf); err != nil {
		t.Fatal(err)
	}
	if onlyResolvedStub() {
		t.Error("a missing file is not systemd-resolved's")
	}
	if err := os.Symlink("../run/systemd/resolve/stub-resolv.conf", resolvConf); err != nil {
		t.Fatal(err)
	}
	if !onlyResolvedStub() {
		t.Error("a dangling link to systemd-resolved's file was missed")
	}
}

func TestManagerWithoutSystemdResolvedRefusesWhatWouldNotWork(t *testing.T) {
	rule := "nft " + firewallRules("127.0.2.2", "meta skuid 193 accept")
	for _, tc := range []struct {
		name, nameserver, want string
		nftErr                 error
	}{
		{"stopped stub", "127.0.0.53", "still points to it", nil},
		{"no nft", "192.168.1.1", "needs systemd-resolved or nftables", exec.ErrNotFound},
		{"rule refused", "192.168.1.1", "set up the DNS firewall rule", errors.New("exit status 1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, f := withoutResolved(t, tc.nameserver)
			f.setErr(rule, tc.nftErr)
			err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"})
			if err == nil || !strings.Contains(err.Error(), tc.want) || m.active || f.table() {
				t.Fatalf("err = %v, active = %v, rule = %v", err, m.active, f.table())
			}
		})
	}
}

func TestLookupsStayBlockedForTheNextDaemon(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "masir-none", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	m.Leave()
	if err := m.Stop(); err != nil { // the daemon's own cleanup follows
		t.Fatal(err)
	}
	if !f.table() {
		t.Fatal("lookups can leave between the two daemons")
	}
	next := &Manager{run: f.run}
	next.Adopt()
	if !f.table() {
		t.Fatal("adopting removed the rule")
	}
	if err := next.Recover(); err != nil || f.table() {
		t.Fatal("without a tunnel the rule stays and names don't resolve", err)
	}
}

func TestRestoringNeverUndoesAnotherDaemonsDNS(t *testing.T) {
	oldTailscale, oldWait := tailscaleInterface, lockWait
	defer func() { tailscaleInterface, lockWait = oldTailscale, oldWait }()
	tailscaleInterface = func() string { return "" }
	lockWait = 50 * time.Millisecond

	dir, f := t.TempDir(), &fakeResolvectl{}
	if err := os.Chmod(dir, 0o755); err != nil { // the umask may leave it to the group
		t.Fatal(err)
	}
	manager := func() *Manager {
		return &Manager{run: f.run, lock: func() (func(), error) { return lockFile(dir, "dns.lock", os.Getuid(), 0o755) }}
	}
	daemon, hold := manager(), manager()
	start := func() error { return daemon.Start(context.Background(), "masir-none", []string{"127.0.2.2"}) }

	if err := start(); err != nil {
		t.Fatal(err)
	}
	// It may not serve yet, so nobody can ask it whether its tunnel runs.
	if err := hold.Recover(); !errors.Is(err, ErrInUse) || !f.table() {
		t.Fatalf("Recover = %v, rule there: %v", err, f.table())
	}
	daemon.Leave() // for the next daemon, and for whoever restores if none comes
	if err := hold.Recover(); err != nil || f.table() {
		t.Fatalf("Recover = %v, rule there: %v", err, f.table())
	}

	// A daemon that starts meanwhile waits, and then sets everything up itself.
	lockWait = 5 * time.Second
	unlock, err := hold.lock()
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, unlock)
	if err := start(); err != nil || !f.table() {
		t.Fatalf("Start = %v, rule there: %v", err, f.table())
	}
	if err := daemon.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := hold.Recover(); err != nil {
		t.Fatal("Stop keeps the lock", err)
	}

	// The daemon reserves the DNS before it sets up routes, which can fail.
	lockWait = 50 * time.Millisecond
	if err := daemon.Reserve(); err != nil {
		t.Fatal(err)
	}
	if err := hold.Reserve(); !errors.Is(err, ErrInUse) {
		t.Fatalf("reserved twice: %v", err)
	}
	if err := errors.Join(daemon.Stop(), hold.Recover()); err != nil {
		t.Fatal("Stop keeps a reservation", err)
	}
}

func TestRestoringEndsInTimeHoweverManyLinksThereAre(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Manager{run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "nft" {
				return nil, exec.ErrNotFound
			}
			if args[0] == "dns" {
				var out strings.Builder
				for i := range 20 {
					fmt.Fprintf(&out, "Link %d (masir%d): 127.0.2.2\n", i, i)
				}
				return []byte(out.String()), nil
			}
			<-ctx.Done() // hangs
			return nil, ctx.Err()
		}}
		began := time.Now()
		if err := m.Recover(); err == nil {
			t.Fatal("hid that the links weren't reverted")
		}
		if took := time.Since(began); took > 4*commandTimeout {
			t.Fatalf("took %s", took)
		}
	})
}

// Only root can list the firewall's tables, so the note tells everybody else that the rule
// may be there. It has to outlive the daemon exactly when the rule does.
func TestTheNoteFollowsTheFirewallRule(t *testing.T) {
	f := &fakeResolvectl{links: map[string]string{"dns": ""}}
	noted := false
	daemon := func() *Manager {
		return &Manager{run: f.run, note: func(there bool) {
			if there && f.blocked {
				t.Error("noted after the rule was there")
			}
			noted = there
		}}
	}
	m := daemon()
	begin := func() {
		t.Helper()
		if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil || !noted || !f.blocked {
			t.Fatalf("start: %v, note %v, rule %v", err, noted, f.blocked)
		}
	}
	begin()
	if err := m.Stop(); err != nil || noted {
		t.Fatalf("stop: %v, note %v", err, noted)
	}
	begin()
	m.Leave() // what is left is the same as after a kill
	if !noted {
		t.Fatal("the note went without the rule")
	}
	list := "nft list table " + firewallTable
	f.setErr(list, exec.ErrNotFound)
	if err := daemon().Recover(); err != nil || !noted {
		t.Fatalf("without nft nobody knows whether the rule is gone: %v, note %v", err, noted)
	}
	f.setErr(list, nil)
	if err := daemon().Recover(); err != nil || noted || f.blocked {
		t.Fatalf("recover: %v, note %v, rule %v", err, noted, f.blocked)
	}
	f.setErr("nft "+firewallRules("127.0.2.2", "meta skuid 193 accept"), errors.New("refused"))
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil || noted {
		t.Fatalf("without the rule: %v, note %v", err, noted)
	}
	_ = m.Stop()
}

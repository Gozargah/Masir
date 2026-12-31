//go:build linux

package systemdns

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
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
	tables  map[string]string // the firewall's tables of Masir's, with their rules
	loads   []string          // the tables of each nft transaction that adds rules
	lacks   []string          // what the kernel doesn't support, as it is in the rules
}

// These are the keys in errs for what the daemon asks nft for.
const (
	nftList   = "nft list tables"
	nftAdd    = "nft add"
	nftRemove = "nft remove"
)

func (f *fakeResolvectl) run(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := name + " " + strings.Join(args, " ")
	if name == "id" {
		return []byte("193\n"), nil
	}
	if name == "nft" {
		return f.nft(stdin, key)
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

// nft runs a transaction on a copy of the tables, so that a refused one changes nothing.
func (f *fakeResolvectl) nft(stdin, key string) ([]byte, error) {
	if key == nftList {
		out := "table ip filter\ntable bridge masir_dns\n"
		for _, name := range slices.Sorted(maps.Keys(f.tables)) {
			out += "table " + name + "\n"
		}
		return []byte(out), f.errs[nftList]
	}
	if key != "nft -f -" {
		return nil, errors.New("unexpected " + key)
	}
	tables := maps.Clone(f.tables)
	if tables == nil {
		tables = map[string]string{}
	}
	var added []string
	for rest := stdin; rest != ""; {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		if name, ok := strings.CutPrefix(line, "add table "); ok {
			tables[name] += ""
		} else if name, ok := strings.CutPrefix(line, "delete table "); ok {
			if _, there := tables[name]; !there {
				return []byte("Error: No such file or directory\n"), errors.New("exit status 1")
			}
			delete(tables, name)
		} else if name, ok := strings.CutPrefix(line, "table "); ok {
			name = strings.TrimSuffix(name, " {")
			var body string
			body, rest, _ = strings.Cut(rest, "\n}")
			rest = strings.TrimPrefix(rest, "\n")
			tables[name] = body
			added = append(added, name)
		} else {
			return nil, fmt.Errorf("unexpected line %q", line)
		}
	}
	kind := nftRemove
	if len(added) > 0 {
		kind = nftAdd
		load := strings.Join(added, "+")
		if strings.Contains(stdin, " reject\n") {
			load += " reject"
		} else {
			load += " drop"
		}
		f.loads = append(f.loads, load)
	}
	if err := f.errs[kind]; err != nil {
		return nil, err
	}
	for _, lack := range f.lacks {
		if strings.Contains(stdin, lack) {
			return []byte("/dev/stdin:1:1-24: Error: Could not process rule: Operation not supported\n" +
				"add table inet masir_dns\n^^^^^^^^^^^^^^^^^^^^^^^^\n" +
				strings.Repeat("/dev/stdin:3:7-20: Error: Could not process rule: No such file or directory\n", 9)), errors.New("exit status 1")
		}
	}
	f.tables = tables
	return nil, nil
}

func (f *fakeResolvectl) takeLoads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	loads := f.loads
	f.loads = nil
	return loads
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
	withIPv6(t, false)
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
	if !f.table() {
		t.Fatal("lookups can leave the tunnel")
	}
	// A rule left behind would break DNS while masir is off, so Stop has to try again.
	f.setErr(nftRemove, errors.New("busy"))
	if err := m.Stop(); err == nil {
		t.Fatal("Stop hid that the rule is still there")
	}
	f.setErr(nftRemove, nil)
	if err := m.Stop(); err != nil || f.table() {
		t.Fatalf("Stop = %v, blocked = %v", err, f.table())
	}

	f.table(true) // left by a crash
	f.links = map[string]string{"dns": "Link 4 (masir0): 127.0.2.2\n"}
	f.setErr(nftRemove, errors.New("busy"))
	f.take()
	if err := (&Manager{run: f.run}).Recover(); err == nil {
		t.Fatal("Recover hid that the rule is still there")
	}
	if got := f.take(); !slices.Contains(got, "resolvectl revert masir0") {
		t.Fatalf("Recover left the link alone: %q", got)
	}
	f.setErr(nftRemove, nil)
	f.links = nil
	if err := (&Manager{run: f.run}).Recover(); err != nil || f.table() {
		t.Fatalf("Recover = %v, blocked = %v", err, f.table())
	}

	f.setErr(nftAdd, errors.New("nft is not installed"))
	start()
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
}

// The resolver closes after Stop, so a rule that stayed would end every lookup.
func TestStopRemovesTheRuleWhenNftCantListIt(t *testing.T) {
	f := &fakeResolvectl{}
	m := &Manager{run: f.run}
	start := func() {
		t.Helper()
		if err := m.Start(context.Background(), "masir-none", []string{"127.0.2.2"}); err != nil || !f.table() {
			t.Fatalf("start: %v, rule %v", err, f.table())
		}
	}
	start()
	f.setErr(nftList, errors.New("exit status 1"))
	if err := m.Stop(); err != nil || f.table() {
		t.Fatalf("Stop = %v, rule %v", err, f.table())
	}

	// Somebody uninstalled nft meanwhile. That can't keep masir on.
	start()
	missing := &exec.Error{Name: "nft", Err: exec.ErrNotFound}
	f.setErr(nftList, missing)
	f.setErr(nftRemove, missing)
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

// table reports whether the firewall rule is there, after adding or removing it if asked to.
func (f *fakeResolvectl) table(set ...bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(set) > 0 {
		f.tables = nil
		if set[0] {
			f.tables = map[string]string{"inet masir_dns": ""}
		}
	}
	return len(f.tables) > 0
}

func withIPv6(t *testing.T, there bool) {
	t.Helper()
	old := ipv6Setting
	t.Cleanup(func() { ipv6Setting = old })
	ipv6Setting = filepath.Join(t.TempDir(), "disable_ipv6")
	if there { // turned off for new interfaces, which doesn't keep others from having it
		if err := os.WriteFile(ipv6Setting, []byte("1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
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
	f.setErr(nftRemove, errors.New("netlink failed"))
	if err := m.Stop(); err == nil || !m.active {
		t.Fatalf("err = %v, active = %v", err, m.active)
	}
	f.setErr(nftRemove, nil)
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
			f.setErr(nftAdd, tc.nftErr)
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
		m := &Manager{run: func(ctx context.Context, _, name string, args ...string) ([]byte, error) {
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
	withIPv6(t, false)
	f := &fakeResolvectl{links: map[string]string{"dns": ""}}
	noted := false
	daemon := func() *Manager {
		return &Manager{run: f.run, note: func(there bool) {
			if there && f.table() {
				t.Error("noted after the rule was there")
			}
			noted = there
		}}
	}
	m := daemon()
	begin := func() {
		t.Helper()
		if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil || !noted || !f.table() {
			t.Fatalf("start: %v, note %v, rule %v", err, noted, f.table())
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
	f.setErr(nftList, exec.ErrNotFound)
	if err := daemon().Recover(); err != nil || !noted {
		t.Fatalf("without nft nobody knows whether the rule is gone: %v, note %v", err, noted)
	}
	f.setErr(nftList, nil)
	if err := daemon().Recover(); err != nil || noted || f.table() {
		t.Fatalf("recover: %v, note %v, rule %v", err, noted, f.table())
	}
	f.setErr(nftAdd, errors.New("refused"))
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil || noted {
		t.Fatalf("without the rule: %v, note %v", err, noted)
	}
	_ = m.Stop()
}

func TestTheFirewallRuleTakesTheBestFormThatTheKernelHas(t *testing.T) {
	const (
		inet, split, ip       = "inet masir_dns", "ip masir_dns+ip6 masir_dns", "ip masir_dns"
		noInet, noReject, no6 = "table inet", " reject\n", "table ip6"
	)
	all6 := []string{inet + " reject", split + " reject", inet + " drop", split + " drop"}
	all4 := []string{inet + " reject", ip + " reject", inet + " drop", ip + " drop"}
	for _, tc := range []struct {
		name  string
		ipv6  bool
		lacks []string
		tried []string
		open6 bool // IPv6 can't be kept in
	}{
		{"everything", true, nil, all6[:1], false},
		{"everything without IPv6", false, nil, all4[:1], false},
		{"no inet", true, []string{noInet}, all6[:2], false},
		{"no reject", true, []string{noReject}, all6[:3], false},
		{"neither", true, []string{noInet, noReject}, all6, false},
		{"unkernel", false, []string{noInet, noReject, no6}, all4, false},
		{"no ip6 and no IPv6", false, []string{noInet, no6}, all4[:2], false},
		{"no ip6", true, []string{noInet, no6}, all6, true},
		{"no NAT", true, []string{"type nat"}, all6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, resolved := range []bool{false, true} {
				withIPv6(t, tc.ipv6)
				m, f := withoutResolved(t, "192.168.1.1")
				if resolved {
					f.errs = nil
				}
				f.lacks = tc.lacks
				err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"})
				if got := f.takeLoads(); !slices.Equal(got, tc.tried) {
					t.Errorf("tried %q, want %q", got, tc.tried)
				}
				if tc.open6 {
					// With systemd-resolved too: its link goes back to what it was.
					if !errors.Is(err, errIPv6Open) || m.active || f.table() || resolved != slices.Contains(f.take(), "resolvectl revert utun10") {
						t.Errorf("Start = %v, active %v, rule %v", err, m.active, f.table())
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				names, _, _ := strings.Cut(tc.tried[len(tc.tried)-1], " reject")
				names = strings.TrimSuffix(names, " drop")
				if got := strings.Join(slices.Sorted(maps.Keys(f.tables)), "+"); got != names {
					t.Errorf("tables = %q, want %q", got, names)
				}
				if err := m.Stop(); err != nil || f.table() {
					t.Errorf("Stop = %v, left %v", err, f.tables)
				}
			}
		})
	}
}

func TestARefusedFirewallRuleGetsOneLine(t *testing.T) {
	withIPv6(t, false)
	m, f := withoutResolved(t, "192.168.1.1")
	f.lacks = []string{"type nat"}
	err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"})
	const want = "set up the DNS firewall rule: can't block lookups outside the tunnel: nftables refused every form of the rule: exit status 1: Could not process rule: Operation not supported (add table inet masir_dns)"
	if err == nil || err.Error() != want || errors.Is(err, errIPv6Open) {
		t.Fatalf("err = %v\nwant  %s", err, want)
	}

	// Beside systemd-resolved it is only logged, as without nft.
	f.errs = nil
	var logged strings.Builder
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(logged.String(), "\n") != 1 {
		t.Fatalf("logged %s", logged.String())
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
}

// A weaker form is for a kernel that refuses the better one, not for an nft that can't tell.
func TestNoWeakerFirewallRuleWhenNftHangsOrIsMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, missing := range []bool{true, false} {
			tries := 0
			m := &Manager{run: func(ctx context.Context, _, name string, args ...string) ([]byte, error) {
				if name != "nft" || missing {
					return nil, exec.ErrNotFound
				}
				tries++
				<-ctx.Done()
				return nil, errors.New("signal: killed")
			}}
			if err := m.blockOutside(context.Background(), "127.0.2.2"); err == nil || errors.Is(err, exec.ErrNotFound) != missing || tries > 1 {
				t.Errorf("missing %v: %v after %d tries", missing, err, tries)
			}
		}
	})
}

func TestEveryTableOfTheFirewallRuleIsKeptAndRemoved(t *testing.T) {
	withIPv6(t, true)
	m, f := withoutResolved(t, "192.168.1.1")
	f.lacks = []string{"table inet"}
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	there := func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.tables) == 2
	}
	f.mu.Lock()
	delete(f.tables, "ip6 masir_dns") // one alone is enough to leave lookups open
	f.mu.Unlock()
	for deadline := time.Now().Add(2 * time.Second); !there(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the removed table did not come back")
		}
	}
	// Another form takes over, with only one of the two tables gone. nft can't list what is
	// left when the tunnel stops, so nothing of the old form may stay.
	f.mu.Lock()
	f.lacks = nil
	delete(f.tables, "ip6 masir_dns")
	f.mu.Unlock()
	switched := func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, inet := f.tables["inet masir_dns"]
		return inet
	}
	for deadline := time.Now().Add(2 * time.Second); !switched(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the rule did not come back in the better form")
		}
	}
	f.setErr(nftList, errors.New("exit status 1"))
	if err := m.Stop(); err != nil || f.table() {
		t.Fatalf("Stop = %v, left %v", err, f.tables)
	}
	f.setErr(nftList, nil)

	// What a killed daemon left, in whichever form, and nobody else's.
	for _, left := range [][]string{{"inet"}, {"ip"}, {"ip6"}, {"ip", "ip6"}, {"inet", "ip", "ip6"}} {
		f.lacks, f.tables = nil, map[string]string{}
		for _, family := range left {
			f.tables[family+" masir_dns"] = ""
		}
		if err := (&Manager{run: f.run}).Recover(); err != nil || f.table() {
			t.Errorf("%v: Recover = %v, left %v", left, err, f.tables)
		}
	}
}

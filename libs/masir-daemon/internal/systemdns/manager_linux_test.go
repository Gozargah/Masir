//go:build linux

package systemdns

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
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

func TestManagerWithoutSystemdResolvedUsesTheFirewallRule(t *testing.T) {
	gone := errors.New("exit status 1")
	f := &fakeResolvectl{}
	f.setErr("resolvectl dns utun10 127.0.2.2", gone)
	m := &Manager{run: f.run}

	// systemd-resolved answers, so it is this link that failed.
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); !errors.Is(err, gone) || m.active {
		t.Fatalf("err = %v, active = %v", err, m.active)
	}

	f.setErr("resolvectl dns", gone)
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	rule := "nft " + firewallRules("127.0.2.2", "meta skuid 193 accept")
	if !f.blocked {
		t.Fatal("no firewall rule")
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if calls := f.take(); f.blocked || slices.Contains(calls, "resolvectl revert utun10") {
		t.Fatalf("rule still there = %v, stop calls = %q", f.blocked, calls)
	}

	// Without the rule either, lookups would leave the tunnel.
	f.setErr(rule, errors.New("nft is not installed"))
	err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"})
	if err == nil || !strings.Contains(err.Error(), "needs systemd-resolved or nftables") || m.active {
		t.Fatalf("err = %v, active = %v", err, m.active)
	}
}

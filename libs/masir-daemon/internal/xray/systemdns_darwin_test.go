package xray

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/localdns"
)

type fakeMacManager struct {
	starts, stops int
	recovers      int
	leaves        int
	name          string
	servers       []string
	stopFail      bool
	startFail     bool
}

func (m *fakeMacManager) Start(_ context.Context, name string, servers []string) error {
	m.starts++
	m.name = name
	m.servers = servers
	if m.startFail {
		m.startFail = false
		return errors.New("configure failed")
	}
	return nil
}
func (m *fakeMacManager) Recover() error { m.recovers++; return nil }
func (m *fakeMacManager) Leave()         { m.leaves++ }
func (m *fakeMacManager) Stop() error {
	m.stops++
	if m.stopFail {
		m.stopFail = false
		return errors.New("restore failed")
	}
	return nil
}

type fakeLocalServer struct{ closed bool }

func (s *fakeLocalServer) Close() error { s.closed = true; return nil }

func fakeStartLocal(t *testing.T) func(string, string) (localServer, error) {
	t.Helper()
	return func(listen, upstream string) (localServer, error) {
		if listen != localdns.ListenAddress() {
			t.Errorf("listen = %q, want %q", listen, localdns.ListenAddress())
		}
		if upstream != "10.10.20.2:53" {
			t.Errorf("upstream = %q, want 10.10.20.2:53", upstream)
		}
		return &fakeLocalServer{}, nil
	}
}

func TestMacDNSFollowsTunInboundNotProxyState(t *testing.T) {
	ctx := context.Background()
	backend := new(fakeMacManager)
	m := &macDNS{manager: backend, startLocal: fakeStartLocal(t)}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","gateway":["10.10.20.1/24"],"dns":["1.1.1.1","2606:4700:4700::1111"]}}`, baseOutbounds, "")
	if err := m.after(ctx, tun); err != nil {
		t.Fatal(err)
	}
	if backend.name != "utun42" || !slices.Equal(backend.servers, []string{localdns.Address()}) {
		t.Fatal(backend)
	}
	if err := m.before(tun); err != nil {
		t.Fatal(err)
	}
	if err := m.after(ctx, tun); err != nil {
		t.Fatal(err)
	}
	if backend.starts != 1 || backend.stops != 0 {
		t.Fatal("unchanged TUN restarted DNS")
	}
	proxyOnly := profile(t, socks(mustFreePort(t)), baseOutbounds, "")
	if err := m.before(proxyOnly); err != nil {
		t.Fatal(err)
	}
	if backend.stops != 1 {
		t.Fatal("DNS not restored before TUN removal")
	}
	if err := m.after(ctx, proxyOnly); err != nil {
		t.Fatal(err)
	}
	if backend.starts != 1 {
		t.Fatal("proxy-only profile changed DNS")
	}
	if err := m.after(ctx, tun); err != nil {
		t.Fatal(err)
	}
	if backend.starts != 2 {
		t.Fatal("TUN reconnect did not reinstate DNS")
	}
}

func TestMacDNSPreflightPortConflictBeforeTun(t *testing.T) {
	backend := new(fakeMacManager)
	m := &macDNS{
		manager:    backend,
		startLocal: fakeStartLocal(t),
		checkLocal: func(string) error {
			return errors.New("local DNS 127.0.0.1:53 unavailable: bind: address already in use")
		},
	}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","gateway":["10.10.20.1/24"],"dns":["127.0.0.1"]}}`, baseOutbounds, "")
	if err := m.before(tun); err == nil {
		t.Fatal("expected port conflict before TUN apply")
	}
	if backend.starts != 0 || backend.stops != 0 || m.server != nil || m.active != "" {
		t.Fatalf("port conflict touched DNS state: %+v server=%v active=%q", backend, m.server, m.active)
	}
}

func TestMacDNSRestoresBeforeClosingOnStartFailure(t *testing.T) {
	backend := &fakeMacManager{startFail: true}
	local := &fakeLocalServer{}
	m := &macDNS{
		manager: backend,
		startLocal: func(string, string) (localServer, error) {
			return local, nil
		},
	}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","gateway":["10.10.20.1/24"],"dns":["1.1.1.1"]}}`, baseOutbounds, "")
	if err := m.after(context.Background(), tun); err == nil {
		t.Fatal("expected Start failure")
	}
	if backend.stops != 1 || !local.closed || m.server != nil || m.pending {
		t.Fatalf("stops=%d localClosed=%v server=%v pending=%v, want restored and closed", backend.stops, local.closed, m.server != nil, m.pending)
	}
}

func TestMacDNSRetainsLocalDNSWhenStartRestoreFails(t *testing.T) {
	backend := &fakeMacManager{startFail: true, stopFail: true}
	local := &fakeLocalServer{}
	m := &macDNS{
		manager: backend,
		startLocal: func(string, string) (localServer, error) {
			return local, nil
		},
	}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","gateway":["10.10.20.1/24"],"dns":["1.1.1.1"]}}`, baseOutbounds, "")
	if err := m.after(context.Background(), tun); err == nil {
		t.Fatal("expected joined Start/Stop failure")
	}
	if local.closed || m.server == nil || !m.pending {
		t.Fatalf("localClosed=%v server=%v pending=%v, want listener retained for retry", local.closed, m.server != nil, m.pending)
	}
	if err := m.close(); err != nil {
		t.Fatalf("retry close: %v", err)
	}
	if !local.closed || m.server != nil || m.pending {
		t.Fatalf("after retry: localClosed=%v server=%v pending=%v", local.closed, m.server != nil, m.pending)
	}
}

func TestMacDNSRetriesPendingRestoreForTunlessProfile(t *testing.T) {
	backend := &fakeMacManager{startFail: true, stopFail: true}
	local := &fakeLocalServer{}
	m := &macDNS{
		manager: backend,
		startLocal: func(string, string) (localServer, error) {
			return local, nil
		},
	}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","gateway":["10.10.20.1/24"],"dns":["1.1.1.1"]}}`, baseOutbounds, "")
	if err := m.after(context.Background(), tun); err == nil {
		t.Fatal("expected joined Start/Stop failure")
	}
	if m.active != "" || !m.pending || local.closed {
		t.Fatalf("active=%q pending=%v localClosed=%v, want pending restore", m.active, m.pending, local.closed)
	}
	proxyOnly := profile(t, socks(mustFreePort(t)), baseOutbounds, "")
	if err := m.before(proxyOnly); err != nil {
		t.Fatalf("before tunless profile: %v", err)
	}
	if !local.closed || m.server != nil || m.pending || backend.stops != 2 {
		t.Fatalf("localClosed=%v server=%v pending=%v stops=%d, want pending restore retried", local.closed, m.server != nil, m.pending, backend.stops)
	}
}

func TestMacDNSRetainsActiveUntilStopSucceeds(t *testing.T) {
	ctx := context.Background()
	backend := &fakeMacManager{stopFail: true}
	m := &macDNS{manager: backend, startLocal: fakeStartLocal(t)}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","gateway":["10.10.20.1/24"],"dns":["1.1.1.1"]}}`, baseOutbounds, "")
	if err := m.after(ctx, tun); err != nil {
		t.Fatal(err)
	}
	proxyOnly := profile(t, socks(mustFreePort(t)), baseOutbounds, "")
	if err := m.before(proxyOnly); err == nil {
		t.Fatal("expected failed stop")
	}
	if m.active == "" {
		t.Fatal("active TUN DNS was dropped after failed restore")
	}
	if err := m.before(proxyOnly); err != nil {
		t.Fatal(err)
	}
	if m.active != "" || backend.stops != 2 {
		t.Fatalf("active=%q stops=%d, want cleared after retry", m.active, backend.stops)
	}
}

func TestMacDNSReappliesRunningTunAfterFailedStop(t *testing.T) {
	ctx := context.Background()
	backend := &fakeMacManager{stopFail: true}
	m := &macDNS{manager: backend, startLocal: fakeStartLocal(t)}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","gateway":["10.10.20.1/24"],"dns":["1.1.1.1"]}}`, baseOutbounds, "")
	if err := m.after(ctx, tun); err != nil {
		t.Fatal(err)
	}
	proxyOnly := profile(t, socks(mustFreePort(t)), baseOutbounds, "")
	if err := m.before(proxyOnly); err == nil {
		t.Fatal("expected failed stop")
	}
	if !m.pending || m.active == "" {
		t.Fatalf("pending=%v active=%q, want failed-stop state retained", m.pending, m.active)
	}
	// The old TUN still runs. Core.Apply calls after(old) on its recovery path;
	// it must call Start instead of returning early on raw == active.
	if err := m.after(ctx, tun); err != nil {
		t.Fatal(err)
	}
	if backend.starts != 2 || m.pending || m.active == "" {
		t.Fatalf("starts=%d pending=%v active=%q", backend.starts, m.pending, m.active)
	}
}

func TestMacDNSLeavesTheSystemResolverToTheNextDaemon(t *testing.T) {
	backend := new(fakeMacManager)
	server := new(fakeLocalServer)
	m := &macDNS{manager: backend, active: "utun42", server: server}
	c := &Core{systemDNS: m}
	if err := c.CloseHeld(); err != nil {
		t.Fatal(err)
	}
	if backend.leaves != 1 || !server.closed || m.active != "" {
		t.Fatal(backend, server, m.active)
	}
	if err := c.RecoverSystemDNS(); err != nil || backend.recovers != 1 {
		t.Fatal(backend, err)
	}
	m.active = "utun42"
	if err := c.RecoverSystemDNS(); err != nil || backend.recovers != 1 {
		t.Fatal("restored the resolver of a running tunnel", err)
	}
	// A restore that failed before still has to finish.
	m.pending = true
	m.leave()
	if backend.leaves != 1 {
		t.Fatal(backend)
	}
}

func TestARouteThatIsHeldIsCheckedAfterwards(t *testing.T) {
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","gateway":["10.10.20.1/24"],"dns":["1.1.1.1"]}}`, baseOutbounds, "")
	elsewhere := errors.New("not routed through utun42")
	answer, asked := errRouteHeld, ""
	m := &macDNS{manager: new(fakeMacManager), startLocal: fakeStartLocal(t), checkRoute: func(_ context.Context, name, server string) error {
		asked = name + " " + server
		return answer
	}}
	c := &Core{systemDNS: m}
	if err := m.after(t.Context(), tun); err != nil {
		t.Fatal("the tunnel has to start for the hold to end:", err)
	}
	answer, asked = elsewhere, ""
	if err := c.CheckHeldRoute(t.Context()); !errors.Is(err, elsewhere) || asked != "utun42 10.10.20.2" {
		t.Fatal(err, asked)
	}
	if err := c.CheckHeldRoute(t.Context()); err != nil {
		t.Fatal("checked twice", err)
	}
	if err := (&macDNS{manager: new(fakeMacManager), checkRoute: m.checkRoute}).after(t.Context(), tun); !errors.Is(err, elsewhere) {
		t.Fatal("a wrong route is fine without a hold", err)
	}
}

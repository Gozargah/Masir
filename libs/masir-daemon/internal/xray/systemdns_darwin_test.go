package xray

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type fakeMacManager struct {
	starts, stops int
	name          string
	servers       []string
	stopFail      bool
}

func (m *fakeMacManager) Start(_ context.Context, name string, servers []string) error {
	m.starts++
	m.name = name
	m.servers = servers
	return nil
}
func (m *fakeMacManager) Stop() error {
	m.stops++
	if m.stopFail {
		m.stopFail = false
		return errors.New("restore failed")
	}
	return nil
}
func TestMacDNSFollowsTunInboundNotProxyState(t *testing.T) {
	ctx := context.Background()
	backend := new(fakeMacManager)
	m := &macDNS{manager: backend}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","dns":["1.1.1.1","2606:4700:4700::1111"]}}`, baseOutbounds, "")
	if err := m.after(ctx, tun); err != nil {
		t.Fatal(err)
	}
	if backend.name != "utun42" || !slices.Equal(backend.servers, []string{"1.1.1.1", "2606:4700:4700::1111"}) {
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

func TestMacDNSRetainsActiveUntilStopSucceeds(t *testing.T) {
	ctx := context.Background()
	backend := &fakeMacManager{stopFail: true}
	m := &macDNS{manager: backend}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","dns":["1.1.1.1"]}}`, baseOutbounds, "")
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
	m := &macDNS{manager: backend}
	tun := profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"utun42","dns":["1.1.1.1"]}}`, baseOutbounds, "")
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

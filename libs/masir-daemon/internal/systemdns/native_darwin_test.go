package systemdns

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ebitengine/purego"
)

// Exercise the actual no-cgo ABI without changing any system preferences.
func TestNativeCoreFoundationAndNetworkNotifications(t *testing.T) {
	n, err := newNative()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1.1.1.1", "2001:4860:4860::8888", "Wi-Fi فارسی"}
	a := n.array(want)
	defer n.release(a)
	if got := n.strings(a); !slices.Equal(got, want) {
		t.Fatalf("CF round trip: %q", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	end, err := n.watch(ctx, make(chan struct{}, 1))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	end()
}

func TestNativeWatchCancelBeforeRunLoopActivation(t *testing.T) {
	api, err := newNative()
	if err != nil {
		t.Fatal(err)
	}
	// Keep the actual CF run loop, but hold it between the context check and
	// activation so both stop calls are guaranteed to land in that gap.
	n := *api
	entered := make(chan struct{})
	activate := make(chan struct{})
	stopped := make(chan struct{}, 2)
	n.loopRunMode = func(mode uintptr, seconds float64, once bool) int32 {
		close(entered)
		<-activate
		// Bound test cleanup even if production asks CF to sleep indefinitely.
		return api.loopRunMode(mode, min(seconds, 2), once)
	}
	n.loopStop = func(loop uintptr) {
		api.loopStop(loop)
		stopped <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	end, err := n.watch(ctx, make(chan struct{}, 1))
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel()
	<-stopped // cancellation callback has stopped the inactive loop
	done := make(chan struct{})
	go func() {
		end()
		close(done)
	}()
	<-stopped // end has also stopped the inactive loop
	close(activate)
	select {
	case <-done:
	case <-time.After(time.Second):
		<-done
		t.Fatal("DNS watcher did not exit after cancellation before run-loop activation")
	}
}

func TestNativeReadNetworkServices(t *testing.T) {
	n, err := newNative()
	if err != nil {
		t.Fatal(err)
	}
	name := n.str("Masir read-only DNS test")
	defer n.release(name)
	prefs := n.prefsCreate(0, name, 0)
	if prefs == 0 {
		t.Fatal(n.err("read preferences"))
	}
	defer n.release(prefs)
	services := n.servicesCopy(prefs)
	if services == 0 {
		t.Fatal(n.err("read network services"))
	}
	defer n.release(services)
	dns := n.str("DNS")
	defer n.release(dns)
	key := n.str("ServerAddresses")
	defer n.release(key)
	for i := int64(0); i < n.arrayCount(services); i++ {
		s := n.arrayGet(services, i)
		if n.text(n.serviceID(s)) == "" {
			t.Fatal("empty service ID")
		}
		iface := n.serviceInterface(s)
		_ = n.isPhysicalInterface(iface)
		_ = n.supportsDNS(iface)
		if p := n.protocolGet(s, dns); p != 0 {
			_ = n.protocolEnabled(p)
			if cfg := n.protocolConfig(p); cfg != 0 {
				_ = n.strings(n.dictGet(cfg, key))
			}
			n.release(p)
		}
	}
}

// Exercise adding a missing DNS protocol, setting ServerAddresses, re-enabling
// a disabled DNS protocol, and restoring automatic DNS on an in-memory
// SCPreferences session without touching system preferences.
func TestNativeAddAndConfigureMissingDNSProtocol(t *testing.T) {
	n, err := newNative()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := purego.Dlopen("/System/Library/Frameworks/SystemConfiguration.framework/SystemConfiguration", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		t.Fatal(err)
	}
	var ifacesCopy func() uintptr
	var serviceCreate func(uintptr, uintptr) uintptr
	for sym, fn := range map[string]any{
		"SCNetworkInterfaceCopyAll": &ifacesCopy,
		"SCNetworkServiceCreate":    &serviceCreate,
	} {
		addr, err := purego.Dlsym(sc, sym)
		if err != nil {
			t.Fatal(err)
		}
		purego.RegisterFunc(fn, addr)
	}

	ifaces := ifacesCopy()
	if ifaces == 0 || n.arrayCount(ifaces) == 0 {
		t.Skip("no hardware network interfaces")
	}
	defer n.release(ifaces)

	var iface uintptr
	for i := int64(0); i < n.arrayCount(ifaces); i++ {
		cand := n.arrayGet(ifaces, i)
		if n.isPhysicalInterface(cand) && n.supportsDNS(cand) {
			iface = cand
			break
		}
	}
	if iface == 0 {
		t.Fatal("no physical interface supporting DNS found")
	}

	name := n.str("Masir in-memory DNS test")
	defer n.release(name)
	prefsID := n.str(filepath.Join(t.TempDir(), "prefs.plist"))
	defer n.release(prefsID)
	prefs := n.prefsCreate(0, name, prefsID)
	if prefs == 0 {
		t.Fatal(n.err("create temp preferences"))
	}
	defer n.release(prefs)

	svc := serviceCreate(prefs, iface)
	if svc == 0 {
		t.Fatal(n.err("create temp network service"))
	}
	defer n.release(svc)

	dnsType := n.str("DNS")
	defer n.release(dnsType)
	key := n.str("ServerAddresses")
	defer n.release(key)

	if p := n.protocolGet(svc, dnsType); p != 0 {
		n.release(p)
		t.Fatal("fresh service unexpectedly already has DNS protocol")
	}
	if !n.serviceAddProto(svc, dnsType) {
		t.Fatal(n.err("add DNS protocol"))
	}
	p := n.protocolGet(svc, dnsType)
	if p == 0 {
		t.Fatal(n.err("copy added DNS protocol"))
	}
	defer n.release(p)

	want := []string{"1.1.1.1", "8.8.8.8"}
	if err := n.setProtocolDNS(p, key, want, true); err != nil {
		t.Fatal(err)
	}
	if !n.protocolEnabled(p) {
		t.Fatal("DNS protocol not enabled")
	}
	if got := n.strings(n.dictGet(n.protocolConfig(p), key)); !slices.Equal(got, want) {
		t.Fatalf("ServerAddresses = %q, want %q", got, want)
	}

	// Simulate an inactive DNS protocol and verify setProtocolDNS re-enables it.
	if !n.protocolSetEnabled(p, false) {
		t.Fatal(n.err("disable DNS protocol"))
	}
	if n.protocolEnabled(p) {
		t.Fatal("DNS protocol did not disable")
	}
	if err := n.setProtocolDNS(p, key, want, true); err != nil {
		t.Fatal(err)
	}
	if !n.protocolEnabled(p) {
		t.Fatal("setProtocolDNS did not re-enable disabled DNS protocol")
	}

	// Restore to automatic + disabled and verify both ServerAddresses and enabled flag.
	if err := n.setProtocolDNS(p, key, nil, false); err != nil {
		t.Fatal(err)
	}
	if n.protocolEnabled(p) {
		t.Fatal("DNS protocol not restored to disabled")
	}
	if cfg := n.protocolConfig(p); cfg != 0 && len(n.strings(n.dictGet(cfg, key))) != 0 {
		t.Fatalf("ServerAddresses not cleared on restore")
	}

	// The override creates a protocol only when the service had none; recovery
	// removes it again rather than leaving an empty entity behind.
	if !n.serviceRemoveProto(svc, dnsType) {
		t.Fatal(n.err("remove DNS protocol"))
	}
	if gone := n.protocolGet(svc, dnsType); gone != 0 {
		n.release(gone)
		t.Fatal("DNS protocol still present after removal")
	}
}

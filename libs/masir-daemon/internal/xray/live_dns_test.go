package xray

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appdns "github.com/xtls/xray-core/app/dns"
	"github.com/xtls/xray-core/app/dns/types"
)

func bootstrapDNSProfile(t *testing.T, leave bool) *Profile {
	t.Helper()
	outbounds := []json.RawMessage{json.RawMessage(`{"tag":"direct","protocol":"freedom"}`)}
	if leave {
		outbounds = append(outbounds, json.RawMessage(`{"tag":"sub-test-leave","protocol":"trojan","settings":{"servers":[{"address":"leave.example.com","port":443,"password":"x"}]},"streamSettings":{"security":"tls"}}`))
	}
	raw, err := json.Marshal(map[string]any{
		"inbounds":  []any{json.RawMessage(socks(mustFreePort(t)))},
		"dns":       map[string]any{"servers": []any{map[string]any{"address": "1.1.1.1", "tag": "dns-bootstrap"}}},
		"outbounds": outbounds,
		"routing":   map[string]any{"rules": []any{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParseProfile(raw)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSupersededLiveDNSClientIsClosed(t *testing.T) {
	orig := closeDNSClient
	var closed atomic.Int32
	closeDNSClient = func(client *appdns.DNS) error {
		if client != nil {
			closed.Add(1)
		}
		return orig(client)
	}
	t.Cleanup(func() { closeDNSClient = orig })

	c := startCore(t, bootstrapDNSProfile(t, true))
	apply(t, c, bootstrapDNSProfile(t, false))
	waitUntil(t, "the superseded DNS client to close", func() bool { return closed.Load() > 0 })
	// The new client remains active and can answer lookups through its hosts list.
	slot := c.inst.dns
	if _, _, err := slot.LookupIP(context.Background(), "leave.example.com", dns.IPOption{IPv4Enable: true, IPv6Enable: true}); err != nil && errors.Is(err, errLiveDNSClosed) {
		t.Fatalf("published DNS client was closed: %v", err)
	}
}

func TestLiveDNSCloseRejectsLaterLookups(t *testing.T) {
	slot := &liveDNS{}
	if err := slot.Start(); err != nil {
		t.Fatalf("nil start: %v", err)
	}
	if _, _, err := slot.LookupIP(context.Background(), "example.com", dns.IPOption{}); !errors.Is(err, errLiveDNSClosed) {
		t.Fatalf("lookup err = %v, want errLiveDNSClosed", err)
	}
	if err := slot.Close(); err != nil {
		t.Fatal(err)
	}
}

// silentDNSProfile resolves through a UDP server that never answers, except for one name
// in its hosts. extra makes two profiles' bootstrap settings differ, so the client is swapped.
func silentDNSProfile(t *testing.T, server, extra string) *Profile {
	t.Helper()
	p, err := ParseProfile([]byte(`{"inbounds":[],"outbounds":[` + baseOutbounds + `],"routing":{"rules":[]},
		"dns":{"hosts":{"known.example.com":"192.0.2.7"},"servers":[{"address":"` + server + `"},{"address":"192.0.2.1","tag":"dns-bootstrap","domains":["` + extra + `"]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A lookup may take seconds on a server that drops it. Nothing else may wait for it: not
// the change that replaces the client, not other lookups, and not turning masir off.
func TestASlowLookupHoldsUpNothing(t *testing.T) {
	orig := closeDNSClient
	var mu sync.Mutex
	closed := map[*appdns.DNS]int{}
	closeDNSClient = func(client *appdns.DNS) error {
		mu.Lock()
		closed[client]++
		mu.Unlock()
		return orig(client)
	}
	t.Cleanup(func() { closeDNSClient = orig })
	closes := func(client *appdns.DNS) int {
		mu.Lock()
		defer mu.Unlock()
		return closed[client]
	}

	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	server := "udp+local://" + silent.LocalAddr().String()
	c := startCore(t, silentDNSProfile(t, server, "a.example.com"))
	slot := c.inst.dns
	first := slot.current.DNS

	slow := func() (cancel context.CancelFunc, done chan struct{}) {
		ctx, cancel := context.WithCancel(context.Background())
		done = make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = slot.LookupIP(ctx, "slow.example.com", dns.IPOption{IPv4Enable: true})
		}()
		buf := make([]byte, 512)
		_ = silent.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := silent.ReadFrom(buf); err != nil {
			t.Fatalf("the lookup didn't reach the server: %v", err)
		}
		return cancel, done
	}
	quick := func(what string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); fn() }()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("%s waited for a slow lookup", what)
		}
	}

	cancel, done := slow()
	defer cancel()
	quick("a live apply", func() { apply(t, c, silentDNSProfile(t, server, "b.example.com")) })
	quick("another lookup", func() {
		if ips, _, err := slot.LookupIP(context.Background(), "known.example.com", dns.IPOption{IPv4Enable: true}); err != nil || len(ips) != 1 {
			t.Errorf("lookup = %v, %v", ips, err)
		}
	})
	second := slot.current.DNS
	if second == first {
		t.Fatal("the client wasn't replaced")
	}
	select {
	case <-done:
		t.Fatal("the replaced client's lookup was cut off")
	default:
	}
	if n := closes(first); n != 0 {
		t.Fatalf("the replaced client was closed %d times during its lookup", n)
	}
	cancel()
	<-done
	waitUntil(t, "the replaced client to close", func() bool { return closes(first) == 1 })

	cancel, done = slow()
	defer cancel()
	quick("Close", func() { _ = c.Close() })
	cancel()
	<-done
	waitUntil(t, "the last client to close", func() bool { return closes(second) == 1 })
	time.Sleep(50 * time.Millisecond)
	if closes(first) != 1 || closes(second) != 1 {
		t.Fatalf("clients closed %d and %d times, want once each", closes(first), closes(second))
	}
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// Who may ask the network instead depends on this, so what isn't known counts as not silent.
func TestDNSIsSilentOnlyWhenNothingCame(t *testing.T) {
	p := newLink(t, dohServer(t))
	c := New("")
	if c.dnsSilent(time.Now()) {
		t.Error("silent without a running Xray")
	}
	apply(t, c, dohProfile(t, p.addr))
	t.Cleanup(func() { _ = c.Close() })
	began := time.Now()
	if !c.dnsSilent(began) {
		t.Error("not silent before the first lookup")
	}
	if err := lookup(c.inst.dns, "site.test"); err != nil {
		t.Fatal(err)
	}
	if c.dnsSilent(began) {
		t.Error("silent after an answer")
	}
	p.down.Store(true)
	p.die()
	began = time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_ = lookupWithin(ctx, c.inst.dns, "other.test")
	if !c.dnsSilent(began) {
		t.Error("not silent behind a dead connection")
	}
	// An apply has the lock while it waits for the local resolver's lookups.
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.dnsSilent(began)
}

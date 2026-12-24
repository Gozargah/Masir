package xray

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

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
	if closed.Load() == 0 {
		t.Fatal("superseded DNS client was not closed after bootstrap domain refresh")
	}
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

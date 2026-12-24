package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sync"

	appdns "github.com/xtls/xray-core/app/dns"
	"github.com/xtls/xray-core/app/dns/types"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/infra/conf"
)

var (
	errLiveDNSClosed = errors.New("live DNS is closed")
	closeDNSClient   = func(client *appdns.DNS) error {
		if client == nil {
			return nil
		}
		return client.Close()
	}
)

// liveDNS owns the currently published DNS client. Lookups hold a read lock so a
// swapped-out client is closed only after every in-flight lookup has left it.
type liveDNS struct {
	mu      sync.RWMutex
	current *appdns.DNS
}

func (d *liveDNS) swap(next *appdns.DNS) *appdns.DNS {
	d.mu.Lock()
	old := d.current
	d.current = next
	d.mu.Unlock()
	return old
}

func (d *liveDNS) Start() error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.current == nil {
		return nil
	}
	return d.current.Start()
}

func (d *liveDNS) Close() error {
	d.mu.Lock()
	client := d.current
	d.current = nil
	d.mu.Unlock()
	return closeDNSClient(client)
}

func (d *liveDNS) IsOwnLink(ctx context.Context) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.current == nil {
		return false
	}
	return d.current.IsOwnLink(ctx)
}

func (d *liveDNS) LookupIP(ctx context.Context, host string, option dns.IPOption) ([]xnet.IP, uint32, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.current == nil {
		return nil, 0, errLiveDNSClosed
	}
	return d.current.LookupIP(ctx, host, option)
}

// QueryRaw answers a whole DNS message over DoH, for the DNS outbound. Only the Xray that
// patches/xray-dns-doh-queries.patch changed can do it, and only that one asks.
func (d *liveDNS) QueryRaw(ctx context.Context, query []byte) ([]byte, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.current == nil {
		return nil, errLiveDNSClosed
	}
	resolver, ok := any(d.current).(interface {
		QueryRaw(context.Context, []byte) ([]byte, error)
	})
	if !ok {
		return nil, errors.New("this Xray build can't pass DNS messages on")
	}
	return resolver.QueryRaw(ctx, query)
}

func prepareDNS(inst *instance, raw json.RawMessage) (*appdns.DNS, error) {
	var settings conf.DNSConfig
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, err
	}
	cfg, err := settings.Build()
	if err != nil {
		return nil, err
	}
	client, err := inst.newDNS(cfg)
	if err != nil {
		return nil, err
	}
	if err := client.Start(); err != nil {
		_ = closeDNSClient(client)
		return nil, err
	}
	return client, nil
}

// dnsPolicy excludes only the exact endpoint names Masir generated. All
// resolver addresses and user DNS settings remain in the restart fingerprint.
func dnsPolicy(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(raw, &settings) != nil || settings == nil {
		return raw
	}
	var servers []json.RawMessage
	if json.Unmarshal(settings["servers"], &servers) != nil {
		return raw
	}
	for i, server := range servers {
		var fields map[string]json.RawMessage
		if json.Unmarshal(server, &fields) == nil && string(fields["tag"]) == `"dns-bootstrap"` {
			delete(fields, "domains")
			servers[i] = marshal(fields)
		}
	}
	settings["servers"] = marshal(servers)
	return marshal(settings)
}

func (c *Core) refreshBootstrapDNS(profile *Profile, leaving []item) error {
	raw := profile.base["dns"]
	if len(raw) == 0 {
		return nil
	}
	outbounds := make([]json.RawMessage, 0, len(c.retired)+len(leaving))
	for _, r := range c.retired {
		outbounds = append(outbounds, r.item.JSON)
	}
	for _, o := range leaving {
		outbounds = append(outbounds, o.JSON)
	}
	if domains := BootstrapDomains(outbounds); len(domains) > 0 {
		slices.Sort(domains)
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(raw, &settings); err != nil {
			return err
		}
		var servers []json.RawMessage
		if json.Unmarshal(settings["servers"], &servers) == nil {
			for i, server := range servers {
				var fields map[string]json.RawMessage
				if json.Unmarshal(server, &fields) != nil || string(fields["tag"]) != `"dns-bootstrap"` {
					continue
				}
				var current []string
				if err := json.Unmarshal(fields["domains"], &current); err != nil {
					return err
				}
				for _, domain := range domains {
					if !slices.Contains(current, domain) {
						current = append(current, domain)
					}
				}
				fields["domains"] = marshal(current)
				servers[i] = marshal(fields)
			}
			settings["servers"] = marshal(servers)
			raw = marshal(settings)
		}
	}
	if bytes.Equal(c.liveDNSConfig, raw) {
		return nil
	}
	client, err := prepareDNS(c.inst, raw)
	if err != nil {
		return err
	}
	old := c.inst.dns.swap(client)
	c.liveDNSConfig = raw
	if err := closeDNSClient(old); err != nil {
		log.Printf("live DNS: close superseded client: %v", err)
	}
	return nil
}

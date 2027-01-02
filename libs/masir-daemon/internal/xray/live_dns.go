package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	mdns "github.com/miekg/dns"
	appdns "github.com/xtls/xray-core/app/dns"
	"github.com/xtls/xray-core/app/dns/types"
	"github.com/xtls/xray-core/app/routing"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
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

// liveDNS owns the currently published DNS client. A lookup can take seconds, so nothing
// waits for one: each holds its client, and a swapped-out client is closed in the
// background once the last lookup has left it.
type liveDNS struct {
	mu      sync.Mutex
	current *dnsClient

	heard  *atomic.Int64  // when the DNS servers last sent anything, in Unix nanoseconds
	stalls chan time.Time // since when a lookup waits without hearing anything
}

// stallAfter leaves a lookup time to ask again over a second connection, which
// patches/xray-dns-retry.patch does after 1.5 seconds.
const stallAfter = 2500 * time.Millisecond

// cachedWithin is how soon a lookup ends that needed no server.
const cachedWithin = 500 * time.Millisecond

type dnsClient struct {
	*appdns.DNS
	holds int // lookups using it, plus one while it is current; guarded by liveDNS.mu
}

func newLiveDNS(client *appdns.DNS, heard *atomic.Int64) *liveDNS {
	return &liveDNS{current: &dnsClient{DNS: client, holds: 1}, heard: heard, stalls: make(chan time.Time, 1)}
}

func (d *liveDNS) heardSince(t time.Time) bool {
	return d != nil && d.heard != nil && d.heard.Load() > t.UnixNano()
}

// dnsSilent reports whether the DNS behind the tunnel sent nothing at all since t. Without a
// running Xray that isn't known, so it says no.
func (c *Core) dnsSilent(t time.Time) bool {
	d := c.tunnelDNS.Load()
	return d != nil && d.heard != nil && !d.heardSince(t)
}

// watch reports a lookup if the DNS servers send nothing at all after it began. That may be
// the name's own trouble, so whoever hears of it must check. Call ended when the lookup ends:
// only one from the cache tells nothing. A later end doesn't mean that a server answered, as
// an expired address stands in for the answer after a second.
func (d *liveDNS) watch() (ended func()) {
	began := time.Now()
	timer := time.AfterFunc(stallAfter, func() {
		if d.heardSince(began) {
			return
		}
		select {
		case d.stalls <- began:
		default: // one is enough
		}
	})
	return func() {
		if time.Since(began) < cachedWithin {
			timer.Stop()
		}
	}
}

// answers reports whether the DNS server answers a question that isn't in the cache. The name
// can't exist (RFC 6761), and an answer that says so is as good as any.
func (d *liveDNS) answers(ctx context.Context) bool {
	client := d.acquire()
	if client == nil {
		return false
	}
	defer d.release(client)
	name := strconv.FormatUint(rand.Uint64(), 36) + ".invalid"
	if resolver, ok := any(client.DNS).(rawResolver); ok {
		// Unlike a lookup, this can't be answered by a provider's static hosts.
		query, err := new(mdns.Msg).SetQuestion(mdns.Fqdn(name), mdns.TypeA).Pack()
		if err != nil {
			return false
		}
		_, err = resolver.QueryRaw(ctx, query)
		return err == nil
	}
	_, _, err := client.LookupIP(ctx, name, dns.IPOption{IPv4Enable: true})
	code := dns.RCodeFromError(err)
	// Xray also reports a lookup that timed out as a server failure.
	return err == nil || errors.Is(err, dns.ErrEmptyResponse) || code != 0 && code != mdns.RcodeServerFailure
}

// bootstrapDNSTag marks the plain DNS that finds the proxy servers themselves.
const bootstrapDNSTag = "dns-bootstrap"

// dnsDispatcher notes when a DNS server sends something, whatever connection it uses.
type dnsDispatcher struct {
	routing.Dispatcher
	heard *atomic.Int64
}

func (d dnsDispatcher) Dispatch(ctx context.Context, dest xnet.Destination) (*buf.Link, error) {
	link, err := d.Dispatcher.Dispatch(ctx, dest)
	if err != nil || link == nil {
		return link, err
	}
	if in := session.InboundFromContext(ctx); in != nil && in.Tag == bootstrapDNSTag {
		return link, nil // asked directly, so it says nothing about the proxy
	}
	return &buf.Link{Reader: &heardReader{Reader: link.Reader, heard: d.heard}, Writer: link.Writer}, nil
}

type heardReader struct {
	buf.Reader
	heard *atomic.Int64
}

func (r *heardReader) ReadMultiBuffer() (buf.MultiBuffer, error) {
	mb, err := r.Reader.ReadMultiBuffer()
	if !mb.IsEmpty() {
		r.heard.Store(time.Now().UnixNano())
	}
	return mb, err
}

func (r *heardReader) Interrupt() { common.Interrupt(r.Reader) }

// acquire returns the current client, or nil once closed. Release it after use.
func (d *liveDNS) acquire() *dnsClient {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.current != nil {
		d.current.holds++
	}
	return d.current
}

func (d *liveDNS) release(client *dnsClient) {
	if d.drop(client) {
		go closeSuperseded(client)
	}
}

// drop gives up one hold and reports whether it was the last, so exactly one caller closes
// the client.
func (d *liveDNS) drop(client *dnsClient) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	client.holds--
	return client.holds == 0
}

func closeSuperseded(client *dnsClient) {
	if err := closeDNSClient(client.DNS); err != nil {
		log.Printf("live DNS: close superseded client: %v", err)
	}
}

// replace publishes next and returns the client that was current.
func (d *liveDNS) replace(next *dnsClient) *dnsClient {
	d.mu.Lock()
	defer d.mu.Unlock()
	old := d.current
	d.current = next
	return old
}

func (d *liveDNS) swap(next *appdns.DNS) {
	if old := d.replace(&dnsClient{DNS: next, holds: 1}); old != nil {
		d.release(old)
	}
}

// resetConnections makes lookups open new connections and keeps what they already found.
// It reports false for stock Xray, which has no way to.
func (d *liveDNS) resetConnections() bool {
	client := d.acquire()
	if client == nil {
		return true
	}
	defer d.release(client)
	c, ok := any(client.DNS).(interface{ ResetConnections() })
	if ok {
		c.ResetConnections()
	}
	return ok
}

func (d *liveDNS) Start() error {
	client := d.acquire()
	if client == nil {
		return nil
	}
	defer d.release(client)
	return client.Start()
}

func (d *liveDNS) Close() error {
	if client := d.replace(nil); client != nil && d.drop(client) {
		return closeDNSClient(client.DNS)
	}
	return nil
}

func (d *liveDNS) IsOwnLink(ctx context.Context) bool {
	client := d.acquire()
	if client == nil {
		return false
	}
	defer d.release(client)
	return client.IsOwnLink(ctx)
}

func (d *liveDNS) LookupIP(ctx context.Context, host string, option dns.IPOption) ([]xnet.IP, uint32, error) {
	client := d.acquire()
	if client == nil {
		return nil, 0, errLiveDNSClosed
	}
	defer d.release(client)
	defer d.watch()()
	return client.LookupIP(ctx, host, option)
}

// rawResolver is the DNS client of the Xray that patches/xray-dns-doh-queries.patch changed.
type rawResolver interface {
	QueryRaw(context.Context, []byte) ([]byte, error)
}

// QueryRaw answers a whole DNS message over DoH, for the DNS outbound. Only a rawResolver can
// do it, and only the Xray that has one asks.
func (d *liveDNS) QueryRaw(ctx context.Context, query []byte) ([]byte, error) {
	client := d.acquire()
	if client == nil {
		return nil, errLiveDNSClosed
	}
	defer d.release(client)
	resolver, ok := any(client.DNS).(rawResolver)
	if !ok {
		return nil, errors.New("this Xray build can't pass DNS messages on")
	}
	defer d.watch()()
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
	c.inst.dns.swap(client)
	c.liveDNSConfig = raw
	return nil
}

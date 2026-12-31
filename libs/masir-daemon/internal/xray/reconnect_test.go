package xray

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	mdns "github.com/miekg/dns"
	dns "github.com/xtls/xray-core/app/dns/types"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol/tls/cert"
	"github.com/xtls/xray-core/core"
)

// link carries TCP to a server. After die, the connections it has go silent without
// closing, as they do when the network under them changes; new ones work.
type link struct {
	addr string
	down atomic.Bool  // new connections are as silent
	slow atomic.Int64 // how long each part takes to arrive, as time.Duration

	mu    sync.Mutex
	conns []*atomic.Bool
}

func newLink(t *testing.T, server string) *link {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	p := &link{addr: l.Addr().String()}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", server)
			if err != nil {
				in.Close()
				continue
			}
			dead := new(atomic.Bool)
			dead.Store(p.down.Load())
			p.mu.Lock()
			p.conns = append(p.conns, dead)
			p.mu.Unlock()
			go p.carry(out, in, dead)
			go p.carry(in, out, dead)
		}
	}()
	return p
}

func (l *link) carry(to, from net.Conn, dead *atomic.Bool) {
	type part struct {
		data []byte
		due  time.Time
	}
	parts := make(chan part, 1024)
	go func() {
		for p := range parts {
			time.Sleep(time.Until(p.due))
			if !dead.Load() {
				_, _ = to.Write(p.data)
			}
		}
		if !dead.Load() {
			to.Close()
		}
	}()
	defer close(parts)
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if n > 0 && !dead.Load() {
			parts <- part{bytes.Clone(buf[:n]), time.Now().Add(time.Duration(l.slow.Load()))}
		}
		if err != nil {
			return
		}
	}
}

func (l *link) die() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, dead := range l.conns {
		dead.Store(true)
	}
}

func (l *link) opened() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.conns)
}

// dohServer answers every address lookup, except names under slow.test, with 192.0.2.7.
// Names under short.test expire after a second, and those under gone.test then don't exist.
func dohServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var asked sync.Map
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	s := &http.Server{Protocols: protocols, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		query, answer := new(mdns.Msg), new(mdns.Msg)
		if err := query.Unpack(raw); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name := query.Question[0].Name
		if mdns.IsSubDomain("slow.test.", name) {
			<-r.Context().Done()
			return
		}
		answer.SetReply(query)
		ttl := uint32(60)
		if mdns.IsSubDomain("short.test.", name) || mdns.IsSubDomain("gone.test.", name) {
			ttl = 1
		}
		if _, again := asked.LoadOrStore(name, true); again && mdns.IsSubDomain("gone.test.", name) {
			answer.Rcode = mdns.RcodeNameError
		} else {
			answer.Answer = []mdns.RR{&mdns.A{
				Hdr: mdns.RR_Header{Name: name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: ttl},
				A:   net.IPv4(192, 0, 2, 7),
			}}
		}
		out, _ := answer.Pack()
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(out)
	})}
	go func() { _ = s.Serve(l) }()
	t.Cleanup(func() { s.Close() })
	return l.Addr().String()
}

func dohProfile(t *testing.T, addr string) *Profile {
	t.Helper()
	p, err := ParseProfile([]byte(`{"inbounds":[],"outbounds":[` + baseOutbounds + `],"routing":{"rules":[]},
		"dns":{"servers":[{"address":"h2c://` + addr + `/dns-query","timeoutMs":8000,"serveStale":true,"serveExpiredTTL":3600}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func lookup(d *liveDNS, name string) error { return lookupWithin(context.Background(), d, name) }

func lookupWithin(ctx context.Context, d *liveDNS, name string) error {
	_, _, err := d.LookupIP(ctx, name, dns.IPOption{IPv4Enable: true})
	return err
}

// fakeAddrs stands in for this machine's addresses. Set it before a core starts.
func fakeAddrs(t *testing.T, addrs ...string) (change func(...string)) {
	t.Helper()
	var now atomic.Value
	change = func(addrs ...string) {
		var list []net.Addr
		for _, a := range addrs {
			ip, network, err := net.ParseCIDR(a)
			if err != nil {
				t.Fatal(err)
			}
			list = append(list, &net.IPNet{IP: ip, Mask: network.Mask})
		}
		now.Store(list)
	}
	change(addrs...)
	orig := localAddrs
	localAddrs = func() ([]net.Addr, error) { return now.Load().([]net.Addr), nil }
	t.Cleanup(func() { localAddrs = orig })
	return change
}

func needsRetryPatch(t *testing.T) {
	t.Helper()
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("needs patches/xray-dns-retry.patch: run through scripts/with-xray.sh")
	}
}

func TestALookupSurvivesADeadConnection(t *testing.T) {
	needsRetryPatch(t)
	p := newLink(t, dohServer(t))
	d := startCore(t, dohProfile(t, p.addr)).inst.dns
	if err := lookup(d, "before.test"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second) // younger, it may only be slow to open
	p.die()
	began := time.Now()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := lookup(d, fmt.Sprintf("n%d.test", i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("lookups took %s", took)
	}
	if n := p.opened(); n != 2 {
		t.Errorf("%d connections opened, want one new one for all lookups", n-1)
	}
}

func TestAnExpiredAddressStandsInForASlowServer(t *testing.T) {
	needsRetryPatch(t)
	p := newLink(t, dohServer(t))
	d := startCore(t, dohProfile(t, p.addr)).inst.dns
	for _, name := range []string{"a.short.test", "a.gone.test"} {
		if err := lookup(d, name); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(1200 * time.Millisecond)
	if err := lookup(d, "a.gone.test"); err == nil {
		t.Error("an expired address was used for a name that is gone")
	}
	p.down.Store(true)
	p.die()
	began := time.Now()
	if err := lookup(d, "a.short.test"); err != nil {
		t.Error("no address while the server is silent:", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the expired address took %s", took)
	}
}

func TestReconnectingKeepsWhatDNSFound(t *testing.T) {
	needsRetryPatch(t)
	p := newLink(t, dohServer(t))
	c := startCore(t, dohProfile(t, p.addr))
	if err := lookup(c.inst.dns, "known.test"); err != nil {
		t.Fatal(err)
	}
	p.down.Store(true)
	p.die()
	c.reconnect(c.inst, networkChanged, nil)
	began := time.Now()
	if err := lookup(c.inst.dns, "known.test"); err != nil || time.Since(began) > 500*time.Millisecond {
		t.Fatalf("a known name needed the network: %v after %s", err, time.Since(began))
	}
}

// Xray itself needs a minute to notice, in which every lookup fails.
func TestDNSRecoversFromADeadConnection(t *testing.T) {
	p := newLink(t, dohServer(t))
	c := startCore(t, dohProfile(t, p.addr))
	d := c.inst.dns
	if err := lookup(d, "before.test"); err != nil {
		t.Fatal(err)
	}
	p.die()

	died := time.Now()
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			_ = lookup(d, fmt.Sprintf("lost%d.test", i))
		})
	}
	wg.Wait()
	waitUntil(t, "a lookup to work again", func() bool { return lookup(d, fmt.Sprintf("n%d.test", time.Now().UnixNano())) == nil })
	if took := time.Since(died); took > 12*time.Second {
		t.Fatalf("DNS came back after %s", took)
	}
}

func TestANameThatDoesntAnswerKeepsTheConnection(t *testing.T) {
	logged := captureLog(t)
	p := newLink(t, dohServer(t))
	c := startCore(t, dohProfile(t, p.addr))
	d := c.inst.dns
	client := d.current.DNS
	if err := lookup(d, "before.test"); err != nil {
		t.Fatal(err)
	}
	// One name alone in the silence, then two while the server answers others.
	if err := lookup(d, "a.slow.test"); err == nil {
		t.Fatal("the slow name got an answer")
	}
	var wg sync.WaitGroup
	for _, name := range []string{"b.slow.test", "c.slow.test"} {
		wg.Go(func() { _ = lookup(d, name) })
	}
	for i := range 6 {
		time.Sleep(500 * time.Millisecond)
		if err := lookup(d, fmt.Sprintf("fine%d.test", i)); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	time.Sleep(200 * time.Millisecond)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.current.DNS != client || strings.Contains(logged(), "opening new connections") {
		t.Fatal("slow names made a DNS server that works look silent")
	}
}

// captureLog returns what the daemon logs until the test ends.
func captureLog(t *testing.T) (logged func() string) {
	t.Helper()
	var mu sync.Mutex
	var out strings.Builder
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return out.Write(p)
	}))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return out.String()
	}
}

func waitForLog(t *testing.T, logged func() string, want string) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !strings.Contains(logged(), want); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("nothing said %q: %s", want, logged())
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestALookupReportsOnlySilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newLiveDNS(nil, new(atomic.Int64))
		reported := func() bool {
			synctest.Wait()
			select {
			case <-d.stalls:
				return true
			default:
				return false
			}
		}
		d.watch()()
		time.Sleep(2 * stallAfter)
		if reported() {
			t.Error("reported a lookup from the cache")
		}
		ended := d.watch()
		time.Sleep(time.Second)
		ended()
		time.Sleep(stallAfter)
		if !reported() {
			t.Error("missed a silence behind an expired address")
		}
		d.watch()
		time.Sleep(time.Second)
		d.heard.Store(time.Now().UnixNano())
		time.Sleep(stallAfter)
		if reported() {
			t.Error("reported a stall though the server sent something")
		}
		for range 5 {
			d.watch()
		}
		time.Sleep(stallAfter)
		if !reported() {
			t.Error("missed a stall")
		}
		if reported() {
			t.Error("reported one silence twice")
		}
	})
}

// sharedProxy starts a proxy server and a core that reaches it through the link. gRPC, like
// XHTTP and QUIC, carries every connection over a shared one. dial opens a connection to an
// echo server through the proxy.
func sharedProxy(t *testing.T) (l *link, dial func() net.Conn, d *liveDNS) {
	t.Helper()
	const grpc = `{"network":"grpc","grpcSettings":{"serviceName":"s"}}`
	return proxyOver(t, grpc, grpc)
}

// xhttpProxy is sharedProxy over XHTTP on HTTP/2, which some providers set up to share one
// connection too. Unlike gRPC, it keeps a silent one for a minute.
func xhttpProxy(t *testing.T) (l *link, dial func() net.Conn, d *liveDNS) {
	t.Helper()
	pair, hash := cert.MustGenerate(nil, cert.CommonName("proxy.test"), cert.DNSNames("proxy.test"))
	certPEM, keyPEM := pair.ToPEM()
	stream := func(tls map[string]any) string {
		return string(marshal(map[string]any{"network": "xhttp", "xhttpSettings": map[string]any{"path": "/x", "xmux": map[string]any{"maxConcurrency": "16-32"}},
			"security": "tls", "tlsSettings": tls}))
	}
	return proxyOver(t,
		stream(map[string]any{"alpn": []string{"h2"}, "certificates": []any{map[string]any{
			"certificate": strings.Split(strings.TrimSpace(string(certPEM)), "\n"),
			"key":         strings.Split(strings.TrimSpace(string(keyPEM)), "\n"),
		}}}),
		stream(map[string]any{"alpn": []string{"h2"}, "serverName": "proxy.test", "pinnedPeerCertSha256": hex.EncodeToString(hash[:])}))
}

func proxyOver(t *testing.T, serverStream, clientStream string) (l *link, dial func() net.Conn, d *liveDNS) {
	t.Helper()
	const id = "4f3a4a0e-7c5b-4c39-9f2e-0d6f7f0f7a11"
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { echo.Close() })
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(conn, conn); conn.Close() }()
		}
	}()
	port := mustFreePort(t)
	startCore(t, profile(t, fmt.Sprintf(`{"tag":"in","listen":"127.0.0.1","port":%d,"protocol":"vless",
		"settings":{"clients":[{"id":%q}],"decryption":"none"},
		"streamSettings":%s}`, port, id, serverStream),
		`{"tag":"direct","protocol":"freedom","settings":{"finalRules":[{"action":"allow"}]}}`, ""))
	l = newLink(t, fmt.Sprintf("127.0.0.1:%d", port))
	host, linkPort, _ := net.SplitHostPort(l.addr)
	client, err := ParseProfile(fmt.Appendf(nil, `{"inbounds":[],"outbounds":[{"tag":"proxy","protocol":"vless","settings":{"vnext":[{"address":%q,"port":%s,
		"users":[{"id":%q,"encryption":"none"}]}]},"streamSettings":%s}],"routing":{"rules":[]},
		"dns":{"servers":[{"address":"h2c://%s/dns-query","timeoutMs":8000,"serveStale":true,"serveExpiredTTL":3600}]}}`, host, linkPort, id, clientStream, dohServer(t)))
	if err != nil {
		t.Fatal(err)
	}
	inst := startCore(t, client).inst
	dest, err := xnet.ParseDestination("tcp:" + echo.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return l, func() net.Conn {
		conn, err := core.Dial(context.Background(), inst.Instance, dest)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}, inst.dns
}

func echoes(conn net.Conn) bool {
	got := make(chan bool, 1)
	go func() {
		_, _ = conn.Write([]byte("hello"))
		buf := make([]byte, 5)
		_, err := io.ReadFull(conn, buf)
		got <- err == nil && string(buf) == "hello"
	}()
	select {
	case ok := <-got:
		return ok
	case <-time.After(time.Second):
		return false
	}
}

// A router that restarts leaves this machine's address as it is, so only DNS can tell.
func TestLookupsSurviveADeadProxyConnection(t *testing.T) {
	needsRetryPatch(t)
	l, dial, d := sharedProxy(t)
	if err := lookup(d, "before.test"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	l.die()
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			if err := lookup(d, fmt.Sprintf("n%d.test", i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if !echoes(dial()) {
		t.Error("the proxy still doesn't work")
	}
}

func TestProxyRecoversWhenTheNetworkChanges(t *testing.T) {
	change := fakeAddrs(t, "192.168.1.5/24")
	l, dial, _ := sharedProxy(t)
	if !echoes(dial()) || !echoes(dial()) {
		t.Fatal("the proxy doesn't work")
	}
	if n := l.opened(); n != 1 {
		t.Fatalf("%d connections to the server, want a shared one", n)
	}
	l.die()
	if echoes(dial()) {
		t.Fatal("the shared connection isn't dead")
	}
	change("10.0.0.8/24")
	waitUntil(t, "the proxy to work on the new network", func() bool { return echoes(dial()) })
}

func TestReconnectingKeepsConnectionsThatWork(t *testing.T) {
	change := fakeAddrs(t, "192.168.1.5/24", "192.168.7.9/24")
	l, dial, _ := sharedProxy(t)
	held := dial()
	if !echoes(held) {
		t.Fatal("the proxy doesn't work")
	}
	change("192.168.1.5/24")
	waitUntil(t, "new connections to start afresh", func() bool { return echoes(dial()) && l.opened() == 2 })
	if !echoes(held) {
		t.Fatal("reconnecting cut a connection that worked")
	}
}

func BenchmarkReconnect(b *testing.B) {
	var outs []string
	for i := range 2000 {
		outs = append(outs, fmt.Sprintf(`{"tag":"p%d","protocol":"vless","settings":{"vnext":[{"address":"192.0.2.1","port":443,
			"users":[{"id":"4f3a4a0e-7c5b-4c39-9f2e-0d6f7f0f7a11","encryption":"none"}]}]},"streamSettings":{"network":"grpc","security":"tls","grpcSettings":{"serviceName":"s"}}}`, i))
	}
	p, err := ParseProfile([]byte(`{"inbounds":[],"outbounds":[` + strings.Join(outs, ",") + `],"routing":{"rules":[]}}`))
	if err != nil {
		b.Fatal(err)
	}
	c := New("")
	if err := c.Apply(context.Background(), p); err != nil {
		b.Fatal(err)
	}
	defer c.Close()
	for b.Loop() {
		c.reconnect(c.inst, networkChanged, nil)
	}
}

func TestOnlyALostAddressIsANetworkChange(t *testing.T) {
	tunnel := tunnelPrefixes([]item{
		{JSON: []byte(`{"protocol":"socks"}`)},
		{JSON: []byte(`{"protocol":"tun","settings":{"gateway":["10.10.20.1/24","fd00::1/64"]}}`)},
	})
	addrs := func(list ...string) []netip.Addr {
		var all []net.Addr
		for _, a := range list {
			ip, network, err := net.ParseCIDR(a)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, &net.IPNet{IP: ip, Mask: network.Mask})
		}
		return usableAddrs(all, tunnel)
	}
	wifi := addrs("127.0.0.1/8", "fe80::1/64", "192.168.1.5/24")
	for name, tt := range map[string]struct {
		now  []netip.Addr
		lost bool
	}{
		"nothing":            {addrs("192.168.1.5/24"), false},
		"the tunnel started": {addrs("192.168.1.5/24", "10.10.20.2/24", "fd00::2/64"), false},
		"a cable plugged in": {addrs("192.168.1.5/24", "192.168.7.9/24"), false},
		"another network":    {addrs("10.0.0.8/24"), true},
		"no network":         {nil, true},
	} {
		if got := lostAddr(wifi, tt.now); got != tt.lost {
			t.Errorf("%s: changed = %v, want %v", name, got, tt.lost)
		}
	}
	if lostAddr(addrs("192.168.1.5/24", "10.10.20.2/24"), wifi) {
		t.Error("turning the tunnel off counts as a network change")
	}
	if lostAddr(addrs("192.168.1.5/24", HoldAddress), wifi) {
		t.Error("the end of an update's hold counts as a network change")
	}
}

package xray

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mdns "github.com/miekg/dns"
	dns "github.com/xtls/xray-core/app/dns/types"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/core"
)

// link carries TCP to a server. After die, the connections it has go silent without
// closing, as they do when the network under them changes; new ones work.
type link struct {
	addr string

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
			p.mu.Lock()
			p.conns = append(p.conns, dead)
			p.mu.Unlock()
			go carry(out, in, dead)
			go carry(in, out, dead)
		}
	}()
	return p
}

func carry(to, from net.Conn, dead *atomic.Bool) {
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if dead.Load() {
			if err != nil {
				return
			}
			continue
		}
		if n > 0 {
			_, _ = to.Write(buf[:n])
		}
		if err != nil {
			to.Close()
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
func dohServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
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
		answer.Answer = []mdns.RR{&mdns.A{
			Hdr: mdns.RR_Header{Name: name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 60},
			A:   net.IPv4(192, 0, 2, 7),
		}}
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
		"dns":{"servers":[{"address":"h2c://` + addr + `/dns-query"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func lookup(d *liveDNS, name string) error {
	_, _, err := d.LookupIP(context.Background(), name, dns.IPOption{IPv4Enable: true})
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
			if err := lookup(d, fmt.Sprintf("lost%d.test", i)); err == nil {
				t.Error("a lookup got through a dead connection")
			}
		})
	}
	wg.Wait()
	waitUntil(t, "a lookup to work again", func() bool { return lookup(d, fmt.Sprintf("n%d.test", time.Now().UnixNano())) == nil })
	if took := time.Since(died); took > 12*time.Second {
		t.Fatalf("DNS came back after %s", took)
	}
}

func TestANameThatDoesntAnswerKeepsTheConnection(t *testing.T) {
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
	if d.current.DNS != client || p.opened() != 1 {
		t.Fatalf("a slow name replaced a connection that works (%d opened)", p.opened())
	}
}

func TestSilentLookupsCountOnlyWithinOneSilence(t *testing.T) {
	stalls := make(chan struct{}, 10)
	d := &liveDNS{heard: new(atomic.Int64), stalled: func() { stalls <- struct{}{} }}
	failed := fmt.Errorf("timed out")
	long := time.Now().Add(-4 * time.Second)

	d.checkStall("a", long, nil)
	d.checkStall("b", time.Now(), failed) // refused at once: the server is there
	d.checkStall("a", long, failed)
	d.checkStall("a", long, failed) // the same name again
	for _, qtype := range []uint16{mdns.TypeTXT, mdns.TypeMX} {
		query, err := new(mdns.Msg).SetQuestion("A.", qtype).Pack()
		if err != nil {
			t.Fatal(err)
		}
		d.checkStall(questionName(query), long, failed) // and in a whole message
	}
	d.checkStall(questionName([]byte("short")), long, failed)
	d.heard.Store(time.Now().UnixNano())
	d.checkStall("b", long, failed) // something was heard meanwhile
	select {
	case <-stalls:
		t.Fatal("reported a stall")
	case <-time.After(50 * time.Millisecond):
	}
	d.heard.Store(0)
	d.checkStall("b", long, failed)
	select {
	case <-stalls:
	case <-time.After(time.Second):
		t.Fatal("missed a stall")
	}
}

// sharedProxy starts a proxy server and a core that reaches it through the link. gRPC, like
// XHTTP and QUIC, carries every connection over a shared one. dial opens a connection to an
// echo server through the proxy.
func sharedProxy(t *testing.T) (l *link, dial func() net.Conn) {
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
		"streamSettings":{"network":"grpc","grpcSettings":{"serviceName":"s"}}}`, port, id),
		`{"tag":"direct","protocol":"freedom","settings":{"finalRules":[{"action":"allow"}]}}`, ""))
	l = newLink(t, fmt.Sprintf("127.0.0.1:%d", port))
	host, linkPort, _ := net.SplitHostPort(l.addr)
	inst := startCore(t, profile(t, "", fmt.Sprintf(`{"tag":"proxy","protocol":"vless","settings":{"vnext":[{"address":%q,"port":%s,
		"users":[{"id":%q,"encryption":"none"}]}]},"streamSettings":{"network":"grpc","grpcSettings":{"serviceName":"s"}}}`, host, linkPort, id), "")).inst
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
	}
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

func TestProxyRecoversWhenTheNetworkChanges(t *testing.T) {
	change := fakeAddrs(t, "192.168.1.5/24")
	l, dial := sharedProxy(t)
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
	l, dial := sharedProxy(t)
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
		c.reconnect(c.inst, networkChanged, "benchmark")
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
}

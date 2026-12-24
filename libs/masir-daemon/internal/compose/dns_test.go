package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	"github.com/miekg/dns"
	xdns "github.com/xtls/xray-core/app/dns/types"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf/serial"
)

// Exercise the composed policy with real Xray DNS clients. Only the upstream
// transports are replaced, so the test needs neither Internet access nor TLS.
func TestDNSIPv4OnlyAndBootstrapIsolation(t *testing.T) {
	primary := dnsTestServer(t, "192.0.2.1", "no-answer.test.")
	bootstrap := dnsTestServer(t, "192.0.2.2", "")
	st := testState(t)
	out, _ := build(t, Input{State: st, Active: json.RawMessage(activeOut)})
	var raw map[string]any
	if err := json.Unmarshal(out.Config, &raw); err != nil {
		t.Fatal(err)
	}
	for _, item := range raw["dns"].(map[string]any)["servers"].([]any) {
		server := item.(map[string]any)
		addr := primary
		if server["tag"] == "dns-bootstrap" {
			addr = bootstrap
		}
		server["address"] = addr.IP.String()
		server["port"] = addr.Port
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := serial.LoadJSONConfig(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	resolver := inst.DNS
	for _, tc := range []struct {
		domain string
		wantA  string
	}{
		{"ordinary.test", "192.0.2.1"},
		{"active.example.com", "192.0.2.2"},
		{"no-answer.test", ""},
	} {
		t.Run(tc.domain, func(t *testing.T) {
			ips, _, err := resolver.LookupIP(context.Background(), tc.domain, xdns.IPOption{IPv4Enable: true})
			if tc.wantA == "" {
				if len(ips) != 0 || err == nil {
					t.Errorf("ordinary A query fell back to bootstrap: ips=%v, err=%v", ips, err)
				}
			} else if err != nil || len(ips) != 1 || ips[0].String() != tc.wantA {
				t.Errorf("A query: ips=%v, err=%v; want %s", ips, err, tc.wantA)
			}
			ips, _, err = resolver.LookupIP(context.Background(), tc.domain, xdns.IPOption{IPv6Enable: true})
			if len(ips) != 0 || err == nil {
				t.Errorf("AAAA query: ips=%v, err=%v; want no addresses", ips, err)
			}
		})
	}
}

// connectProxy is an HTTP proxy that takes every connection to addr.
func connectProxy(t *testing.T, addr string) *net.TCPAddr {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		up, err := net.Dial("tcp", addr)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer up.Close()
		w.WriteHeader(http.StatusOK)
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		go func() { _, _ = io.Copy(up, buffered); _ = up.Close() }()
		_, _ = io.Copy(conn, up)
	}))
	t.Cleanup(proxy.Close)
	return proxy.Listener.Addr().(*net.TCPAddr)
}

// Send real queries to dns-out. The DoH server is a documentation address nothing answers
// on, and the selected server takes every connection to a local one, so an answer proves the query went
// over DoH and through the selection.
func TestOtherDNSQueriesUseDoHThroughTheSelectedServer(t *testing.T) {
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("needs patches/xray-dns-doh-queries.patch: run through scripts/with-xray.sh")
	}
	var mu sync.Mutex
	seen := map[uint16]int{}
	var fail atomic.Bool
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		q := new(dns.Msg)
		if err := q.Unpack(raw); err != nil || q.Id != 0 || r.URL.Path != "/dns-query" || fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		mu.Lock()
		seen[q.Question[0].Qtype]++
		mu.Unlock()
		a := new(dns.Msg)
		a.SetReply(q)
		hdr := dns.RR_Header{Name: q.Question[0].Name, Rrtype: q.Question[0].Qtype, Class: dns.ClassINET, Ttl: 60}
		switch hdr.Rrtype {
		case dns.TypeSRV:
			a.Answer = []dns.RR{&dns.SRV{Hdr: hdr, Port: 7844, Target: "region1.test."}, &dns.SRV{Hdr: hdr, Port: 7844, Target: "region2.test."}}
		case dns.TypeTXT: // too big for a plain UDP answer
			for range 5 {
				a.Answer = append(a.Answer, &dns.TXT{Hdr: hdr, Txt: []string{strings.Repeat("x", 200)}})
			}
		case dns.TypeNULL: // too big for one of Xray's buffers
			for range 60 {
				a.Answer = append(a.Answer, &dns.TXT{Hdr: dns.RR_Header{Name: hdr.Name, Rrtype: dns.TypeTXT, Class: dns.ClassINET}, Txt: []string{strings.Repeat("x", 250)}})
			}
		case dns.TypeMX:
			a.Rcode = dns.RcodeNameError
		}
		packed, _ := a.Pack()
		_, _ = w.Write(packed)
	}))
	upstream.Config.Protocols = new(http.Protocols)
	upstream.Config.Protocols.SetUnencryptedHTTP2(true)
	upstream.Start()
	t.Cleanup(upstream.Close)

	server := connectProxy(t, upstream.Listener.Addr().String())
	selected := json.RawMessage(fmt.Sprintf(`{"tag":"member","protocol":"http","settings":{"servers":[{"address":%q,"port":%d}]}}`, server.IP, server.Port))
	run := func(t *testing.T, profile *subs.OutboundProfile) *xray.Core {
		t.Helper()
		st := testState(t)
		st.Settings.DoHDNS = "h2c://192.0.2.53/dns-query" // DoH without TLS
		st.Settings.Fallback = store.FallbackDirect       // the routing mode must not matter
		out, _ := build(t, Input{State: st, Active: selected, ActiveProfile: profile})
		p, err := xray.ParseProfile(out.Config)
		if err != nil {
			t.Fatal(err)
		}
		e := xray.New("")
		t.Cleanup(func() { _ = e.Close() })
		if err := e.Apply(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		return e
	}
	ask := func(t *testing.T, inst *xray.Core, network string, qtype uint16) *dns.Msg {
		t.Helper()
		conn, err := inst.Dial(context.Background(), network, "10.10.20.2:53")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		stream := &dns.Conn{Conn: conn} // adds TCP's length prefix
		q := new(dns.Msg)
		q.SetQuestion("site.test.", qtype)
		if network == "tcp" {
			err = stream.WriteMsg(q)
		} else if raw, perr := q.Pack(); perr != nil {
			err = perr
		} else {
			_, err = conn.Write(raw)
		}
		if err != nil {
			t.Fatal(err)
		}
		type result struct {
			msg *dns.Msg
			err error
		}
		done := make(chan result, 1)
		go func() {
			if network == "tcp" {
				msg, err := stream.ReadMsg()
				done <- result{msg, err}
				return
			}
			b := make([]byte, 4096)
			n, err := conn.Read(b)
			r := result{msg: new(dns.Msg), err: err}
			if err == nil {
				r.err = r.msg.Unpack(b[:n])
			}
			done <- r
		}()
		select {
		case r := <-done:
			if r.err != nil {
				t.Fatal(r.err)
			}
			if r.msg.Id != q.Id {
				t.Fatalf("answer %d to query %d", r.msg.Id, q.Id)
			}
			return r.msg
		case <-time.After(5 * time.Second):
			t.Fatal("no answer: the query did not go through the selected server")
			return nil
		}
	}

	balanced := &subs.OutboundProfile{
		Outbounds: []json.RawMessage{selected},
		Routing:   json.RawMessage(`{"rules":[{"network":"tcp,udp","balancerTag":"pool"}],"balancers":[{"tag":"pool","selector":["member"]}]}`),
	}
	for name, profile := range map[string]*subs.OutboundProfile{"server": nil, "balancer": balanced} {
		t.Run(name, func(t *testing.T) {
			inst := run(t, profile)
			for _, network := range []string{"udp", "tcp"} {
				r := ask(t, inst, network, dns.TypeSRV)
				if len(r.Answer) != 2 || r.Answer[0].(*dns.SRV).Target != "region1.test." {
					t.Fatalf("SRV answer over %s = %v", network, r)
				}
			}
			if r := ask(t, inst, "udp", dns.TypeMX); r.Rcode != dns.RcodeNameError {
				t.Fatalf("a name that doesn't exist = %v", r)
			}
			if r := ask(t, inst, "tcp", dns.TypeTXT); r.Truncated || len(r.Answer) != 5 {
				t.Fatalf("TXT answer over tcp = %v", r)
			}
			if r := ask(t, inst, "udp", dns.TypeTXT); !r.Truncated || len(r.Answer) != 0 {
				t.Fatalf("TXT answer over udp = %v, want a truncated one", r)
			}
			if r := ask(t, inst, "tcp", dns.TypeNULL); len(r.Answer) != 60 {
				t.Fatalf("large answer over tcp has %d records", len(r.Answer))
			}
			for _, qtype := range []uint16{dns.TypeHTTPS, dns.TypeSVCB} {
				if r := ask(t, inst, "udp", qtype); r.Rcode != dns.RcodeSuccess || len(r.Answer) != 0 {
					t.Fatalf("%s answer = %v, want an empty one", dns.TypeToString[qtype], r)
				}
			}
			// A failure is reported at once instead of leaving the app to time out.
			fail.Store(true)
			defer fail.Store(false)
			if r := ask(t, inst, "udp", dns.TypeSRV); r.Rcode != dns.RcodeServerFailure || len(r.Question) != 1 {
				t.Fatalf("answer when the DoH server fails = %v", r)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if seen[dns.TypeSRV] != 4 || seen[dns.TypeHTTPS]+seen[dns.TypeSVCB] != 0 {
		t.Fatalf("queries that left = %v, want four SRV and no HTTPS or SVCB", seen)
	}
}

func dnsTestServer(t *testing.T, ipv4, emptyDomain string) *net.UDPAddr {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	server := &dns.Server{
		PacketConn:        pc,
		NotifyStartedFunc: func() { close(started) },
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
			r := new(dns.Msg)
			r.SetReply(q)
			for _, question := range q.Question {
				if question.Name == emptyDomain {
					continue
				}
				h := dns.RR_Header{Name: question.Name, Rrtype: question.Qtype, Class: dns.ClassINET, Ttl: 60}
				switch question.Qtype {
				case dns.TypeA:
					r.Answer = append(r.Answer, &dns.A{Hdr: h, A: net.ParseIP(ipv4)})
				case dns.TypeAAAA:
					r.Answer = append(r.Answer, &dns.AAAA{Hdr: h, AAAA: net.ParseIP("2001:db8::1")})
				}
			}
			_ = w.WriteMsg(r)
		}),
	}
	go func() { _ = server.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = server.Shutdown() })
	return pc.LocalAddr().(*net.UDPAddr)
}

package localdns

import (
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func startTestUpstream(t *testing.T, answer string) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := pc.LocalAddr().String()
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(r)
		if len(r.Question) == 1 && r.Question[0].Qtype == dns.TypeA {
			resp.Answer = append(resp.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP(answer),
			})
		}
		_ = w.WriteMsg(resp)
	})
	srv := &dns.Server{PacketConn: pc, Handler: handler}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	return addr
}

// freeAddress is a loopback address with a port that is free for both UDP and TCP.
func freeAddress(t *testing.T) string {
	t.Helper()
	for range 50 {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := pc.LocalAddr().String()
		pc.Close()
		if Check(addr) == nil {
			return addr
		}
	}
	t.Fatal("no port is free for both UDP and TCP")
	return ""
}

func TestForwardingAndShutdown(t *testing.T) {
	upstream := startTestUpstream(t, "192.0.2.7")
	listen := freeAddress(t)
	s, err := Start(listen, upstream, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := &dns.Client{Net: "udp"}
	req := new(dns.Msg)
	req.SetQuestion("example.test.", dns.TypeA)
	resp, _, err := c.Exchange(req, listen)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Answer) != 1 {
		t.Fatalf("answers = %v", resp.Answer)
	}
	if a, ok := resp.Answer[0].(*dns.A); !ok || a.A.String() != "192.0.2.7" {
		t.Fatalf("answer = %v", resp.Answer)
	}
	// TCP listener is on the same port and works too.
	tc := &dns.Client{Net: "tcp"}
	resp, _, err = tc.Exchange(req, listen)
	if err != nil || len(resp.Answer) != 1 {
		t.Fatalf("tcp exchange: %v %v", resp, err)
	}
}

func TestUpstreamFailureReturnsServfail(t *testing.T) {
	// Pick a port that is closed so forwarding fails.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	upstream := pc.LocalAddr().String()
	pc.Close()
	listen := freeAddress(t)
	s, err := Start(listen, upstream, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Windows doesn't report the closed port, so the lookup takes all the time it has.
	c := &dns.Client{Net: "udp", Timeout: lookupTimeout + 2*time.Second}
	req := new(dns.Msg)
	req.SetQuestion("example.test.", dns.TypeA)
	resp, _, err := c.Exchange(req, listen)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Rcode != dns.RcodeServerFailure {
		t.Fatalf("rcode = %v, want SERVFAIL", resp.Rcode)
	}
}

func TestCheckReportsBusyPort(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if err := Check(pc.LocalAddr().String()); err == nil {
		t.Fatal("Check succeeded on an occupied UDP port")
	}
}

func TestImmediateCloseReleasesPort(t *testing.T) {
	upstream := startTestUpstream(t, "192.0.2.7")
	listen := freeAddress(t)
	s, err := Start(listen, upstream, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Check(listen); err != nil {
		t.Fatalf("port still bound after immediate Close: %v", err)
	}
}

func TestForwardingNonAddressTypes(t *testing.T) {
	seen := make(chan dns.Question, 8)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	upstream := pc.LocalAddr().String()
	up := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		for _, q := range r.Question {
			seen <- q
		}
		resp := new(dns.Msg)
		resp.SetReply(r)
		_ = w.WriteMsg(resp)
	})}
	go func() { _ = up.ActivateAndServe() }()
	t.Cleanup(func() { _ = up.Shutdown() })

	listen := freeAddress(t)
	s, err := Start(listen, upstream, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := &dns.Client{Net: "udp"}
	for _, qtype := range []uint16{dns.TypeTXT, dns.TypeMX, dns.TypeHTTPS, dns.TypeSVCB} {
		req := new(dns.Msg)
		req.SetQuestion("example.test.", qtype)
		resp, _, err := c.Exchange(req, listen)
		if err != nil {
			t.Fatalf("qtype %d: %v", qtype, err)
		}
		if len(resp.Question) != 1 || resp.Question[0].Qtype != qtype {
			t.Fatalf("qtype %d reply question = %v", qtype, resp.Question)
		}
		select {
		case got := <-seen:
			if got.Qtype != qtype {
				t.Fatalf("upstream saw qtype %d, want %d", got.Qtype, qtype)
			}
		default:
			t.Fatalf("upstream did not see qtype %d", qtype)
		}
	}
}

func TestEndpoint(t *testing.T) {
	got, err := Endpoint("10.10.20.1/24")
	if err != nil || got != "10.10.20.2:53" {
		t.Fatalf("Endpoint = %q, %v", got, err)
	}
	// A /30 is the smallest network with room for both, and the default.
	got, err = Endpoint("198.18.0.1/30")
	if err != nil || got != "198.18.0.2:53" {
		t.Fatalf("Endpoint of a /30 = %q, %v", got, err)
	}
	if _, err := Endpoint("10.10.20.1/32"); err == nil {
		t.Fatal("expected error for /32 gateway")
	}
}

// Turning masir off closes the resolver, and must not wait for a lookup that a slow proxy
// server has not answered.
func TestCloseDoesNotWaitForALookup(t *testing.T) {
	for _, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			asked := make(chan struct{}, 1)
			upstream, err := net.ListenPacket("udp", "127.0.0.1:0") // never answers
			if err != nil {
				t.Fatal(err)
			}
			defer upstream.Close()
			go func() {
				if _, _, err := upstream.ReadFrom(make([]byte, 512)); err == nil {
					asked <- struct{}{}
				}
			}()
			listen := freeAddress(t)
			s, err := Start(listen, upstream.LocalAddr().String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := dns.Dial(network, listen)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.WriteMsg(new(dns.Msg).SetQuestion("example.test.", dns.TypeA)); err != nil {
				t.Fatal(err)
			}
			<-asked
			start := time.Now()
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Fatalf("close waited %v for a lookup", took)
			}
		})
	}
}

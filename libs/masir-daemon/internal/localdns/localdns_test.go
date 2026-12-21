package localdns

import (
	"net"
	"testing"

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

func TestForwardingAndShutdown(t *testing.T) {
	upstream := startTestUpstream(t, "192.0.2.7")
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := pc.LocalAddr().String()
	pc.Close()
	s, err := Start(listen, upstream)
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
	pc, err = net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := pc.LocalAddr().String()
	pc.Close()
	s, err := Start(listen, upstream)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := &dns.Client{Net: "udp", Timeout: 7e9}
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

func TestEndpoint(t *testing.T) {
	got, err := Endpoint("10.10.20.1/24")
	if err != nil || got != "10.10.20.2:53" {
		t.Fatalf("Endpoint = %q, %v", got, err)
	}
	if _, err := Endpoint("10.10.20.1/32"); err == nil {
		t.Fatal("expected error for /32 gateway")
	}
}

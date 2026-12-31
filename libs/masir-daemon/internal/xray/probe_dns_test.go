package xray

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/localdns"
	mdns "github.com/miekg/dns"
)

// startDNS serves DNS over UDP on a free loopback port and returns its address.
func startDNS(t *testing.T, answer mdns.HandlerFunc) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	server := &mdns.Server{PacketConn: conn, Handler: answer, NotifyStartedFunc: func() { close(ready) }}
	go func() { _ = server.ActivateAndServe() }()
	<-ready
	t.Cleanup(func() { _ = server.Shutdown() })
	return conn.LocalAddr().String()
}

func TestProbeDNSServers(t *testing.T) {
	got := probeDNSServers([]string{"1.1.1.1", "2606:4700::1111", localdns.Address(), "router.example", "192.0.2.1:5353"})
	want := []string{"1.1.1.1:53", "[2606:4700::1111]:53", "192.0.2.1:5353"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestProbeDNSMovesOnFromAServerThatDoesNotAnswer(t *testing.T) {
	var ignored atomic.Int32
	silent := startDNS(t, func(mdns.ResponseWriter, *mdns.Msg) { ignored.Add(1) })
	replies := func(code int) string {
		return startDNS(t, func(w mdns.ResponseWriter, q *mdns.Msg) { _ = w.WriteMsg(new(mdns.Msg).SetRcode(q, code)) })
	}
	failing, refusing := replies(mdns.RcodeServerFailure), replies(mdns.RcodeRefused)
	unknown, working := replies(mdns.RcodeNameError), replies(mdns.RcodeSuccess)
	var dial func(context.Context, string, string) (net.Conn, error)
	ask := func(want string, answered bool) {
		t.Helper()
		// The address is what Go read from the system, which leads into the tunnel.
		conn, err := dial(context.Background(), "udp", localdns.ListenAddress())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, ok := conn.(net.PacketConn); !ok {
			t.Fatal("Go would speak DNS over TCP on this connection")
		}
		if got := conn.RemoteAddr().String(); got != want {
			t.Fatalf("asked %s, want %s", got, want)
		}
		query, _ := new(mdns.Msg).SetQuestion("example.com.", mdns.TypeA).Pack()
		if _, err := conn.Write(query); err != nil {
			t.Fatal(err)
		}
		wait := 5 * time.Second
		if !answered {
			wait = 100 * time.Millisecond
		}
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		if _, err := conn.Read(make([]byte, 512)); (err == nil) != answered {
			t.Fatalf("read: %v", err)
		}
	}
	dial = probeDNSDialer([]string{silent, failing, refusing, working})
	ask(silent, false)
	ask(failing, true)
	ask(refusing, true)
	ask(working, true)
	ask(working, true) // and stays there

	dial = probeDNSDialer([]string{unknown, working})
	ask(unknown, true)
	ask(unknown, true) // that a name doesn't exist is an answer
}

func TestProbeDNSNeverFallsBackToTheSystem(t *testing.T) {
	if _, err := probeDNSDialer(nil)(context.Background(), "udp", "127.0.0.1:53"); !errors.Is(err, errNoProbeDNS) {
		t.Fatalf("got %v", err)
	}
}

func TestTunNameThatXrayPicked(t *testing.T) {
	c := New("")
	if got := c.TunName(); got != "" {
		t.Fatalf("name without Xray: %q", got)
	}
	for _, tc := range []struct{ settings, want string }{{`{"mtu":1500}`, ""}, {`{"name":"utun77"}`, "utun77"}} {
		p, err := ParseProfile([]byte(`{"inbounds":[{"tag":"tun-in","protocol":"tun","settings":` + tc.settings + `}],"outbounds":[{"tag":"direct","protocol":"freedom"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Prepare(p); err != nil { // builds it without opening a TUN
			t.Fatal(err)
		}
		c.inst = c.standby.inst
		got := c.TunName()
		c.inst = nil
		if got == "" || tc.want != "" && got != tc.want {
			t.Errorf("%s: got %q", tc.settings, got)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

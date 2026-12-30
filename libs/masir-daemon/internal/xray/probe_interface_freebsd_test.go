package xray

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	mdns "github.com/miekg/dns"
	"golang.org/x/sys/unix"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

// answers is a web server on listen that counts what it is asked.
func answers(t *testing.T, listen string) (port string, asked *atomic.Int32) {
	t.Helper()
	asked = new(atomic.Int32)
	l, err := net.Listen("tcp", listen+":0")
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	s.Listener.Close()
	s.Listener = l
	s.Start()
	t.Cleanup(s.Close)
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return port, asked
}

// lo0 stands in for the TUN: a probe only has to know that it is there.
func throughTun() string { return "lo0" }

// The way to this computer's own address is only in the system's routing table, which has
// the TUN's routes too. A probe that got there would use those as well.
func TestProbeSocketsLeaveTheSystemsRoutingTable(t *testing.T) {
	if n, err := unix.SysctlUint32("net.fibs"); err != nil || n <= systemdns.EscapeFIB {
		t.Skip("there is no second routing table")
	}
	own := ""
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			own = n.IP.String()
		}
	}
	if own == "" {
		t.Skip("only loopback addresses")
	}
	port, asked := answers(t, own)
	options := LatencyOptions{URL: "http://" + own + ":" + port, Attempts: 1, Timeout: time.Second}
	config := []byte(`{"outbounds":[{"protocol":"freedom"}]}`)
	if _, err := MeasureDelay(t.Context(), config, options); err != nil || asked.Load() != 1 {
		t.Fatalf("without a TUN: %v", err)
	}
	options.CurrentTunName = throughTun
	if _, err := MeasureDelay(t.Context(), config, options); err == nil || asked.Load() != 1 {
		t.Fatalf("with one: the probe used the system's routes (%v)", err)
	}
}

// The system's resolver is the TUN itself.
func TestProbeLooksNamesUpOutsideTheTun(t *testing.T) {
	port, _ := answers(t, "127.0.0.1")
	var queries atomic.Int32
	server := startDNS(t, func(w mdns.ResponseWriter, q *mdns.Msg) {
		queries.Add(1)
		answer := new(mdns.Msg).SetReply(q)
		if q.Question[0].Qtype == mdns.TypeA {
			rr, _ := mdns.NewRR(q.Question[0].Name + " 60 IN A 127.0.0.1")
			answer.Answer = append(answer.Answer, rr)
		}
		_ = w.WriteMsg(answer)
	})
	for name, outbound := range map[string]string{
		"Go resolver":   `{"protocol":"freedom"}`,
		"Xray resolver": `{"protocol":"freedom","streamSettings":{"sockopt":{"domainStrategy":"ForceIPv4"}}}`,
	} {
		queries.Store(0)
		_, err := MeasureDelay(t.Context(), []byte(`{"outbounds":[`+outbound+`]}`), LatencyOptions{
			URL: "http://server.masir-probe.invalid:" + port, Attempts: 1, CurrentTunName: throughTun, DNSServers: []string{server},
		})
		if err != nil || queries.Load() == 0 {
			t.Errorf("%s: %d queries, %v", name, queries.Load(), err)
		}
	}
}

func TestProbeStartsOverWhenTheTunIsGone(t *testing.T) {
	port, _ := answers(t, "127.0.0.1")
	asked := 0
	_, err := MeasureDelay(t.Context(), []byte(`{"outbounds":[{"protocol":"freedom"}]}`), LatencyOptions{
		URL: "http://127.0.0.1:" + port, Attempts: 1, CurrentTunName: func() string {
			if asked++; asked == 1 {
				return "masir-absent"
			}
			return ""
		},
	})
	if err != nil || asked != 2 {
		t.Fatalf("asked %d times, %v", asked, err)
	}
}

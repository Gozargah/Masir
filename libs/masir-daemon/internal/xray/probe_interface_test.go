//go:build darwin || windows

package xray

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	mdns "github.com/miekg/dns"
	"github.com/xtls/xray-core/proxy/tun"
)

func TestPreparedProbeBindingAvailable(t *testing.T) {
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("stock dependency build")
	}
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Fatal("prepared dependency is missing the socket binding API")
	}
}

func TestProbeRetriesWhenTunDisappears(t *testing.T) {
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Skip("stock dependency build")
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer target.Close()
	snapshots := 0
	_, err := MeasureDelay(context.Background(), []byte(`{"outbounds":[{"protocol":"freedom"}]}`), LatencyOptions{
		URL: target.URL, Attempts: 1, CurrentTunName: func() string {
			snapshots++
			if snapshots == 1 {
				return "masir-test-interface-that-does-not-exist"
			}
			return ""
		},
	})
	if err != nil || snapshots != 2 {
		t.Fatalf("expected successful retry without TUN, snapshots=%d err=%v", snapshots, err)
	}
}

func TestProbeRetriesWhenTunRecreatedWithSameName(t *testing.T) {
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Skip("stock dependency build")
	}
	snapshots := 0
	_, err := MeasureDelay(context.Background(), []byte(`{"outbounds":[{"protocol":"freedom"}]}`), LatencyOptions{
		URL: "http://127.0.0.1:1", Attempts: 1, CurrentTunName: func() string {
			snapshots++
			return "masir-test-interface-that-does-not-exist"
		},
	})
	if !errors.Is(err, errProbeTunMissing) || snapshots != 2 {
		t.Fatalf("expected same-name retry to stop after two snapshots, snapshots=%d err=%v", snapshots, err)
	}
}

func TestProbeMeasuresAgainWhenTunStarts(t *testing.T) {
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Skip("stock dependency build")
	}
	var requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	snapshots := 0
	_, err := MeasureDelay(context.Background(), []byte(`{"outbounds":[{"protocol":"freedom"}]}`), LatencyOptions{
		URL: target.URL, Attempts: 1, CurrentTunName: func() string {
			if snapshots++; snapshots == 1 {
				return ""
			}
			return loopbackName(t)
		},
	})
	if err != nil || requests.Load() != 2 {
		t.Fatalf("want a second measurement outside the new TUN, got %d requests, err=%v", requests.Load(), err)
	}
}

// loopbackName stands in for a TUN: it is there on every system, and excluding it doesn't
// matter to connections that aren't bound, as those to loopback.
func loopbackName(t *testing.T) string {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			return iface.Name
		}
	}
	t.Fatal("no loopback interface")
	return ""
}

// The system's resolver answers through the TUN, so a probe may not use it. The name here
// exists only on the server the settings name.
func TestProbeLooksNamesUpOutsideTheTun(t *testing.T) {
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Skip("stock dependency build")
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer target.Close()
	url := strings.Replace(target.URL, "127.0.0.1", "server.masir-probe.invalid", 1)

	for name, outbound := range map[string]string{
		"Go resolver":   `{"protocol":"freedom"}`,
		"Xray resolver": `{"protocol":"freedom","streamSettings":{"sockopt":{"domainStrategy":"ForceIPv4"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			server := startDNS(t, func(w mdns.ResponseWriter, q *mdns.Msg) {
				asked.Add(1)
				answer := new(mdns.Msg).SetReply(q)
				if q.Question[0].Qtype == mdns.TypeA {
					rr, _ := mdns.NewRR(q.Question[0].Name + " 60 IN A 127.0.0.1")
					answer.Answer = append(answer.Answer, rr)
				}
				_ = w.WriteMsg(answer)
			})
			_, err := MeasureDelay(context.Background(), []byte(`{"outbounds":[`+outbound+`]}`), LatencyOptions{
				URL: url, Attempts: 1, CurrentTunName: func() string { return loopbackName(t) }, DNSServers: []string{server},
			})
			if err != nil || asked.Load() == 0 {
				t.Fatalf("queries=%d err=%v", asked.Load(), err)
			}
		})
	}
}

type fakeBinder struct {
	excluded int
	bound    []int
}

func (f *fakeBinder) SetExcludedTunIndex(index int) { f.excluded = index }
func (f *fakeBinder) BindSocket(string, string, syscall.RawConn) error {
	f.bound = append(f.bound, f.excluded)
	return nil
}

func TestProbeFollowsARecreatedTun(t *testing.T) {
	binder := new(fakeBinder)
	index, lookupErr, gone := 7, error(nil), 0
	bind := bindOutside("tun", binder, func(string) (int, error) { return index, lookupErr }, func() { gone++ })
	dial := func() error { return bind("tcp4", "192.0.2.1:443", nil) }

	if err := dial(); err != nil {
		t.Fatal(err)
	}
	index = 9 // the same name on a new interface
	if err := dial(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(binder.bound, []int{7, 9}) || gone != 0 {
		t.Fatalf("excluded %v, gone %d", binder.bound, gone)
	}

	lookupErr = errors.New("cannot list interfaces")
	if err := dial(); err == nil || gone != 0 {
		t.Fatalf("err=%v gone=%d", err, gone)
	}
	lookupErr = errProbeTunMissing
	if err := dial(); !errors.Is(err, errProbeTunMissing) || gone != 1 {
		t.Fatalf("err=%v gone=%d", err, gone)
	}
	if len(binder.bound) != 2 {
		t.Fatal("bound a socket without knowing which interface is the TUN")
	}
}

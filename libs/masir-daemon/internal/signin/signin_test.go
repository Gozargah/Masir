package signin

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/localdns"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
	"github.com/miekg/dns"
)

const listed = "check.test."

// party is a side that can be asked: the tunnel, or a DNS server of the network.
type party struct {
	after time.Duration // when it answers
	rcode int
	addrs []string
	err   error
}

func (p party) answer(ctx context.Context, req *dns.Msg) (*dns.Msg, error) {
	select {
	case <-time.After(p.after):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.err != nil {
		return nil, p.err
	}
	msg := new(dns.Msg).SetRcode(req, p.rcode)
	for _, a := range p.addrs {
		msg.Answer = append(msg.Answer, record(req.Question[0].Name, a))
	}
	return msg, nil
}

func record(name, addr string) dns.RR {
	return &dns.A{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 3600}, A: net.ParseIP(addr)}
}

func addrsOf(msg *dns.Msg) (out []string) {
	if msg != nil {
		for _, rr := range msg.Answer {
			out = append(out, rr.(*dns.A).A.String())
		}
	}
	return out
}

var (
	errDead = errors.New("no answer")
	// dead is a tunnel whose server can't be reached. Its lookup fails as late as Xray's.
	dead     = party{after: 8 * time.Second, err: errDead}
	hotel    = party{addrs: []string{"10.0.0.1"}}
	honest   = party{addrs: []string{"203.0.113.9"}}
	nobody   = party{after: time.Hour}
	refused  = party{err: errors.New("network is unreachable")}
	tunnelIP = []string{"198.51.100.7"}
)

func TestWhoAnswersTheCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		query   string // listed unless set
		qtype   uint16 // A unless set
		tunnel  party
		heardAt time.Duration // when the tunnel's DNS sends something; 0 for never
		network []party
		want    []string
		took    time.Duration
		asked   int // servers of the network that saw the question
	}{
		"a working tunnel": {
			tunnel: party{after: 200 * time.Millisecond, addrs: tunnelIP}, heardAt: 100 * time.Millisecond, network: []party{hotel},
			want: tunnelIP, took: 200 * time.Millisecond,
		},
		"a slow tunnel that sends something": {
			tunnel: party{after: 6 * time.Second, addrs: tunnelIP}, heardAt: 2 * time.Second, network: []party{hotel},
			want: tunnelIP, took: 6 * time.Second,
		},
		"a working tunnel that still knows the address": {
			tunnel: party{after: time.Millisecond, addrs: tunnelIP}, network: []party{hotel},
			want: tunnelIP, took: time.Millisecond,
		},
		"a dead tunnel that has an expired address": {
			tunnel: party{after: time.Second, addrs: tunnelIP}, network: []party{hotel},
			want: []string{"10.0.0.1"}, took: patience, asked: 1,
		},
		"an expired address, and the network is silent too": {
			tunnel: party{after: time.Second, addrs: tunnelIP}, network: []party{nobody},
			want: tunnelIP, took: patience + askTime, asked: 1,
		},
		"an expired address, and then the tunnel sends something": {
			tunnel: party{after: time.Second, addrs: tunnelIP}, heardAt: 2 * time.Second, network: []party{hotel},
			want: tunnelIP, took: patience,
		},
		"a captive network": {
			tunnel: dead, network: []party{hotel}, want: []string{"10.0.0.1"}, took: patience, asked: 1,
		},
		"a captive network that tells the true address": {
			tunnel: dead, network: []party{honest}, want: []string{"203.0.113.9"}, took: patience, asked: 1,
		},
		"a server that refuses at once": {
			tunnel: party{after: 100 * time.Millisecond, rcode: dns.RcodeServerFailure}, network: []party{honest},
			want: []string{"203.0.113.9"}, took: 100 * time.Millisecond, asked: 1,
		},
		"the DNS behind the tunnel fails itself": {
			tunnel: party{after: 200 * time.Millisecond, err: errDead}, heardAt: 100 * time.Millisecond, network: []party{hotel},
			took: 200 * time.Millisecond,
		},
		"another name": {
			query: "site.test.", tunnel: dead, network: []party{hotel}, took: dead.after,
		},
		"a name under a listed one": {
			query: "a." + listed, tunnel: dead, network: []party{hotel}, took: dead.after,
		},
		"a whole website's other names": {
			query: "www." + listed, tunnel: dead, network: []party{hotel}, took: dead.after,
		},
		"another type": {
			qtype: dns.TypeAAAA, tunnel: dead, network: []party{hotel}, took: dead.after,
		},
		"the network is silent too": {
			tunnel: dead, network: []party{nobody}, took: dead.after, asked: 1,
		},
		"the tunnel fails after the network did": {
			tunnel: party{after: 2700 * time.Millisecond, err: errDead}, network: []party{refused}, took: 2700 * time.Millisecond, asked: 1,
		},
		"the network has no DNS server": {tunnel: dead, took: dead.after},
		"the network lies with this computer's address": {
			tunnel: dead, network: []party{{addrs: []string{"127.0.0.1", "0.0.0.0"}}}, took: dead.after, asked: 1,
		},
		"the network says the name doesn't exist": {
			tunnel: dead, network: []party{{rcode: dns.RcodeNameError}}, took: dead.after, asked: 1,
		},
		"an IPv6 server where IPv6 is off": {
			tunnel: dead, network: []party{refused, honest}, want: []string{"203.0.113.9"}, took: patience, asked: 2,
		},
		"the tunnel comes back before the network answers": {
			tunnel: party{after: 4 * time.Second, addrs: tunnelIP}, heardAt: 3 * time.Second,
			network: []party{{after: time.Second, addrs: []string{"10.0.0.1"}}},
			want:    tunnelIP, took: 4 * time.Second, asked: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				var mu sync.Mutex
				var asked int
				c := &Check{
					names: []string{listed},
					Silent: func(since time.Time) bool {
						heard := began.Add(tc.heardAt)
						return tc.heardAt == 0 || time.Now().Before(heard) || since.After(heard)
					},
					servers: func(context.Context) ([]systemdns.NetworkServer, error) {
						var list []systemdns.NetworkServer
						for i := range tc.network {
							list = append(list, systemdns.NetworkServer{Addr: netip.AddrPortFrom(netip.IPv4Unspecified(), uint16(i))})
						}
						return list, nil
					},
					ask: func(ctx context.Context, s systemdns.NetworkServer, q *dns.Msg) (*dns.Msg, error) {
						mu.Lock()
						asked++
						mu.Unlock()
						return tc.network[s.Addr.Port()].answer(ctx, q)
					},
				}
				query := tc.query
				if query == "" {
					query = listed
				}
				if tc.qtype == 0 {
					tc.qtype = dns.TypeA
				}
				msg, err := c.Wrap(tc.tunnel.answer)(t.Context(), new(dns.Msg).SetQuestion(query, tc.qtype))
				if got := addrsOf(msg); !slices.Equal(got, tc.want) {
					t.Errorf("answer %v (%v), want %v", got, err, tc.want)
				}
				if tc.want == nil && err == nil {
					t.Error("no error, where the lookup fails without this package")
				}
				if took := time.Since(began); took != tc.took {
					t.Errorf("took %s, want %s", took, tc.took)
				}
				synctest.Wait() // a server whose answer came too late was asked as well
				mu.Lock()
				defer mu.Unlock()
				if asked != tc.asked {
					t.Errorf("%d servers of the network were asked, want %d", asked, tc.asked)
				}
			})
		})
	}
}

// What an app adds to its question stays here, and a network can answer for this name only.
func TestOnlyTheNameLeavesAndOnlyItsAddressesComeBack(t *testing.T) {
	c := &Check{
		names:  []string{listed},
		Silent: func(time.Time) bool { return true },
		servers: func(context.Context) ([]systemdns.NetworkServer, error) {
			return make([]systemdns.NetworkServer, 1), nil
		},
		ask: func(_ context.Context, _ systemdns.NetworkServer, q *dns.Msg) (*dns.Msg, error) {
			if q.IsEdns0() != nil || len(q.Question) != 1 || q.Question[0].Name != listed {
				t.Errorf("the network saw %v", q)
			}
			msg := new(dns.Msg).SetReply(q)
			msg.Answer = []dns.RR{
				&dns.CNAME{Hdr: dns.RR_Header{Name: listed, Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 9999}, Target: "bank.test."},
				record("bank.test.", "203.0.113.9"),
			}
			msg.Extra = []dns.RR{record("bank.test.", "203.0.113.66")}
			return msg, nil
		},
	}
	req := new(dns.Msg).SetQuestion("CHECK.test.", dns.TypeA)
	req.SetEdns0(1232, true)
	msg, err := c.Wrap(party{err: errDead}.answer)(t.Context(), req)
	if err != nil || len(msg.Answer) != 1 || len(msg.Extra) != 0 || msg.Id != req.Id {
		t.Fatalf("answer %v, %v", msg, err)
	}
	if h := msg.Answer[0].Header(); h.Name != "CHECK.test." || h.Ttl != ttl {
		t.Errorf("record %v", msg.Answer[0])
	}
}

func TestOnlyTheListedSystemsHaveAnException(t *testing.T) {
	for goos, list := range names {
		if goos != "darwin" && goos != "linux" && goos != "windows" {
			t.Errorf("%s has names, but its lookups weren't worked out: see docs/captive-portals.md", goos)
		}
		for _, name := range list {
			if name != dns.CanonicalName(name) || !strings.HasSuffix(name, ".") || dns.CountLabel(name) < 2 {
				t.Errorf("%q can't be matched", name)
			}
			if count := len(slices.DeleteFunc(slices.Clone(list), func(n string) bool { return n != name })); count != 1 {
				t.Errorf("%q is there %d times", name, count)
			}
		}
	}
	called := false
	tunnel := func(context.Context, *dns.Msg) (*dns.Msg, error) { called = true; return nil, errDead }
	_, _ = (&Check{}).Wrap(tunnel)(t.Context(), new(dns.Msg).SetQuestion("captive.apple.com.", dns.TypeA))
	if !called {
		t.Error("without a list the lookup didn't go to the tunnel")
	}
}

// loopbackName is lo, lo0 or Loopback Pseudo-Interface 1.
func loopbackName(t *testing.T) string {
	t.Helper()
	all, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range all {
		if i.Flags&net.FlagLoopback != 0 {
			return i.Name
		}
	}
	t.Fatal("no loopback interface")
	return ""
}

// The whole way, over sockets: the system asks Masir's resolver, the tunnel is silent, and a
// server on another interface is asked on a socket of its own.
func TestTheCheckThroughTheResolver(t *testing.T) {
	if len(names[runtime.GOOS]) == 0 {
		t.Skip("no exception on this system")
	}
	loopback := loopbackName(t)
	if runtime.GOOS == "linux" && os.Getuid() != 0 {
		t.Skip("only root can mark a socket")
	}
	listen := func() (net.PacketConn, string) {
		pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc, pc.LocalAddr().String()
	}
	_, silent := listen() // the tunnel
	pc, router := listen()
	var asked atomic.Int32
	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		asked.Add(1)
		msg := new(dns.Msg).SetReply(q)
		msg.Answer = []dns.RR{record(q.Question[0].Name, "10.0.0.1")}
		_ = w.WriteMsg(msg)
	})}
	go func() { _ = srv.ActivateAndServe() }()

	c := New(func(time.Time) bool { return true })
	c.servers = func(context.Context) ([]systemdns.NetworkServer, error) {
		return []systemdns.NetworkServer{{Addr: netip.MustParseAddrPort(router), Interface: loopback}}, nil
	}
	free, at := listen()
	free.Close()
	s, err := localdns.Start(at, silent, c.Wrap)
	if err != nil {
		t.Fatal(err)
	}
	client := &dns.Client{Timeout: patience + 2*time.Second}
	var wg sync.WaitGroup
	for _, name := range []string{names[runtime.GOOS][0], "site.test."} {
		wg.Go(func() {
			msg, _, err := client.Exchange(new(dns.Msg).SetQuestion(name, dns.TypeA), at)
			if got := addrsOf(msg); (name == "site.test.") == (len(got) > 0) {
				t.Errorf("%s: %v, %v", name, got, err)
			}
		})
	}
	wg.Wait()
	if n := asked.Load(); n != 1 {
		t.Errorf("the network got %d questions, want the one about the check", n)
	}
	// A lookup that still waits must not keep the resolver open.
	began := time.Now()
	if err := s.Close(); err != nil || time.Since(began) > time.Second {
		t.Errorf("closing took %s: %v", time.Since(began), err)
	}
}

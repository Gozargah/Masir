// Package signin lets the system notice a network that wants a sign-in, as in a hotel, while
// the tunnel runs. Before the sign-in the tunnel's server can't be reached, so the name that
// the system's own check asks for would get no answer, and no sign-in window would open.
//
// This is the one exception to "no lookup leaves the tunnel": a name from the list below is
// asked of the network's own DNS server, and only when the tunnel is silent. A working tunnel
// answers it like every other name. See docs/captive-portals.md.
package signin

import (
	"context"
	"log"
	"net"
	"runtime"
	"slices"
	"sync/atomic"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/localdns"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
	"github.com/miekg/dns"
)

// names are what each system asks for to find out whether a network wants a sign-in, and what
// its sign-in window opens. Looking one up tells the network that the check runs. Two Linux
// names serve websites too, so there it can also mean that somebody opened one of those.
// docs/captive-portals.md has the source of each. Don't add a name that ordinary pages load,
// nor what a browser asks on its own: the system decides, not an application.
//
// A system that isn't here has no check, or one whose lookup doesn't come to Masir's resolver.
var names = map[string][]string{
	"darwin": {
		"captive.apple.com.",
		"netcts.cdn-apple.com.",
	},
	"linux": { // NetworkManager's, as the distributions configure it
		"connectivity-check.ubuntu.com.",
		"network-test.debian.org.",
		"ping.archlinux.org.",
		"conncheck.opensuse.org.",
		"networkcheck.kde.org.",
		"fedoraproject.org.",    // the project's website too
		"static.redhat.com.",    // in the pages of Red Hat's websites too
		"nmcheck.gnome.org.",    // also GNOME's sign-in window
		"capnet.elementary.io.", // elementary's sign-in window
	},
	// Windows checks every adapter with that adapter's DNS servers, and only on Masir's own
	// are those Masir's. The tunnel's filter stops the lookup on the others.
	"windows": {
		"www.msftconnecttest.com.",
	},
}

const (
	// patience is how long the tunnel has before the network is asked. Xray calls its DNS
	// silent after the same time, when a second connection had its chance too.
	patience = 2500 * time.Millisecond
	// fromCache is how soon the tunnel answers what it still knows. Without a word from its
	// DNS, a later answer is an address that expired, which Xray gives after a second.
	fromCache = 500 * time.Millisecond
	// askTime is for the network's DNS server, which is usually the router.
	askTime = 2 * time.Second
	// maxServers bounds how many of them get the question.
	maxServers = 4
	// ttl, in seconds, keeps the network's answer from outliving the sign-in.
	ttl = 5
)

// Check answers the names of the system's check.
type Check struct {
	// Silent reports whether the tunnel's DNS sent nothing at all since a time. Without an
	// answer to that, it has to say no.
	Silent func(since time.Time) bool

	names   []string
	servers func(context.Context) ([]systemdns.NetworkServer, error)
	ask     func(context.Context, systemdns.NetworkServer, *dns.Msg) (*dns.Msg, error)
	noted   atomic.Bool // the log has it, until the tunnel answers again
}

func New(silent func(since time.Time) bool) *Check {
	return &Check{Silent: silent, names: names[runtime.GOOS], servers: systemdns.NetworkServers, ask: askServer}
}

// Wrap adds the exception to the lookup through the tunnel. Everything that isn't an IPv4
// lookup of a listed name goes to tunnel alone. Masir has no IPv6, so that is all a check
// needs.
func (c *Check) Wrap(tunnel localdns.Lookup) localdns.Lookup {
	if len(c.names) == 0 {
		return tunnel
	}
	return func(ctx context.Context, req *dns.Msg) (*dns.Msg, error) {
		if !c.covers(req) {
			return tunnel(ctx, req)
		}
		return c.lookup(ctx, req, tunnel)
	}
}

func (c *Check) covers(req *dns.Msg) bool {
	if req.Opcode != dns.OpcodeQuery || len(req.Question) != 1 {
		return false
	}
	q := req.Question[0]
	return q.Qtype == dns.TypeA && q.Qclass == dns.ClassINET && slices.Contains(c.names, dns.CanonicalName(q.Name))
}

type reply struct {
	msg *dns.Msg
	err error
}

func (c *Check) lookup(ctx context.Context, req *dns.Msg, tunnel localdns.Lookup) (*dns.Msg, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	began := time.Now()
	tunnelled := make(chan reply, 1)
	go func() {
		msg, err := tunnel(ctx, req.Copy())
		tunnelled <- reply{msg, err}
	}()
	timer := time.NewTimer(patience)
	defer timer.Stop()

	asked := false
	var network chan *dns.Msg // while the question is open
	askNetwork := func() {
		if !asked && c.Silent(began) {
			asked, network = true, make(chan *dns.Msg, 1)
			go func(answer chan<- *dns.Msg) { answer <- c.fromNetwork(ctx, req) }(network)
		}
	}
	var second *reply // what the tunnel said, if the network's answer is better than that
	patient := true
	for {
		select {
		case r := <-tunnelled:
			answered := r.err == nil && r.msg.Rcode != dns.RcodeServerFailure
			if answered && (time.Since(began) < fromCache || !c.Silent(began)) {
				c.noted.Store(false)
				return r.msg, nil
			}
			second = &r
			if !answered { // there is nothing else to wait for
				patient = false
				askNetwork()
			}
		case <-timer.C:
			patient = false
			askNetwork()
		case msg := <-network:
			if msg != nil && c.Silent(began) {
				c.note(req.Question[0].Name)
				return msg, nil
			}
			network = nil
		}
		if second != nil && network == nil && !patient {
			return second.msg, second.err
		}
	}
}

func (c *Check) note(name string) {
	if !c.noted.Swap(true) {
		log.Printf("system DNS: the tunnel is silent; the network's own DNS answered the system's sign-in check (%s)", name)
	}
}

// fromNetwork asks the network's DNS servers at once and returns the first usable answer, or
// nil. The question is new and the answer is rebuilt, so that neither what an app added to
// its question leaves, nor anything but this name's addresses comes back.
func (c *Check) fromNetwork(ctx context.Context, req *dns.Msg) *dns.Msg {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	servers, err := c.servers(ctx)
	if err != nil || len(servers) == 0 {
		return nil
	}
	servers = servers[:min(len(servers), maxServers)]
	question := new(dns.Msg).SetQuestion(dns.CanonicalName(req.Question[0].Name), dns.TypeA)
	answers := make(chan []net.IP, len(servers))
	for _, s := range servers {
		go func() {
			msg, err := c.ask(ctx, s, question.Copy())
			if err != nil {
				msg = nil
			}
			answers <- addresses(msg)
		}()
	}
	for range servers {
		select {
		case <-ctx.Done():
			return nil
		case ips := <-answers:
			if len(ips) > 0 {
				return answer(req, ips)
			}
		}
	}
	return nil
}

// addresses are the usable ones in an answer. A private one is: many networks answer with the
// address of their sign-in page. One of this computer, or none at all, is how a filter says no.
func addresses(msg *dns.Msg) []net.IP {
	if msg == nil || msg.Rcode != dns.RcodeSuccess {
		return nil
	}
	var ips []net.IP
	for _, rr := range msg.Answer {
		if a, ok := rr.(*dns.A); ok && a.A.IsGlobalUnicast() {
			ips = append(ips, a.A)
		}
	}
	return ips
}

func answer(req *dns.Msg, ips []net.IP) *dns.Msg {
	msg := new(dns.Msg).SetReply(req)
	msg.RecursionAvailable = true
	for _, ip := range ips {
		msg.Answer = append(msg.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: ttl},
			A:   ip,
		})
	}
	return msg
}

func askServer(ctx context.Context, s systemdns.NetworkServer, question *dns.Msg) (*dns.Msg, error) {
	dialer := s.Dialer()
	dialer.Timeout = askTime
	client := &dns.Client{Net: "udp", Dialer: dialer, Timeout: askTime}
	msg, _, err := client.ExchangeContext(ctx, question, s.Addr.String())
	return msg, err
}

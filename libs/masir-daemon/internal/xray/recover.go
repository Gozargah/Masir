package xray

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/xtls/xray-core/app/outbound"
	"github.com/xtls/xray-core/app/stats"
)

const (
	// A lookup that waits may have picked a name with a trouble of its own. DNS is down when
	// another question gets no answer in this time either.
	confirmTime = 1500 * time.Millisecond
	// tryTime is what new connections get to bring an answer before others are opened. A later
	// answer still counts: the ones before stay open for another try.
	tryTime = 4 * time.Second
	// refusedPause keeps a server that refuses at once from being asked in a loop.
	refusedPause = time.Second

	// After eagerTime Masir tries less often, unless something says that the server is back.
	eagerTime = 2 * time.Minute
	slowTry   = 12 * time.Second
)

// keepConnected runs until ctx ends, which it does when inst stops. It opens new connections
// when those Xray has can't be trusted, and doesn't rest until DNS answers.
func (c *Core) keepConnected(ctx context.Context, inst *instance) {
	changes := make(chan networkChange)
	go c.watchNetwork(ctx, inst, changes)
	var stalls <-chan time.Time
	if inst.dns != nil {
		stalls = inst.dns.stalls
	}
	for {
		var change networkChange
		cause := dnsStalled
		select {
		case <-ctx.Done():
			return
		case change = <-changes:
			if change.broke == "" {
				continue
			}
			cause = networkChanged
		case since := <-stalls:
			if inst.dns.heardSince(since) {
				continue
			}
			before, _, _, _ := c.OutboundTraffic(ctx)
			if inst.dnsWorks(ctx) {
				continue
			}
			after, _, _, _ := c.OutboundTraffic(ctx)
			change.broke = "DNS stopped answering" + silentServers(before, after)
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("xray: %s; opening new connections", change.broke)
		c.recoverDNS(ctx, inst, cause, changes)
	}
}

// dnsWorks asks DNS over the connections there are. Anything heard counts: a slow line isn't
// a dead one.
func (i *instance) dnsWorks(ctx context.Context) bool {
	began := time.Now()
	ctx, cancel := context.WithTimeout(ctx, confirmTime)
	defer cancel()
	return i.dns.answers(ctx) || i.dns.heardSince(began)
}

// silentServers says, for the log, which outbounds were sent something in between and whether
// anything came back: a dead server and a dead DNS connection need different repairs.
func silentServers(before, after map[string]Traffic) string {
	var silent, alive []string
	for tag, now := range after {
		if strings.HasPrefix(tag, "masir-flow/") || now.Up == before[tag].Up {
			continue
		}
		name := tag[strings.LastIndexByte(tag, '/')+1:]
		if now.Down == before[tag].Down {
			silent = append(silent, name)
		} else {
			alive = append(alive, name)
		}
	}
	slices.Sort(silent)
	slices.Sort(alive)
	said := ""
	if len(silent) > 0 {
		said += ", nothing came back from " + strings.Join(silent, ", ")
	}
	if len(alive) > 0 {
		said += ", still hearing from " + strings.Join(alive, ", ")
	}
	return said
}

// recoverDNS opens new connections until DNS answers. Nothing tells that a server is back but
// its answer, so there is always a question on its way. That question also opens the
// connection which the lookups that still wait then use.
func (c *Core) recoverDNS(ctx context.Context, inst *instance, cause reconnectCause, changes <-chan networkChange) {
	tries := new(replacedOutbounds)
	received := c.reconnect(inst, cause, tries)
	if inst.dns == nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	began := time.Now()
	eager := began // since when it tries often
	answers := make(chan answer)
	for n := 1; ; n++ {
		asked := time.Now()
		go func(answers chan<- answer) {
			a := answer{n, inst.dns.answers(ctx)}
			select {
			case answers <- a:
			case <-ctx.Done():
			}
		}(answers)
		pace := tryTime
		if time.Since(eager) > eagerTime || c.offline(inst) {
			pace = slowTry
		}
		switch awaitAnswer(ctx, n, pace, received, answers, changes) {
		case stopped:
			return
		case answered:
			log.Printf("xray: DNS answers again after %s", time.Since(began).Round(100*time.Millisecond))
			return
		case onNewNetwork:
			eager = time.Now()
			answers = make(chan answer) // what the old network brought says nothing about this one
			received = c.reconnect(inst, networkChanged, tries)
		case unanswered:
			if !inst.dns.heardSince(asked) { // otherwise it is only slow
				received = c.reconnect(inst, dnsStalled, tries)
			}
		}
	}
}

type answer struct {
	try int
	ok  bool
}

type outcome int

const (
	stopped outcome = iota
	answered
	onNewNetwork
	unanswered
)

// awaitAnswer waits until a question is answered or it is time for the next try.
func awaitAnswer(ctx context.Context, try int, pace time.Duration, received byteCounters, answers <-chan answer, changes <-chan networkChange) outcome {
	began, before, refused := time.Now(), received.sum(), false
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return stopped
		case <-changes:
			return onNewNetwork
		case a := <-answers:
			if a.ok {
				return answered
			}
			refused = refused || a.try == try
		case <-ticker.C:
		}
		waited := time.Since(began)
		switch {
		case waited >= pace,
			waited >= tryTime && received.sum() != before, // a server is back
			waited >= refusedPause && refused && pace == tryTime:
			return unanswered
		}
	}
}

// offline reports whether this machine has no address to reach a network from. It isn't sure
// enough to stop trying, but the next address will come as a network change.
func (c *Core) offline(inst *instance) bool {
	addrs, ok := c.networkAddrs(inst)
	return ok && len(addrs) == 0
}

// byteCounters count what the servers send, whichever connection it comes on.
type byteCounters []stats.Counter

func (b byteCounters) sum() (n int64) {
	for _, counter := range b {
		if counter != nil {
			n += counter.Value()
		}
	}
	return n
}

// replacedOutbounds remembers what a recovery put in place, by tag. Connections stuck on a dead
// server can take minutes to end, and every try would leave its own behind.
type replacedOutbounds struct {
	last, before map[string]triedOutbound
}

type triedOutbound struct {
	handler  outbound.Handler
	received stats.Counter
	at       int64 // received when the handler was new
}

// add notes that next was put in place, and closes the one from two tries ago if the server
// sent nothing since: no connection on it ever worked. The outbound from before the recovery
// is never closed here, as its connections may only be paused.
func (r *replacedOutbounds) add(tag string, next outbound.Handler, received stats.Counter) {
	if r == nil {
		return
	}
	if r.last == nil {
		r.last, r.before = map[string]triedOutbound{}, map[string]triedOutbound{}
	}
	if old, ok := r.before[tag]; ok && old.received != nil && old.received.Value() == old.at {
		_ = old.handler.Close()
	}
	delete(r.before, tag)
	if last, ok := r.last[tag]; ok {
		r.before[tag] = last
	}
	tried := triedOutbound{handler: next, received: received}
	if received != nil {
		tried.at = received.Value()
	}
	r.last[tag] = tried
}

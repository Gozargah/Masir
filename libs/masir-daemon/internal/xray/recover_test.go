package xray

import (
	"bytes"
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xtls/xray-core/app/outbound"
)

// A person who opens one site gives Masir a single name to go by. The second death comes
// right after the first reconnect.
func TestDNSComesBackEachTimeItsConnectionDies(t *testing.T) {
	needsRetryPatch(t)
	l, dial, d := xhttpProxy(t)
	if err := lookup(d, "before.test"); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		time.Sleep(3 * time.Second) // then a connection counts as open
		l.die()
		died := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		for lookupWithin(ctx, d, fmt.Sprintf("n%d.test", i)) != nil && ctx.Err() == nil {
			time.Sleep(100 * time.Millisecond)
		}
		cancel()
		if took := time.Since(died); took > 7*time.Second {
			t.Errorf("death %d: DNS came back after %s", i+1, took)
		}
		if !echoes(dial()) {
			t.Errorf("death %d: the proxy still doesn't work", i+1)
		}
	}
}

// DNS seems to work then: the expired address is used. But the connections to the server are
// as dead as those of a lookup that fails.
func TestAnExpiredAddressDoesNotHideADeadConnection(t *testing.T) {
	needsRetryPatch(t)
	logged := captureLog(t)
	l, dial, d := xhttpProxy(t)
	if err := lookup(d, "a.short.test"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	l.die()
	if err := lookup(d, "a.short.test"); err != nil {
		t.Fatalf("the expired address isn't used: %v", err)
	}
	waitForLog(t, logged, "DNS answers again")
	if !echoes(dial()) {
		t.Error("the proxy still doesn't work")
	}
}

// The lookup starts during the outage and still waits when the server returns. Alone it would
// ask again only after five seconds.
func TestAWaitingLookupContinuesOnceTheServerIsBack(t *testing.T) {
	needsRetryPatch(t)
	logged := captureLog(t)
	l, _, d := xhttpProxy(t)
	if err := lookup(d, "before.test"); err != nil {
		t.Fatal(err)
	}
	l.down.Store(true)
	l.die()
	go func() { _ = lookup(d, "lost.test") }()
	waitForLog(t, logged, "DNS stopped answering") // the first try begins; the second follows tryTime later
	time.Sleep(tryTime / 4)
	began := time.Now()
	time.AfterFunc(tryTime/2, func() { l.down.Store(false) })
	if err := lookup(d, "waiting.test"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 4500*time.Millisecond {
		t.Errorf("the lookup took %s", took)
	}
}

func TestANewNetworkIsTriedAtOnce(t *testing.T) {
	needsRetryPatch(t)
	logged := captureLog(t)
	change := fakeAddrs(t, "192.168.1.5/24")
	l, dial, _ := xhttpProxy(t)
	if !echoes(dial()) {
		t.Fatal("the proxy doesn't work")
	}
	l.down.Store(true)
	l.die()
	change() // no network, and nothing looks anything up
	waitForLog(t, logged, "the network changed")
	l.down.Store(false)
	change("10.0.0.8/24")
	back := time.Now()
	for !echoes(dial()) {
		if time.Since(back) > networkCheck+3*time.Second {
			t.Fatal("the proxy doesn't work on the new network")
		}
	}
}

// The question was asked before the move, and its answer still arrives.
func TestAnAnswerFromTheOldNetworkDoesNotEndTheRecovery(t *testing.T) {
	needsRetryPatch(t)
	l := newLink(t, dohServer(t))
	c := startCore(t, dohProfile(t, l.addr))
	l.slow.Store(int64(time.Second)) // two for a question and its answer
	ctx, cancel := context.WithCancel(t.Context())
	changes, ended := make(chan networkChange), make(chan struct{})
	go func() {
		defer close(ended)
		c.recoverDNS(ctx, c.inst, dnsStalled, changes)
	}()
	defer func() { cancel(); <-ended }()
	for deadline := time.Now().Add(time.Second); l.opened() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no question was asked")
		}
	}
	l.down.Store(true) // for new connections only
	changes <- networkChange{}
	select {
	case <-ended:
		t.Fatal("the recovery ended though nothing works on the new network")
	case <-time.After(3 * time.Second):
	}
}

func TestASilentServerDoesNotAnswer(t *testing.T) {
	l := newLink(t, dohServer(t))
	d := startCore(t, dohProfile(t, l.addr)).inst.dns
	if !d.answers(t.Context()) {
		t.Fatal("no answer from a server that works")
	}
	l.down.Store(true)
	l.die()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if d.answers(ctx) {
		t.Fatal("a timeout counts as an answer")
	}
}

// A provider's hosts may cover every name that can't exist.
func TestStaticHostsAreNoAnswer(t *testing.T) {
	needsRetryPatch(t)
	l := newLink(t, dohServer(t))
	p := dohProfile(t, l.addr)
	p.base["dns"] = bytes.Replace(p.base["dns"], []byte(`{`), []byte(`{"hosts":{"domain:invalid":"0.0.0.0"},`), 1)
	d := startCore(t, p).inst.dns
	if !d.answers(t.Context()) {
		t.Fatal("no answer from a server that works")
	}
	l.down.Store(true)
	l.die()
	if err := lookup(d, "x.invalid"); err != nil {
		t.Fatalf("the hosts aren't in use: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if d.answers(ctx) {
		t.Fatal("the hosts count as an answer")
	}
}

func TestASlowLineIsNotADeadOne(t *testing.T) {
	needsRetryPatch(t)
	l, _, d := xhttpProxy(t)
	if err := lookup(d, "before.test"); err != nil {
		t.Fatal(err)
	}
	l.slow.Store(int64(time.Second)) // two for a question and its answer
	for i := range 3 {
		if err := lookup(d, fmt.Sprintf("n%d.test", i)); err != nil {
			t.Error(err)
		}
	}
	if n := l.opened(); n != 1 {
		t.Errorf("%d connections to the server, want the one that works", n)
	}
}

func TestWhenTheNextTryComes(t *testing.T) {
	never := time.Hour
	for name, tt := range map[string]struct {
		pace                              time.Duration
		answer, refusal, network, traffic time.Duration
		want                              outcome
		after                             time.Duration
	}{
		"silence":                    {pace: tryTime, want: unanswered, after: tryTime},
		"an answer":                  {pace: tryTime, answer: time.Second, want: answered, after: time.Second},
		"a refusal at once":          {pace: tryTime, refusal: time.Millisecond, want: unanswered, after: refusedPause},
		"a refusal in a long outage": {pace: slowTry, refusal: time.Millisecond, want: unanswered, after: slowTry},
		"a new network":              {pace: slowTry, network: 2 * time.Second, want: onNewNetwork, after: 2 * time.Second},
		"a server that sends early":  {pace: slowTry, traffic: time.Second, want: unanswered, after: tryTime},
		"a server that sends again":  {pace: slowTry, traffic: 9 * time.Second, want: unanswered, after: 9 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				in := func(d time.Duration, do func()) {
					if d == 0 {
						d = never
					}
					timer := time.AfterFunc(d, do)
					t.Cleanup(func() { timer.Stop() })
				}
				answers, changes := make(chan answer, 2), make(chan networkChange, 1)
				received := new(countedBytes)
				answers <- answer{try: 1} // what an earlier try hears doesn't concern this one
				in(tt.answer, func() { answers <- answer{2, true} })
				in(tt.refusal, func() { answers <- answer{2, false} })
				in(tt.network, func() { changes <- networkChange{} })
				in(tt.traffic, func() { received.Add(1) })
				began := time.Now()
				got := awaitAnswer(ctx, 2, tt.pace, byteCounters{received, nil}, answers, changes)
				if took := time.Since(began); got != tt.want || took < tt.after || took > tt.after+250*time.Millisecond {
					t.Errorf("outcome %d after %s, want %d after %s", got, took, tt.want, tt.after)
				}
			})
		})
	}
}

type countedBytes struct{ atomic.Int64 }

func (c *countedBytes) Value() int64      { return c.Load() }
func (c *countedBytes) Set(n int64) int64 { return c.Swap(n) }
func (c *countedBytes) Add(n int64) int64 { return c.Int64.Add(n) - n }

type closingOutbound struct {
	outbound.Handler
	closed bool
}

func (o *closingOutbound) Close() error { o.closed = true; return nil }

func TestFailedTriesDoNotPileUp(t *testing.T) {
	var tries replacedOutbounds
	received := new(countedBytes)
	var put []*closingOutbound
	try := func() {
		put = append(put, new(closingOutbound))
		tries.add("proxy", put[len(put)-1], received)
	}
	open := func() (n int) {
		for _, o := range put {
			if !o.closed {
				n++
			}
		}
		return n
	}
	for range 10 {
		try()
	}
	if n := open(); n != 2 || put[8].closed || put[9].closed {
		t.Fatalf("%d outbounds open after 10 silent tries, want the last two", n)
	}
	received.Add(1) // the server is back, on one of them
	try()
	try()
	if put[8].closed || put[9].closed {
		t.Fatal("closed an outbound that may work")
	}
}

func TestTheLogSaysWhichServerIsSilent(t *testing.T) {
	before := map[string]Traffic{"p/a": {1, 1}, "p/b": {1, 1}, "p/idle": {1, 1}, "masir-flow/p/a": {1, 1}}
	after := map[string]Traffic{"p/a": {2, 1}, "p/b": {2, 2}, "p/idle": {1, 1}, "masir-flow/p/a": {2, 1}, "p/new": {1, 0}}
	const want = ", nothing came back from a, new, still hearing from b"
	if got := silentServers(before, after); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

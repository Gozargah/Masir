package xray

import (
	"context"
	"slices"
	"sync"
	"time"
)

const (
	// Each helper owns one config and its Xray global state. Bound helpers across all
	// callers, including individual tests and simultaneous subscription tests.
	maxProbeWorkers = 8
	// Many configs of one subscription often share a server. Opening all of them at once
	// looks like a scan from the network and like abuse from the server.
	maxProbesPerServer = 2
	// Tests in a batch start up to this far apart instead of in one burst.
	probeSpread = 200 * time.Millisecond
)

var probeSlots = &probeGate{perServer: map[string]int{}}

// probeGate decides which latency test runs next, across every caller.
type probeGate struct {
	mu        sync.Mutex
	running   int
	perServer map[string]int
	waiting   []*probeTurn
}

// probeTurn is one test's place in the queue. Urgent ones, which someone asked for by
// name, go ahead of batches.
type probeTurn struct {
	servers []string
	urgent  bool
	granted chan struct{}
}

func (g *probeGate) acquire(ctx context.Context, servers []string, urgent bool) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	servers = slices.Compact(slices.Sorted(slices.Values(servers)))
	t := &probeTurn{servers: servers, urgent: urgent, granted: make(chan struct{})}
	g.mu.Lock()
	at := len(g.waiting)
	if urgent {
		if i := slices.IndexFunc(g.waiting, func(w *probeTurn) bool { return !w.urgent }); i >= 0 {
			at = i
		}
	}
	g.waiting = slices.Insert(g.waiting, at, t)
	g.grant()
	g.mu.Unlock()

	select {
	case <-t.granted:
		return func() { g.release(t) }, nil
	case <-ctx.Done():
	}
	g.mu.Lock()
	i := slices.Index(g.waiting, t)
	if i >= 0 {
		g.waiting = slices.Delete(g.waiting, i, i+1)
	}
	g.mu.Unlock()
	if i < 0 { // granted at the same moment
		g.release(t)
	}
	return nil, ctx.Err()
}

func (g *probeGate) release(t *probeTurn) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running--
	for _, s := range t.servers {
		if g.perServer[s]--; g.perServer[s] == 0 {
			delete(g.perServer, s)
		}
	}
	g.grant()
}

// grant starts every waiting test there is room for. Expects g.mu held.
func (g *probeGate) grant() {
	g.waiting = slices.DeleteFunc(g.waiting, func(t *probeTurn) bool {
		if g.running >= maxProbeWorkers || slices.ContainsFunc(t.servers, func(s string) bool { return g.perServer[s] >= maxProbesPerServer }) {
			return false
		}
		g.running++
		for _, s := range t.servers {
			g.perServer[s]++
		}
		close(t.granted)
		return true
	})
}

func (g *probeGate) inUse() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running
}

// spreadServers reorders probes so ones sharing a server are far apart. Otherwise a run
// of them would hold every worker of a batch while other servers wait.
func spreadServers(probes []Probe) []Probe {
	type ranked struct {
		Probe
		round int
	}
	seen := map[string]int{}
	order := make([]ranked, len(probes))
	for i, p := range probes {
		round := 0
		for _, s := range p.Servers {
			round = max(round, seen[s])
		}
		for _, s := range p.Servers {
			seen[s] = round + 1
		}
		order[i] = ranked{p, round}
	}
	slices.SortStableFunc(order, func(a, b ranked) int { return a.round - b.round })
	out := make([]Probe, len(order))
	for i, r := range order {
		out[i] = r.Probe
	}
	return out
}

package xray

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func newGate() *probeGate { return &probeGate{perServer: map[string]int{}} }

func TestGateLimitsTestsPerServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate()
		var mu sync.Mutex
		running, most := 0, 0
		count := func(by int) {
			mu.Lock()
			defer mu.Unlock()
			running += by
			most = max(most, running)
		}
		for range 10 {
			go func() {
				release, err := g.acquire(t.Context(), []string{"a", "a"}, false)
				if err != nil {
					t.Error(err)
					return
				}
				count(1)
				time.Sleep(time.Second)
				count(-1)
				release()
			}()
			synctest.Wait()
		}
		// A busy server doesn't hold up another one.
		release, err := g.acquire(t.Context(), []string{"b"}, false)
		if err != nil {
			t.Fatal(err)
		}
		release()
		time.Sleep(time.Minute)
		synctest.Wait()
		if most != maxProbesPerServer || g.inUse() != 0 || len(g.perServer) != 0 || len(g.waiting) != 0 {
			t.Fatalf("most at once = %d, left behind: %d running, %v, %d waiting", most, g.inUse(), g.perServer, len(g.waiting))
		}
	})
}

func TestGatePutsARequestedTestFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate()
		var held []func()
		for range maxProbeWorkers {
			release, err := g.acquire(t.Context(), nil, false)
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, release)
		}
		var mu sync.Mutex
		var order []string
		wait := func(name string, urgent bool) {
			go func() {
				release, err := g.acquire(t.Context(), nil, urgent)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				order = append(order, name)
				mu.Unlock()
				release()
			}()
			synctest.Wait()
		}
		wait("batch", false)
		wait("clicked", true)
		wait("clicked next", true)

		// Leaving the queue gives nothing away and takes nothing with it.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := g.acquire(ctx, nil, true); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled wait: %v", err)
		}
		ctx, cancel = context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := g.acquire(ctx, nil, true); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timed out wait: %v", err)
		}

		held[0]()
		synctest.Wait()
		if want := []string{"clicked", "clicked next", "batch"}; !slices.Equal(order, want) {
			t.Fatalf("order = %v, want %v", order, want)
		}
		for _, release := range held[1:] {
			release()
		}
		if g.inUse() != 0 || len(g.waiting) != 0 {
			t.Fatalf("left behind: %d running, %d waiting", g.inUse(), len(g.waiting))
		}
	})
}

func TestSpreadServersAlternates(t *testing.T) {
	var in []Probe
	for _, p := range []struct{ tag, server string }{{"a1", "a"}, {"a2", "a"}, {"a3", "a"}, {"b1", "b"}, {"none", ""}, {"b2", "b"}} {
		probe := Probe{Tag: p.tag}
		if p.server != "" {
			probe.Servers = []string{p.server}
		}
		in = append(in, probe)
	}
	var got []string
	for _, p := range spreadServers(in) {
		got = append(got, p.Tag)
	}
	if want := []string{"a1", "b1", "none", "a2", "b2", "a3"}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

package main

import (
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// awayClock is a clock and a countdown the test moves by hand.
type awayClock struct {
	now  time.Time
	fire func()
}

func newAwayClock(t *testing.T) *awayClock {
	c := &awayClock{now: time.UnixMilli(1_800_000_000_000)}
	oldNow, oldAfter := nowTime, latencyExpiryAfter
	t.Cleanup(func() { nowTime, latencyExpiryAfter = oldNow, oldAfter })
	nowTime = func() time.Time { return c.now }
	latencyExpiryAfter = func(d time.Duration, fn func()) *time.Timer {
		if d != latencyKeep {
			t.Errorf("countdown = %s, want %s", d, latencyKeep)
		}
		c.fire = fn
		return time.NewTimer(time.Hour)
	}
	return c
}

// testedServers is an app with two measured servers; s1/c1 is the selected one.
func testedServers(t *testing.T) (*app, *awayClock, serverKey, serverKey) {
	a := newTestApp(ukServers())
	c := newAwayClock(t)
	used, other := serverKey{"s1", "c1"}, serverKey{"s1", "c2"}
	for _, k := range []serverKey{used, other} {
		a.recordLatency(k, &pb.LatencyResult{Error: "timeout", TestedAtMs: c.now.UnixMilli()})
	}
	return a, c, used, other
}

func TestLatencyExpiresFiveMinutesAfterLeaving(t *testing.T) {
	a, c, used, other := testedServers(t)
	c.now = c.now.Add(time.Hour) // however long the panel stays in focus
	if len(a.latency) != 2 {
		t.Fatal("results expired while the panel had focus")
	}
	a.leaveLatency()
	c.now = c.now.Add(latencyKeep)
	c.fire()
	if len(a.latency) != 0 {
		t.Fatalf("results outlived the countdown: %v", a.latency)
	}

	// The daemon still has the old results; a list refresh must not bring them back.
	if a.newerLatency(other, c.now.Add(-latencyKeep).UnixMilli()) {
		t.Fatal("an expired result came back from the daemon")
	}
	// A test made elsewhere during the absence (the CLI) is new, and stays.
	a.recordLatency(used, &pb.LatencyResult{LatencyMs: 42, TestedAtMs: c.now.Add(time.Minute).UnixMilli()})
	c.now = c.now.Add(2 * time.Minute)
	a.returnLatency()
	if a.latency[used] != 42 {
		t.Fatal("returning dropped a recent result")
	}
}

func TestLatencyMeasuredWhileAwayIsNotExpiredEarly(t *testing.T) {
	a, c, used, other := testedServers(t)
	a.leaveLatency()
	c.now = c.now.Add(2 * time.Minute)
	measured := c.now.UnixMilli()
	a.recordLatency(other, &pb.LatencyResult{LatencyMs: 42, TestedAtMs: measured})
	c.now = c.now.Add(3 * time.Minute)
	c.fire()
	if _, ok := a.latency[used]; ok || a.latency[other] != 42 {
		t.Fatalf("results = %v, want only the one measured while away", a.latency)
	}
	c.now = c.now.Add(time.Minute)
	a.returnLatency()
	if a.latency[other] != 42 {
		t.Fatal("returning dropped a result of four minutes ago")
	}

	a.leaveLatency()
	c.now = c.now.Add(latencyKeep)
	c.fire()
	if len(a.latency) != 0 {
		t.Fatal("the result never expired")
	}
}

func TestFocusRestartsLatencyCountdown(t *testing.T) {
	a, c, _, _ := testedServers(t)
	a.leaveLatency()
	first := c.fire
	c.now = c.now.Add(4 * time.Minute)
	a.returnLatency()
	if len(a.latency) != 2 {
		t.Fatal("a short absence cleared the results")
	}
	a.leaveLatency()
	c.now = c.now.Add(4 * time.Minute)
	first() // it was already on its way when the panel got focus
	if len(a.latency) != 2 {
		t.Fatal("the countdown did not restart")
	}
	c.now = c.now.Add(time.Minute)
	c.fire()
	if len(a.latency) != 0 {
		t.Fatal("the second countdown did not clear the results")
	}
}

func TestHidingAfterBlurKeepsTheCountdown(t *testing.T) {
	a, c, _, _ := testedServers(t)
	a.leaveLatency()
	since := a.awaySince
	c.now = c.now.Add(time.Minute)
	a.leaveLatency()
	if !a.awaySince.Equal(since) {
		t.Fatal("hiding an unfocused window restarted the countdown")
	}
}

// A long list takes longer to test than the countdown; its results wait for the person.
func TestLatencyCountdownWaitsForARunningTest(t *testing.T) {
	d := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: ukServers()}}
	a := newTestApp(d.fakeDaemon)
	a.d = d
	c := newAwayClock(t)
	var finish func()
	a.async = func(fn func()) { finish = fn }
	a.testServers()
	a.leaveLatency()
	a.recordLatency(serverKey{"s1", "c2"}, &pb.LatencyResult{LatencyMs: 80, TestedAtMs: c.now.UnixMilli()})
	c.now = c.now.Add(2 * latencyKeep)
	c.fire()
	if a.latency[serverKey{"s1", "c2"}] != 80 {
		t.Fatal("a running test lost its first results")
	}
	finish()
	c.now = c.now.Add(latencyKeep - time.Second)
	a.returnLatency()
	if len(a.latency) != 2 {
		t.Fatalf("results = %v, want both within five minutes of the test's end", a.latency)
	}
	a.leaveLatency()
	c.now = c.now.Add(latencyKeep)
	c.fire()
	if len(a.latency) != 0 {
		t.Fatal("results of a finished test never expired")
	}
}

// A timer may not run while the computer sleeps, so returning checks the clock too.
func TestLatencyExpiresOnReturnAfterSleep(t *testing.T) {
	a, c, _, _ := testedServers(t)
	a.async = func(func()) {} // no traffic stream
	s := &shell{a: a}
	s.stop()
	c.now = c.now.Add(8 * time.Hour)
	s.start()
	if len(a.latency) != 0 {
		t.Fatalf("old results shown after sleep: %v", a.latency)
	}
	if !a.awaySince.IsZero() {
		t.Fatal("still away with the panel open")
	}
}

func TestServerInUseKeepsItsLatency(t *testing.T) {
	a, c, used, other := testedServers(t)
	a.status.Settings.Power = true
	a.leaveLatency()
	c.now = c.now.Add(latencyKeep)
	c.fire()
	if _, ok := a.latency[used]; !ok {
		t.Fatal("the server in use lost its result")
	}
	if _, ok := a.latency[other]; ok {
		t.Fatal("another server kept its result")
	}
}

func TestSavedLatencyFromBeforeExpiryStaysHidden(t *testing.T) {
	f := ukServers() // its results were saved long ago
	a := newTestApp(f)
	clear(a.latency)
	clear(a.latencyAt)
	a.expireLatency(time.Now().Add(-latencyKeep))
	f.configs["s1"] = append(f.configs["s1"], &pb.SubscriptionConfig{Id: "x1", Name: "New",
		Latency: &pb.LatencyResult{LatencyMs: 70, TestedAtMs: time.Now().UnixMilli()}})
	a.refreshLists()
	if len(a.latency) != 1 || a.latency[serverKey{"s1", "x1"}] != 70 {
		t.Fatalf("results after launch = %v, want only the recent one", a.latency)
	}
}

func TestServerWithoutLatencyHasNoBadgeButCanBeTested(t *testing.T) {
	d := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: ukServers()}}
	a := newTestApp(d.fakeDaemon)
	a.d = d
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	if _, ok := tt.Find("Test latency"); !ok {
		t.Fatal("a measured server has no badge")
	}
	a.expireLatency(time.Now())
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Test latency"); ok || tt.HasText("—") {
		t.Fatal("an expired result left something in its place")
	}

	srv := a.subscriptions.byKey[serverKey{"s1", "c2"}]
	a.showMenu(ruleMenu{configKey: srv.key, config: srv.cfg, x: 40, y: 40})
	tt.Frame()
	test, hasTest := tt.Find("Test Latency")
	star, hasStar := tt.Find("Add to Favourites")
	if !hasTest || !hasStar || test.Y >= star.Y {
		t.Fatal("Test Latency should appear above Add to Favourites")
	}
	if err := tt.Click("Test Latency"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(d.requests) != 1 || len(d.requests[0].ConfigIds) != 1 || d.requests[0].ConfigIds[0] != "c2" {
		t.Fatalf("the menu tested %v, want only c2", d.requests)
	}
	badge, ok := tt.Find("Test latency")
	if !ok || a.menu.open {
		t.Fatal("the badge did not come back, or the menu stayed open")
	}
	row, ok := tt.Find("Use " + srv.cfg.Name)
	if !ok {
		t.Fatal("missing tested server row")
	}
	if inset := row.X + row.W - (badge.X + badge.W); inset < 8 {
		t.Errorf("latency badge has only %.1f points of clearance at the scrollbar", inset)
	}
}

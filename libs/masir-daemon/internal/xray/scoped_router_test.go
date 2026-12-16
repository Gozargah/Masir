package xray

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/xtls/xray-core/app/router"
	"github.com/xtls/xray-core/features/routing"
)

func scopeProfile(t *testing.T, target string) *Profile {
	t.Helper()
	raw := `{
		"outbounds":[{"tag":"direct","protocol":"freedom"},{"tag":"p/a","protocol":"freedom"},{"tag":"p/b","protocol":"freedom"}],
		"routing":{"rules":[{"ruleTag":"outer","domain":["full:test.example"],"outboundTag":"masir-profile-route/p/"}]},
		"masirProfileRoutes":{"masir-profile-route/p/":{"rules":[{"ruleTag":"inner","domain":["full:test.example"],"outboundTag":"` + target + `"}],"firstOutbound":"p/a"}}
	}`
	p, err := ParseProfile([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScopeRoutingUpdatesSameTagAndRetiresOldRouter(t *testing.T) {
	orig := closeProfileRouter
	var mu sync.Mutex
	closed := map[*router.Router]int{}
	closeProfileRouter = func(r *router.Router) error {
		mu.Lock()
		closed[r]++
		mu.Unlock()
		return orig(r)
	}
	t.Cleanup(func() { closeProfileRouter = orig })

	c := startCore(t, scopeProfile(t, "p/a"))
	wantRoute(t, c, "test.example", "p/a", true)
	sr := c.inst.GetFeature(routing.RouterType()).(*scopedRouter)
	sr.publication.Lock()
	old := sr.profiles["masir-profile-route/p/"]
	sr.publication.Unlock()
	if old == nil {
		t.Fatal("initial scope router missing")
	}

	apply(t, c, scopeProfile(t, "p/b"))
	wantRoute(t, c, "test.example", "p/b", true)

	sr.publication.Lock()
	current := sr.profiles["masir-profile-route/p/"]
	sr.publication.Unlock()
	if current == nil || current == old {
		t.Fatal("changed scope with the same tag reused the old router")
	}
	mu.Lock()
	closedOld := closed[old.router]
	mu.Unlock()
	if closedOld == 0 {
		t.Fatal("superseded scope router was not closed")
	}
}

func TestRemovedScopeRouterIsClosed(t *testing.T) {
	orig := closeProfileRouter
	var closed atomic.Int32
	closeProfileRouter = func(r *router.Router) error {
		closed.Add(1)
		return orig(r)
	}
	t.Cleanup(func() { closeProfileRouter = orig })

	c := startCore(t, scopeProfile(t, "p/a"))
	sr := c.inst.GetFeature(routing.RouterType()).(*scopedRouter)
	sr.publication.Lock()
	old := sr.profiles["masir-profile-route/p/"]
	sr.publication.Unlock()
	if old == nil {
		t.Fatal("initial scope router missing")
	}
	apply(t, c, profile(t, "", baseOutbounds, ""))
	wantRoute(t, c, "test.example", "direct", false)
	if closed.Load() == 0 {
		t.Fatal("removed scope router was not closed")
	}
	sr.publication.Lock()
	remaining := len(sr.profiles)
	sr.publication.Unlock()
	if remaining != 0 {
		t.Fatalf("removed scope still published: %d profiles", remaining)
	}
}

func TestFailedScopeConfigureClosesStartedRouters(t *testing.T) {
	c := startCore(t, scopeProfile(t, "p/a"))
	sr := c.inst.GetFeature(routing.RouterType()).(*scopedRouter)

	origStart, origClose := startProfileRouter, closeProfileRouter
	t.Cleanup(func() {
		startProfileRouter, closeProfileRouter = origStart, origClose
	})
	var starts, closes atomic.Int32
	startProfileRouter = func(r *router.Router) error {
		if starts.Add(1) == 2 {
			return errors.New("scope start failed")
		}
		return origStart(r)
	}
	closeProfileRouter = func(r *router.Router) error {
		closes.Add(1)
		return origClose(r)
	}

	bad, err := ParseProfile([]byte(`{
		"outbounds":[{"tag":"direct","protocol":"freedom"}],
		"masirProfileRoutes":{
			"masir-profile-route/x/":{"rules":[],"firstOutbound":"direct"},
			"masir-profile-route/y/":{"rules":[],"firstOutbound":"direct"}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := sr.configureScopes(c.inst, bad); err == nil {
		t.Fatal("expected scope start failure")
	}
	if starts.Load() < 2 || closes.Load() < 2 {
		t.Fatalf("started routers were not closed on failure: starts=%d closes=%d", starts.Load(), closes.Load())
	}
	sr.publication.Lock()
	_, keptOld := sr.profiles["masir-profile-route/p/"]
	_, addedX := sr.profiles["masir-profile-route/x/"]
	_, addedY := sr.profiles["masir-profile-route/y/"]
	sr.publication.Unlock()
	if !keptOld || addedX || addedY {
		t.Fatal("failed scope configuration changed published profiles")
	}
	wantRoute(t, c, "test.example", "p/a", true)
}

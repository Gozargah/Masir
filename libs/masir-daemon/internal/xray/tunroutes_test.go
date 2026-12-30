//go:build darwin || linux || windows

package xray

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type fakeRoutes struct {
	log  *[]string
	fail bool
}

func (r *fakeRoutes) Recover() error { return nil }
func (r *fakeRoutes) Start(_ context.Context, tun string) error {
	*r.log = append(*r.log, "routes to "+tun)
	if r.fail {
		return errors.New("no routes")
	}
	return nil
}
func (r *fakeRoutes) Stop() error { *r.log = append(*r.log, "routes off"); return errors.New("busy") }

type loggedDNS struct{ log *[]string }

func (d loggedDNS) before(*Profile) error                 { return nil }
func (d loggedDNS) after(context.Context, *Profile) error { *d.log = append(*d.log, "dns"); return nil }
func (d loggedDNS) close() error                          { *d.log = append(*d.log, "dns off"); return nil }

func tunProfile(t *testing.T, name string) *Profile {
	return profile(t, `{"tag":"tun-in","protocol":"tun","settings":{"name":"`+name+`","gateway":["10.10.20.1/24"],"dns":["127.0.2.2"]}}`, baseOutbounds, "")
}

func TestRoutesFollowTheTun(t *testing.T) {
	var log []string
	h := &routedDNS{routes: &routeHook{manager: &fakeRoutes{log: &log}}, dns: loggedDNS{&log}}
	apply := func(p *Profile) {
		t.Helper()
		if err := errors.Join(h.before(p), h.after(context.Background(), p)); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want ...string) {
		t.Helper()
		if !slices.Equal(log, want) {
			t.Fatalf("steps = %q, want %q", log, want)
		}
		log = nil
	}
	first := tunProfile(t, "utun10")
	apply(first)
	expect("routes to utun10", "dns")
	apply(first) // a new server, say, keeps the TUN
	expect("dns")
	apply(tunProfile(t, "utun11"))
	expect("routes off", "routes to utun11", "dns")
	apply(profile(t, "", baseOutbounds, ""))
	expect("routes off", "dns")
	apply(first)
	log = nil
	// The routes go last, and one that can't be removed doesn't keep masir on.
	if err := h.close(); err != nil {
		t.Fatal(err)
	}
	expect("dns off", "routes off")
	apply(first) // Xray restarted with the same TUN
	expect("routes to utun10", "dns")
}

func TestATunnelWithoutRoutesIsAnError(t *testing.T) {
	var log []string
	h := &routedDNS{routes: &routeHook{manager: &fakeRoutes{log: &log, fail: true}}, dns: loggedDNS{&log}}
	if err := h.after(context.Background(), tunProfile(t, "utun10")); err == nil {
		t.Fatal("the failure is hidden")
	}
	if h.routes.active != "" {
		t.Fatal("the routes count as set up")
	}
}

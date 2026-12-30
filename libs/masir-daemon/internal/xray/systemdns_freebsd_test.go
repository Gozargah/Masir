package xray

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// fakeDNSRight records who has the right to change the system's DNS.
type fakeDNSRight struct {
	calls []string
	held  bool
	busy  error
}

func (f *fakeDNSRight) Start(context.Context) error {
	if f.busy != nil {
		return f.busy
	}
	f.held = true
	return nil
}

func (f *fakeDNSRight) Started(context.Context) error {
	f.calls = append(f.calls, "started")
	return nil
}

func (f *fakeDNSRight) Stop() { f.held = false }

func (f *fakeDNSRight) Leave(server string) error {
	f.calls = append(f.calls, "leave "+server)
	return nil
}

func (f *fakeDNSRight) Recover() error {
	f.calls = append(f.calls, "recover")
	return nil
}

func tunProfile(t *testing.T, tun bool) *Profile {
	t.Helper()
	inbounds := `[]`
	if tun {
		inbounds = `[{"tag":"tun-in","protocol":"tun","settings":{"name":"masir0","dns":["127.0.0.53"],"gateway":["fd00::1/64","10.10.20.1/24"]}}]`
	}
	p, err := ParseProfile([]byte(`{"inbounds":` + inbounds + `,"outbounds":[{"tag":"direct","protocol":"freedom"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Core closes what runs between before and after. The end of an update's hold restores the
// DNS once nobody has the right to it, so it must not be free while a TUN opens.
func TestTunDNSRightLastsWhileTheTunOpens(t *testing.T) {
	right := &fakeDNSRight{}
	g := &tunDNSGuard{manager: right}
	with, without := tunProfile(t, true), tunProfile(t, false)
	step := func(what string, err error, held bool) {
		t.Helper()
		if err != nil || right.held != held {
			t.Fatalf("%s: held %v, %v", what, right.held, err)
		}
	}
	step("before", g.before(with), true)
	step("closing the previous one", g.close(), true)
	step("after", g.after(t.Context(), with), true)
	step("closing it", g.close(), false)

	step("before the next", g.before(with), true)
	step("after", g.after(t.Context(), with), true)
	step("before a change without a TUN", g.before(without), true)
	step("after it", g.after(t.Context(), without), false)

	step("before one that fails", g.before(with), true)
	step("closing the previous one", g.close(), true)
	step("giving up", g.close(), false)

	right.busy = errors.New("in use")
	if err := g.before(with); !errors.Is(err, right.busy) {
		t.Fatalf("a second daemon's tunnel: %v", err)
	}
}

func TestTunDNSIsLeftToTheNextDaemon(t *testing.T) {
	right := &fakeDNSRight{}
	c := New("")
	c.systemDNS = &tunDNSGuard{manager: right}
	if err := c.CloseHeld(); err != nil || right.calls != nil {
		t.Fatalf("without a tunnel: %q, %v", right.calls, err)
	}
	g := c.systemDNS.(*tunDNSGuard)
	if err := errors.Join(g.before(tunProfile(t, true)), g.after(t.Context(), tunProfile(t, true))); err != nil {
		t.Fatal(err)
	}
	if err := c.RecoverSystemDNS(); err != nil { // the tunnel uses it
		t.Fatal(err)
	}
	if err := c.CloseHeld(); err != nil {
		t.Fatal(err)
	}
	if err := c.RecoverSystemDNS(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"started", "leave 10.10.20.1", "recover"}; !slices.Equal(right.calls, want) || right.held {
		t.Fatalf("%q, held %v", right.calls, right.held)
	}
}

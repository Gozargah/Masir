//go:build linux

package systemdns

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
)

type fakeResolvectl struct {
	mu      sync.Mutex
	calls   []string
	links   map[string]string // action -> "Link N (name): value"
	outputs map[string]string
}

func (f *fakeResolvectl) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if len(args) == 1 {
		if out, ok := f.links[args[0]]; ok {
			return []byte(out), nil
		}
	}
	return []byte(f.outputs[strings.Join(args, " ")]), nil
}

func (f *fakeResolvectl) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func TestManagerDemotesMasirLinkWhenTailscaleIsPrimary(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "tailscale0" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{links: map[string]string{
		"default-route": "Link 5 (tailscale0): yes\n",
		"domain":        "Link 5 (tailscale0): ~.\n",
	}}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"resolvectl dns utun10 127.0.2.2",
		"resolvectl default-route",
		"resolvectl default-route utun10 no",
		"resolvectl domain utun10 ",
	}
	if got := f.take(); !slices.Equal(got, want) {
		t.Fatalf("start calls = %q, want %q", got, want)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if got := f.take(); !slices.Equal(got, []string{"resolvectl revert utun10"}) {
		t.Fatalf("stop calls = %q", got)
	}
}

func TestManagerKeepsMasirDefaultWhenTailscaleIsSplit(t *testing.T) {
	old := tailscaleInterface
	tailscaleInterface = func() string { return "tailscale0" }
	defer func() { tailscaleInterface = old }()

	f := &fakeResolvectl{links: map[string]string{
		"default-route": "Link 5 (tailscale0): no\n",
		"domain":        "Link 5 (tailscale0): tailfc1d37.ts.net ts.net\n",
	}}
	m := &Manager{run: f.run}
	if err := m.Start(context.Background(), "utun10", []string{"127.0.2.2"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"resolvectl dns utun10 127.0.2.2",
		"resolvectl default-route",
		"resolvectl domain",
		"resolvectl domain utun10 ~.",
		"resolvectl default-route utun10 yes",
	}
	if got := f.take(); !slices.Equal(got, want) {
		t.Fatalf("start calls = %q, want %q", got, want)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestResolvectlLinksParsing(t *testing.T) {
	f := &fakeResolvectl{links: map[string]string{
		"dns": "Global:\nLink 2 (eth0): 192.168.5.2\nLink 4 (masir0): 127.0.2.2\n",
	}}
	m := &Manager{run: f.run}
	got, err := m.resolvectlLinks(context.Background(), "dns")
	if err != nil {
		t.Fatal(err)
	}
	if got["eth0"] != "192.168.5.2" || got["masir0"] != "127.0.2.2" {
		t.Fatalf("parsed = %v", got)
	}
}

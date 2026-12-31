//go:build darwin || freebsd || linux || windows

package hold

import (
	"slices"
	"testing"
)

func TestRoutesWinOverTheDaemons(t *testing.T) {
	want := []string{"0.0.0.0/1", "128.0.0.0/1", "::/1", "8000::/1"}
	for _, goos := range []string{"linux", "windows"} {
		if got := routes(goos); !slices.Equal(got, want) {
			t.Errorf("%s: %v", goos, got)
		}
	}
	mac := routes("darwin")
	if got := routes("freebsd"); !slices.Equal(got, mac) {
		t.Errorf("freebsd: %v", got)
	}
	if len(mac) != 32 {
		t.Fatalf("%d routes: %v", len(mac), mac)
	}
	for _, r := range []string{"1.0.0.0/9", "1.128.0.0/9", "128.0.0.0/2", "192.0.0.0/2", "100::/9", "180::/9", "8000::/2", "c000::/2"} {
		if !slices.Contains(mac, r) {
			t.Errorf("no route for %s in %v", r, mac)
		}
	}
}

func TestOnlyWindowsBlocksDNSItself(t *testing.T) {
	for goos, want := range map[string][]string{"darwin": nil, "freebsd": nil, "linux": nil, "windows": {"misconfigtun"}} {
		if got := config(goos, "x", false, false).AutoSystemWfpBlockLeak; !slices.Equal(got, want) {
			t.Errorf("%s without KeepDNS: %q", goos, got)
		}
		if goos == "windows" {
			want = append(want, "dns")
		}
		if got := config(goos, "x", true, false).AutoSystemWfpBlockLeak; !slices.Equal(got, want) {
			t.Errorf("%s: %q", goos, got)
		}
	}
	// Xray refuses the filter without a resolver inside the TUN.
	if c := config("windows", "x", true, false); len(c.DNS) != 1 {
		t.Errorf("DNS = %v", c.DNS)
	}
	if c := config("linux", "x", true, false); len(c.Gateway) != 0 {
		t.Errorf("Linux connections would keep the hold's address: %v", c.Gateway)
	}
}

// Linux refuses an IPv6 route where IPv6 is off, and the hold would fail with it.
func TestHoldWithoutIPv6(t *testing.T) {
	if got := config("linux", "x", false, true).AutoSystemRoutingTable; !slices.Equal(got, []string{"0.0.0.0/1", "128.0.0.0/1"}) {
		t.Fatalf("routes = %v", got)
	}
}

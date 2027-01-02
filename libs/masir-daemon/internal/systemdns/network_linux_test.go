package systemdns

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestTheNetworksServers(t *testing.T) {
	old, oldConf := sysClassNet, resolvConf
	t.Cleanup(func() { sysClassNet, resolvConf = old, oldConf })
	sysClassNet, resolvConf = t.TempDir(), filepath.Join(t.TempDir(), "resolv.conf")
	write := func(file, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, kind := range map[string]string{"eth0": "1", "wlan0": "1", "tap0": "1", "utun10": "65534", "wg0": "65534"} {
		write(filepath.Join(sysClassNet, name, "type"), kind+"\n")
	}
	write(filepath.Join(sysClassNet, "tap0", "tun_flags"), "0x1002\n")
	write(resolvConf, "# a comment\nnameserver 127.0.0.53\nnameserver 192.168.5.1\nsearch home\n")

	resolved := func(context.Context) ([]byte, error) {
		return []byte(`Global:
Link 2 (eth0):
Link 3 (wlan0): 192.168.1.1 9.9.9.9#dns.quad9.net fe80::1%3 192.168.1.2:5353
Link 7 (utun10): 127.0.2.2
Link 8 (wg0): 10.8.0.1
Link 9 (tap0): 10.9.0.1
`), nil
	}
	missing := func(context.Context) ([]byte, error) { return nil, errors.New("no resolvectl") }
	server := func(addr, iface string) NetworkServer { return NetworkServer{netip.MustParseAddrPort(addr), iface} }
	for name, tc := range map[string]struct {
		resolvectl func(context.Context) ([]byte, error)
		want       []NetworkServer
	}{
		"with systemd-resolved": {resolved, []NetworkServer{
			server("192.168.1.1:53", "wlan0"), server("9.9.9.9:53", "wlan0"),
			server("[fe80::1%3]:53", "wlan0"), server("192.168.1.2:5353", "wlan0"),
		}},
		"without it": {missing, []NetworkServer{server("192.168.5.1:53", "")}},
	} {
		got, err := networkServers(t.Context(), tc.resolvectl)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, %v, want %v", name, got, err, tc.want)
		}
	}
}

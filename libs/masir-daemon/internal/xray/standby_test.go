package xray

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestStartUsesThePreparedInstance(t *testing.T) {
	c := New("")
	defer c.Close()
	p := profile(t, "", baseOutbounds, `{"ruleTag":"r","domain":["domain:example.com"],"outboundTag":"block"}`)
	if err := c.Prepare(p); err != nil {
		t.Fatal(err)
	}
	if c.standby == nil || c.Running() {
		t.Fatalf("standby %v, running %v", c.standby, c.Running())
	}
	ready := c.standby.inst
	apply(t, c, p)
	if c.inst != ready || c.standby != nil {
		t.Fatal("the start built its own instance")
	}
	wantRoute(t, c, "example.com", "block", true)

	if err := c.Prepare(p); err != nil || c.standby != nil {
		t.Fatalf("prepared beside a running Xray: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	apply(t, c, p) // a stopped instance is never used again
	if c.inst == ready {
		t.Fatal("restarted a closed instance")
	}
}

func TestPreparedInstanceForAnotherConfigIsIgnored(t *testing.T) {
	c := New("")
	defer c.Close()
	if err := c.Prepare(profile(t, "", baseOutbounds, `{"ruleTag":"r","domain":["domain:example.com"],"outboundTag":"block"}`)); err != nil {
		t.Fatal(err)
	}
	ready := c.standby.inst
	apply(t, c, profile(t, "", baseOutbounds, `{"ruleTag":"r","domain":["domain:example.org"],"outboundTag":"block"}`))
	if c.inst == ready || c.standby != nil {
		t.Fatal("started what was prepared for another config")
	}
	wantRoute(t, c, "example.org", "block", true)
}

func TestPreparedInstanceForOldGeoDataIsIgnored(t *testing.T) {
	dir := t.TempDir()
	geo := filepath.Join(dir, "geoip.dat")
	if err := os.WriteFile(geo, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := New("")
	c.assetDir = dir
	defer c.Close()
	p := profile(t, "", baseOutbounds, "")
	if err := c.Prepare(p); err != nil {
		t.Fatal(err)
	}
	ready := c.standby.inst
	if err := os.WriteFile(geo, []byte("newer"), 0o600); err != nil {
		t.Fatal(err)
	}
	apply(t, c, p)
	if c.inst == ready {
		t.Fatal("started with matchers from replaced geo data")
	}
}

// Xray's WireGuard makes its network device when it is built, on Linux a kernel one, so it
// is left for the start itself.
func TestWireGuardIsNotPrepared(t *testing.T) {
	names := func() (out []string) {
		all, err := net.Interfaces()
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range all {
			out = append(out, i.Name)
		}
		return out
	}
	const key = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	wg := `{"tag":"wg","protocol":"WireGuard","settings":{"secretKey":"` + key + `","address":["10.9.9.2/32"],"peers":[{"publicKey":"` + key + `","endpoint":"127.0.0.1:9"}]}}`
	c := New("")
	defer c.Close()
	before := names()
	if err := c.Prepare(profile(t, "", baseOutbounds+","+wg, "")); err != nil {
		t.Fatal(err)
	}
	if after := names(); !slices.Equal(before, after) {
		t.Errorf("preparing changed the network devices: %v, were %v", after, before)
	}
	if c.standby != nil {
		t.Error("prepared a WireGuard outbound")
	}
}

// Off means off: what is prepared must not hold the proxy port.
func TestPreparedInstanceDoesNotListen(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	c := New("")
	p := profile(t, socks(port), baseOutbounds, "")
	if err := c.Prepare(p); err != nil {
		t.Fatal(err)
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Fatal("the prepared Xray listens")
	}
	if err := c.Close(); err != nil || c.standby != nil {
		t.Fatalf("Close kept the prepared instance: %v", err)
	}
	// Preparing and starting at once must neither race nor deadlock.
	for range 5 {
		done := make(chan struct{})
		go func() { defer close(done); _ = c.Prepare(p) }()
		if err := c.Apply(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		<-done
		if c.standby != nil {
			t.Fatal("prepared beside a running Xray")
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Xray reads certificate files and rule files when it is built. A renewed one must not wait
// for the next change of the config.
func TestConfigWithLocalFilesIsNotPrepared(t *testing.T) {
	c := New("")
	for config, want := range map[string]bool{
		`{"outbounds":[{"tag":"direct","protocol":"freedom"}]}`:                                             true,
		`{"inbounds":[{"streamSettings":{"tlsSettings":{"certificates":[{"CertificateFile":"/a.pem"}]}}}]}`: false,
		`{"inbounds":[{"streamSettings":{"tlsSettings":{"certificates":[{"keyFile":"/a.key"}]}}}]}`:         false,
		`{"routing":{"rules":[{"domain":["geosite:cn","domain:ext.example"],"ip":["geoip:!cn"]}]}}`:         true,
		`{"routing":{"rules":[{"ip":["ext:a.dat:x"]}]}}`:                                                    false,
		`{"routing":{"rules":[{"ip":["!ext-ip:a.dat:x"]}]}}`:                                                false,
		`{"routing":{"rules":[{"domain":["ext-domain:a.dat:x"]}]}}`:                                         false,
		`{"routing":{"rules":[{"domain":["ext-site:a.dat:x"]}]}}`:                                           false,
		`{"routing":{"rules":[{"domain":"a.example,ext-site:a.dat:x"}]}}`:                                   false,
		`{"dns":{"hosts":{"ext-site:a.dat:x":"127.0.0.1"}}}`:                                                false,
	} {
		if got := c.standbyKey([]byte(config)) != ""; got != want {
			t.Errorf("prepares %s: %v, want %v", config, got, want)
		}
	}
}

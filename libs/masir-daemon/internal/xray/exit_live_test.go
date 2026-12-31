package xray

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp/warptest"
)

// The same chain against Cloudflare itself. It registers a real device through a proxy
// server on loopback, sends requests through WARP behind three kinds of server, and deletes
// the device. It needs the internet and an unofficial service, so it only runs when asked:
//
//	MASIR_WARP_LIVE=1 go test -count=1 -run TestLiveWarp -v ./internal/xray
func TestLiveWarp(t *testing.T) {
	if os.Getenv("MASIR_WARP_LIVE") != "1" {
		t.Skip("set MASIR_WARP_LIVE=1 to register a device with Cloudflare")
	}
	const site = "https://www.cloudflare.com/cdn-cgi/trace"
	full, second := warptest.NewRealServer(t), warptest.NewRealServer(t)
	tcpOnly := warptest.NewRealServerWithoutUDP(t)
	web := warptest.NewRealHTTPServer(t)

	proxy := strings.Replace(string(full.Outbound), "{", `{"tag":"proxy",`, 1)
	c := startCore(t, profile(t, "", baseOutbounds+","+proxy, `{"ruleTag":"all","network":"tcp,udp","outboundTag":"proxy"}`))
	service := warp.Service{Client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) { return c.Dial(ctx, network, addr) },
	}}}
	device, err := service.Register(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// The first client's Xray may be gone; the device has to go either way.
		direct := warp.Service{Client: &http.Client{Timeout: 30 * time.Second}}
		if err := direct.Delete(context.Background(), device); err != nil {
			t.Errorf("the test device is still registered: %v", err)
		} else {
			t.Log("the test device is deleted")
		}
	})
	t.Logf("registered; endpoint %s, ports %v", device.Endpoint, device.Ports)
	if body, err := fetch(c, site, 20*time.Second); err != nil || !strings.Contains(body, "warp=off") {
		t.Fatalf("the server alone should show warp=off: %v", err)
	}

	for _, tc := range []struct {
		name   string
		server warptest.RealServer
		over   warp.Transport
	}{
		{"HTTP/3", full, warp.HTTP3},
		{"HTTP/2", second, warp.HTTP2},
		{"HTTP/2, server without UDP", tcpOnly, warp.HTTP2},
		{"HTTP/2, HTTP proxy", web, warp.HTTP2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			udp, tcp := tc.server.UDP(), tc.server.WARP()
			apply(t, c, chainProfile(t, string(tc.server.Outbound), device, tc.over))
			began := time.Now()
			// A new device takes a moment to be known everywhere.
			body, err := fetch(c, site, 15*time.Second)
			if err != nil {
				t.Logf("first try: %v", err)
				body, err = fetch(c, site, 15*time.Second)
			}
			udp, tcp = tc.server.UDP()-udp, tc.server.WARP()-tcp
			if err != nil {
				t.Fatalf("through WARP: %v (the server carried %d bytes of UDP and %d of TCP)", err, udp, tcp)
			}
			for line := range strings.Lines(body) {
				if strings.HasPrefix(line, "warp=") || strings.HasPrefix(line, "colo=") {
					t.Log(strings.TrimSpace(line))
				}
			}
			t.Logf("answered in %v; the server carried %d bytes of UDP and %d of TCP to WARP", time.Since(began).Round(time.Millisecond), udp, tcp)
			if !strings.Contains(body, "warp=on") {
				t.Fatal("the request didn't leave through WARP")
			}
			if (udp > 0) != (tc.over == warp.HTTP3) || (tcp > 0) != (tc.over == warp.HTTP2) {
				t.Fatalf("over %v everything should be on one of the two", tc.over)
			}
		})
	}

	apply(t, c, chainProfile(t, string(tcpOnly.Outbound), device, warp.HTTP3))
	if body, err := fetch(c, site, 12*time.Second); err == nil {
		t.Fatalf("HTTP/3 got through a server without UDP:\n%s", body)
	}
}

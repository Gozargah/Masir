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
// server on loopback, sends a request through WARP behind that server, and deletes the
// device. It needs the internet and an unofficial service, so it only runs when asked:
//
//	MASIR_WARP_LIVE=1 go test -count=1 -run TestLiveWarp -v ./internal/xray
func TestLiveWarp(t *testing.T) {
	if os.Getenv("MASIR_WARP_LIVE") != "1" {
		t.Skip("set MASIR_WARP_LIVE=1 to register a device with Cloudflare")
	}
	server, udp := warptest.RealServer(t)
	proxy := strings.Replace(string(server), "{", `{"tag":"proxy",`, 1)
	c := startCore(t, profile(t, "", baseOutbounds+","+proxy, `{"ruleTag":"all","network":"tcp,udp","outboundTag":"proxy"}`))
	const site = "https://www.cloudflare.com/cdn-cgi/trace"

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
	t.Logf("registered; endpoint %s", device.Endpoint)
	if body, err := fetch(c, site, 20*time.Second); err != nil || !strings.Contains(body, "warp=off") {
		t.Fatalf("the server alone should show warp=off: %v", err)
	}
	if n := udp(); n != 0 {
		t.Fatalf("the server carried %d bytes of UDP before the exit was on", n)
	}

	apply(t, c, chainProfile(t, string(server), device))
	body, err := fetch(c, site, 30*time.Second)
	if err != nil {
		t.Fatalf("through WARP: %v (the server carried %d bytes of UDP)", err, udp())
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "warp=") || strings.HasPrefix(line, "colo=") {
			t.Log(line)
		}
	}
	t.Logf("the server carried %d bytes of UDP to WARP", udp())
	if !strings.Contains(body, "warp=on") || udp() == 0 {
		t.Fatal("the request didn't leave through WARP behind the server")
	}
}

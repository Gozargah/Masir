package xray

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp/warptest"
)

// chainProfile sends everything through WARP behind server. Nothing else routes anywhere.
func chainProfile(t *testing.T, server string, device warp.Device) *Profile {
	t.Helper()
	exit, err := device.Outbound("exit", "proxy")
	if err != nil {
		t.Fatal(err)
	}
	proxy := strings.Replace(server, "{", `{"tag":"proxy",`, 1)
	return profile(t, "", baseOutbounds+","+proxy+","+string(exit), `{"ruleTag":"all","network":"tcp,udp","outboundTag":"exit"}`)
}

func fetch(c *Core, url string, timeout time.Duration) (string, error) {
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return c.Dial(ctx, network, addr)
		},
	}}
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("status %d", resp.StatusCode)
	}
	return string(b), err
}

// The wireguard outbound dials its peer through dialerProxy: the peer's address answers
// nobody here, and only the server knows the way to it.
func TestWireGuardOutboundDialsThroughTheServer(t *testing.T) {
	peer := warptest.NewPeer(t)
	server := warptest.NewServer(t, peer)
	c := startCore(t, chainProfile(t, string(server.Outbound), peer.Device))

	body, err := fetch(c, warptest.Site, 15*time.Second)
	if err != nil {
		t.Fatalf("request through the chain: %v (the server carried %d packets)", err, server.Packets())
	}
	if !strings.Contains(body, "warp=on") || !strings.Contains(body, "ip="+warptest.ExitIP) {
		t.Fatalf("left from the wrong place:\n%s", body)
	}
	if server.Packets() == 0 {
		t.Fatal("the server carried no WireGuard packets")
	}

	// A server that carries no UDP takes the exit down. Nothing else may answer instead.
	server.DropUDP(true)
	if body, err := fetch(c, warptest.Site, time.Second); err == nil {
		t.Fatalf("answered without the exit:\n%s", body)
	}
}

package server

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp/warptest"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The daemon's own way to WARP, against Cloudflare itself: it registers a device through the
// selected server, and finds HTTP/2 by itself where the server has no UDP. It needs the
// internet and an unofficial service, so it only runs when asked:
//
//	MASIR_WARP_LIVE=1 go test -count=1 -run TestLiveExitHop -v ./internal/server
func TestLiveExitHop(t *testing.T) {
	if os.Getenv("MASIR_WARP_LIVE") != "1" {
		t.Skip("set MASIR_WARP_LIVE=1 to register a device with Cloudflare")
	}
	t.Setenv("MASIR_TUN_BLOCK_IPV6", "1") // as the daemon sets it; without it this passed where the daemon failed
	full := warptest.NewRealServer(t)
	tcpOnly := warptest.NewRealServerWithoutUDP(t)
	web := warptest.NewRealHTTPServer(t)
	s := newTestServer(t)
	s.exitService = cloudflareExit
	settings := s.state.Settings // on a free port; Boot reads the saved ones
	settings.Analytics = false   // the proxy here is a real one
	if err := store.Save(s.dir, store.State{Settings: settings}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	boot(ctx, t, s, s.dir)
	e := &exitTest{t: t, Server: s}

	e.selectServer(full.Outbound)
	on(t, s)
	t.Cleanup(func() {
		device, err := warp.Load(s.dir)
		if err != nil {
			return // none was made
		}
		direct := warp.Service{Client: &http.Client{Timeout: 30 * time.Second}}
		if err := direct.Delete(context.Background(), device); err != nil {
			t.Errorf("the test device is still registered: %v", err)
		} else {
			t.Log("the test device is deleted")
		}
	})
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	const http3, http2 = pb.ExitTransport_EXIT_TRANSPORT_HTTP3, pb.ExitTransport_EXIT_TRANSPORT_HTTP2
	for _, tc := range []struct {
		name   string
		server warptest.RealServer
		want   pb.ExitTransport
	}{{"a server with UDP", full, http3}, {"a server without UDP", tcpOnly, http2}, {"an HTTP proxy", web, http2}} {
		began := time.Now()
		e.selectServer(tc.server.Outbound)
		e.wantTransport(tc.want)
		t.Logf("%s: up over %v after %v", tc.name, tc.want, time.Since(began).Round(time.Millisecond))
	}
}

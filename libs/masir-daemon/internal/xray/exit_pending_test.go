package xray_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/compose"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp/warptest"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

// Xray chooses an outbound's tag for a connection and looks the outbound up a moment later.
// The exit hop can come on in between. The tag must not lead to the server then: the
// connection would leave from there, past the hop.
func TestConnectionPendingWhenTheExitHopComesOn(t *testing.T) {
	peer := warptest.NewPeer(t)
	server := warptest.NewServer(t, peer)
	state := store.State{Settings: store.DefaultSettings()}
	state.Settings.Fallback = store.FallbackProxy
	for name, in := range map[string]compose.Input{
		"server": {Active: server.Outbound},
		"profile": {ActiveSubscriptionID: "s", ActiveID: "c", ActiveProfile: &subs.OutboundProfile{
			Outbounds: []json.RawMessage{json.RawMessage(strings.Replace(string(server.Outbound), "{", `{"tag":"node",`, 1))},
			Routing:   json.RawMessage(`{}`),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			in.State = state
			core := xray.New("")
			t.Cleanup(func() { _ = core.Close() })
			use := func(exit *compose.Exit) {
				t.Helper()
				in.Exit = exit
				out, err := compose.Build(in)
				if err != nil {
					t.Fatal(err)
				}
				p, err := xray.ParseProfile(out.Config)
				if err != nil {
					t.Fatal(err)
				}
				if err := core.Apply(context.Background(), p); err != nil {
					t.Fatal(err)
				}
			}
			from := func(tag string) string {
				client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
					DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
						return core.DialTag(ctx, tag, network, addr)
					}}}
				resp, err := client.Get(warptest.Site)
				if err != nil {
					return "nowhere"
				}
				defer resp.Body.Close()
				page, _ := io.ReadAll(resp.Body)
				return string(page)
			}
			use(nil)
			route, err := core.TestRoute(context.Background(), xray.RouteQuery{IP: "203.0.113.9", Port: 80})
			if err != nil {
				t.Fatal(err)
			}
			if got := from(route.OutboundTag); !strings.Contains(got, warptest.ServerIP) {
				t.Fatalf("%s leaves from %s before the hop", route.OutboundTag, got)
			}
			use(&compose.Exit{Device: &peer.Device})
			if got := from(route.OutboundTag); strings.Contains(got, warptest.ServerIP) {
				t.Fatalf("a connection that waits for %s leaves from the server with the hop on", route.OutboundTag)
			}
		})
	}
}

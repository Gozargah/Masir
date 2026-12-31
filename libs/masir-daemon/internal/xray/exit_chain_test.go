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
func chainProfile(t *testing.T, server string, device warp.Device, over warp.Transport) *Profile {
	t.Helper()
	exit, err := device.Outbound(ExitTag, ProxyTag, over)
	if err != nil {
		t.Fatal(err)
	}
	proxy := strings.Replace(server, "{", `{"tag":"proxy",`, 1)
	return profile(t, "", baseOutbounds+","+proxy+","+string(exit), `{"ruleTag":"all","network":"tcp,udp","outboundTag":"masir-exit"}`)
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

// The masque outbound dials its endpoint through dialerProxy, over HTTP/3 and over HTTP/2:
// the endpoint's address answers nobody here, and only the server knows the way to it.
func TestMASQUEOutboundDialsThroughTheServer(t *testing.T) {
	peer := warptest.NewPeer(t)
	for name, tc := range map[string]struct {
		server *warptest.Server
		udp    bool // whether the server carries it
		over   warp.Transport
		works  bool
	}{
		"HTTP/3":                      {warptest.NewServer(t, peer), true, warp.HTTP3, true},
		"HTTP/2":                      {warptest.NewServer(t, peer), true, warp.HTTP2, true},
		"HTTP/3 behind Vision":        {warptest.NewVisionServer(t, peer), true, warp.HTTP3, true},
		"HTTP/2 behind Vision":        {warptest.NewVisionServer(t, peer), true, warp.HTTP2, true},
		"HTTP/3 without UDP":          {warptest.NewServer(t, peer), false, warp.HTTP3, false},
		"HTTP/2 without UDP":          {warptest.NewServer(t, peer), false, warp.HTTP2, true},
		"HTTP/2 behind an HTTP proxy": {warptest.NewHTTPServer(t, peer), false, warp.HTTP2, true},
	} {
		t.Run(name, func(t *testing.T) {
			tc.server.DropUDP(!tc.udp)
			c := startCore(t, chainProfile(t, string(tc.server.Outbound), peer.Device, tc.over))
			timeout := 15 * time.Second
			if !tc.works {
				timeout = time.Second
			}
			body, err := fetch(c, warptest.Site, timeout)
			if !tc.works {
				// Nothing else may answer in WARP's place.
				if err == nil {
					t.Fatalf("answered without the exit:\n%s", body)
				}
				return
			}
			if err != nil {
				t.Fatalf("request through the chain: %v (the server carried %d packets and %d streams)", err, tc.server.Packets(), tc.server.Streams())
			}
			if !strings.Contains(body, "warp=on") || !strings.Contains(body, "ip="+warptest.ExitIP) {
				t.Fatalf("left from the wrong place:\n%s", body)
			}
			if packets, streams := tc.server.Packets(), tc.server.Streams(); (packets > 0) != (tc.over == warp.HTTP3) || (streams > 0) != (tc.over == warp.HTTP2) {
				t.Fatalf("over %v the server carried %d packets and %d streams", tc.over, packets, streams)
			}
		})
	}
}

// The endpoint is known by its key, so nobody on the way can take its place, and it takes
// only devices it knows.
func TestMASQUEOutboundChecksBothKeys(t *testing.T) {
	peer, other := warptest.NewPeer(t), warptest.NewPeer(t)
	server := warptest.NewServer(t, peer)
	impostor := peer.Device
	impostor.EndpointKey = other.Device.EndpointKey
	for _, over := range []warp.Transport{warp.HTTP3, warp.HTTP2} {
		c := startCore(t, chainProfile(t, string(server.Outbound), impostor, over))
		if body, err := fetch(c, warptest.Site, 2*time.Second); err == nil {
			t.Fatalf("over %v an endpoint with another key was trusted:\n%s", over, body)
		}
	}
	peer.Forget()
	for _, over := range []warp.Transport{warp.HTTP3, warp.HTTP2} {
		c := startCore(t, chainProfile(t, string(server.Outbound), peer.Device, over))
		if body, err := fetch(c, warptest.Site, 2*time.Second); err == nil {
			t.Fatalf("over %v an unknown device got through:\n%s", over, body)
		}
	}
}

// Masir is often turned off while the hop is still connecting.
func TestCloseWhileTheExitConnects(t *testing.T) {
	peer := warptest.NewPeer(t)
	server := warptest.NewServer(t, peer)
	for _, over := range []warp.Transport{warp.HTTP3, warp.HTTP2} {
		p := chainProfile(t, string(server.Outbound), peer.Device, over)
		for i := range 40 {
			c := New("")
			if err := c.Apply(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			for range 8 {
				go func() {
					if conn, err := c.DialExit(context.Background(), "tcp", "203.0.113.9:80"); err == nil {
						_, _ = conn.Write([]byte("x"))
						_ = conn.Close()
					}
				}()
			}
			time.Sleep(time.Duration(i) * 100 * time.Microsecond)
			closed := make(chan struct{})
			go func() { _ = c.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(10 * time.Second):
				t.Fatalf("over %v, round %d: Close never returned", over, i)
			}
		}
	}
}

// endsAfter is a context that is cancelled once it was looked at n times.
type endsAfter struct {
	context.Context
	n int
}

func (c *endsAfter) Err() error {
	if c.n--; c.n < 0 {
		return context.Canceled
	}
	return nil
}

// A health check that is dropped while it renews the hop's connection must not leave the
// hop missing: nothing would get out until the next check that finds it down.
func TestResetExitIsNeverHalfDone(t *testing.T) {
	c := startCore(t, profile(t, "", baseOutbounds+fmt.Sprintf(`,{"tag":%q,"protocol":"blackhole"}`, ExitTag), ""))
	for looks := range 4 {
		before := c.inst.Outbound.GetHandler(ExitTag)
		err := c.ResetExit(&endsAfter{context.Background(), looks}, c.ExitSession())
		after := c.inst.Outbound.GetHandler(ExitTag)
		if after == nil {
			t.Fatalf("cancelled after %d looks: the hop is gone", looks)
		}
		if (err == nil) == (after == before) {
			t.Fatalf("cancelled after %d looks: %v, and the hop is another one: %v", looks, err, after != before)
		}
	}
}

// Cutting the selected server off takes nothing else away, and the next apply undoes it.
func TestCutSelected(t *testing.T) {
	free := func(tag string) string { return fmt.Sprintf(`,{"tag":%q,"protocol":"freedom"}`, tag) }
	kept := []string{"direct", "sub-s-other", "masir-profile/s/other/pinned-1/node"}
	cut := []string{ProxyTag, "masir-profile/s/one/active-1/node", "masir-profile/s/one/pinned-1/node", "sub-s-one"}
	outbounds := baseOutbounds
	for _, tag := range append(cut, kept[1:]...) {
		outbounds += free(tag)
	}
	p := profile(t, "", outbounds, `{"ruleTag":"all","network":"tcp","outboundTag":"proxy"}`)
	c := startCore(t, p)
	want := func(when string, there bool) {
		t.Helper()
		for _, tag := range kept {
			if c.inst.Outbound.GetHandler(tag) == nil {
				t.Errorf("%s: %s is gone", when, tag)
			}
		}
		for _, tag := range cut {
			if got := c.inst.Outbound.GetHandler(tag) != nil; got != there {
				t.Errorf("%s: %s is there: %v, want %v", when, tag, got, there)
			}
		}
	}
	want("at first", true)
	c.CutSelected(context.Background(), func(tag string) bool {
		return tag == "sub-s-one" || strings.HasPrefix(tag, "masir-profile/s/one/")
	})
	want("cut", false)
	apply(t, c, p)
	want("applied again", true)
}

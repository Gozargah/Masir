package compose

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp/warptest"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

// testDevice is a device nobody knows, with keys made for the test.
func testDevice() *warp.Device {
	d := warptest.NewDevice()
	return &d
}

func poolProfile(outbounds ...string) *subs.OutboundProfile {
	p := &subs.OutboundProfile{Routing: json.RawMessage(`{"rules":[{"network":"tcp,udp","balancerTag":"pool"}],
		"balancers":[{"tag":"pool","selector":["node"]}]}`), DefaultBalancer: "pool"}
	for _, o := range outbounds {
		p.Outbounds = append(p.Outbounds, json.RawMessage(o))
	}
	return p
}

func outboundByTag(c config, tag string) map[string]any {
	for _, o := range c.Outbounds {
		if o["tag"] == tag {
			return o
		}
	}
	return nil
}

func exitDialer(o map[string]any) any {
	stream, _ := o["streamSettings"].(map[string]any)
	sockopt, _ := stream["sockopt"].(map[string]any)
	return sockopt["dialerProxy"]
}

// With the hop on, everything that is proxied goes to it. Only Masir's plumbing and rules
// the person pointed elsewhere name another outbound.
func TestExitHopTakesEverythingProxied(t *testing.T) {
	node := strings.Replace(activeOut, "{", `{"tag":"node-a",`, 1)
	for name, tc := range map[string]struct {
		in        Input
		dialer    string // prefix of what the hop dials through; "" when it is blocked
		alpn      string // h3 when empty
		exitRules int
	}{
		"server":        {in: Input{Active: json.RawMessage(activeOut)}, dialer: xray.ExitProxyTag},
		"profile":       {in: Input{ActiveProfile: poolProfile(node)}, dialer: xray.ExitServerPrefix, exitRules: 1},
		"over HTTP/2":   {in: Input{Active: json.RawMessage(activeOut), Exit: &Exit{Device: testDevice(), Over: warp.HTTP2}}, dialer: xray.ExitProxyTag, alpn: "h2"},
		"HTTP proxy":    {in: Input{Active: json.RawMessage(webOut), Exit: &Exit{Device: testDevice(), Over: warp.HTTP2}}, dialer: xray.ExitProxyTag, alpn: "h2"},
		"no device":     {in: Input{Active: json.RawMessage(activeOut), Exit: &Exit{}}},
		"no selection":  {in: Input{}},
		"rules only":    {in: Input{Active: json.RawMessage(activeOut), State: store.State{Settings: store.Settings{Fallback: store.FallbackDirect}}}, dialer: xray.ExitProxyTag},
		"lost and kept": {in: Input{ActiveProfile: poolProfile(node), Exit: &Exit{}}, exitRules: 1},
	} {
		t.Run(name, func(t *testing.T) {
			in := tc.in
			mode := in.State.Settings.Fallback
			in.State, in.Proxy = testState(t), true
			if mode != "" {
				in.State.Settings.Fallback = mode
			}
			if in.Exit == nil {
				in.Exit = &Exit{Device: testDevice()}
			}
			in.Resolve = func(store.Target) (subs.Config, bool) { return subs.Config{}, false }
			for tag, target := range map[string]store.Target{
				"mine-direct": {Kind: store.TargetDirect}, "mine-block": {Kind: store.TargetBlock},
				"mine-proxy": {Kind: store.TargetProxy},
				"mine-gone":  {Kind: store.TargetConfig, SubscriptionID: "s", ConfigID: "gone"},
			} {
				if err := in.State.AddRule(tag, fmt.Appendf(nil, `{"domain":["full:%s.test"]}`, tag), target, false); err != nil {
					t.Fatal(err)
				}
			}
			_, c := build(t, in)

			hop := outboundByTag(c, xray.ExitTag)
			if hop == nil {
				t.Fatal("no exit outbound")
			}
			if tc.dialer == "" {
				if hop["protocol"] != "blackhole" {
					t.Errorf("a hop that can't work is %v, want a blackhole", hop)
				}
			} else {
				dialer, _ := exitDialer(hop).(string)
				if !strings.HasPrefix(dialer, tc.dialer) || outboundByTag(c, dialer) == nil {
					t.Errorf("the hop dials through %q, which is not the server's outbound", dialer)
				}
				if s := hop["settings"].(map[string]any); hop["protocol"] != "masque" || s["address"] != warptest.Endpoint {
					t.Errorf("hop = %v; it must go to WARP's address", hop)
				}
				want := cmp.Or(tc.alpn, "h3")
				tls := hop["streamSettings"].(map[string]any)["tlsSettings"].(map[string]any)
				if alpn := tls["alpn"].([]any); !slices.Equal(alpn, []any{want}) {
					t.Errorf("alpn = %v, want only %s: Xray chooses by it", alpn, want)
				}
			}
			// The other direction, server behind WARP, would leave the server as the exit.
			for _, o := range c.Outbounds {
				if o["tag"] != xray.ExitTag && exitDialer(o) != nil {
					t.Errorf("%v dials through another outbound", o["tag"])
				}
			}

			allowed := map[string]string{
				"masir-dns-bootstrap": "direct", "masir-anti-loop": "direct", "masir-lan-bypass": "direct",
				"masir-dns-hijack": "dns-out", "mine-direct": "direct", "mine-block": "block",
			}
			direct := mode == store.FallbackDirect // the person chose it for what no rule matches
			scopes := 0
			for _, r := range c.Routing.Rules {
				tag, _ := r["ruleTag"].(string)
				if tag == xray.ExitServerTag {
					scopes++
					if in := r["inboundTag"].([]any); !slices.Equal(in, []any{xray.ExitServerTag}) {
						t.Errorf("the way to the server is open to %v", in)
					}
					continue
				}
				if direct && tag == "masir-default-route" && r["balancerTag"] == FallbackBalancer {
					continue
				}
				if tag == "masir-proxy-default-route" && name == "no selection" && r["outboundTag"] == "block" {
					continue
				}
				want := xray.ExitTag
				if a, ok := allowed[tag]; ok {
					want = a
				}
				if r["outboundTag"] != want || r["balancerTag"] != nil {
					t.Errorf("rule %s goes to %v %v, want %s", tag, r["outboundTag"], r["balancerTag"], want)
				}
			}
			if scopes != tc.exitRules {
				t.Errorf("%d rules lead to the server, want %d", scopes, tc.exitRules)
			}
			want := []any{"block"}
			if direct {
				want = []any{"direct"}
			}
			if got := fallbackSelector(c); len(c.Routing.Balancers) != 1 || !slices.Equal(got, want) {
				t.Errorf("balancers = %v, want one that selects %v", c.Routing.Balancers, want)
			}

			// Nothing about WARP is looked up over the person's own network.
			if dns, _ := json.Marshal(c.DNS); strings.Contains(string(dns), "192.0.2.1") || strings.Contains(string(dns), "cloudflareclient") {
				t.Errorf("the endpoint is in the DNS settings: %s", dns)
			}
		})
	}
}

func TestExitHopAndPinnedRules(t *testing.T) {
	st := testState(t)
	for _, id := range []string{"selected", "other"} {
		if err := st.AddRule(id, fmt.Appendf(nil, `{"domain":["full:%s.test"]}`, id),
			store.Target{Kind: store.TargetConfig, SubscriptionID: "s", ConfigID: id}, false); err != nil {
			t.Fatal(err)
		}
	}
	out, c := build(t, Input{State: st, Active: json.RawMessage(activeOut), ActiveSubscriptionID: "s", ActiveID: "selected",
		Exit: &Exit{Device: testDevice()},
		Resolve: func(target store.Target) (subs.Config, bool) {
			return subs.Config{ID: target.ConfigID, Outbound: json.RawMessage(pinnedOut)}, true
		}})
	if r := ruleByTag(c, "selected"); r["outboundTag"] != xray.ExitTag {
		t.Errorf("a rule pinned to the selected server goes to %v, past the exit hop", r["outboundTag"])
	}
	if r := ruleByTag(c, "other"); r["outboundTag"] != "sub-s-other" {
		t.Errorf("a rule pinned to another server goes to %v", r["outboundTag"])
	}
	for _, rr := range out.Rules {
		if rr.FellBack {
			t.Errorf("%s is reported as fallen back", rr.Rule.Tag)
		}
	}
}

// webOut is a plain HTTP proxy, which carries TCP and nothing else.
const webOut = `{"tag":"node","protocol":"http","settings":{"address":"proxy.example.com","port":8080}}`

func TestExitServer(t *testing.T) {
	const free = `{"tag":"node","protocol":"freedom"}`
	for name, tc := range map[string]struct {
		in   Input
		udp  bool
		fits bool
	}{
		"server":                 {Input{Active: json.RawMessage(activeOut)}, true, true},
		"http":                   {Input{Active: json.RawMessage(webOut)}, false, true},
		"no server":              {Input{Active: json.RawMessage(free)}, false, false},
		"profile of http":        {Input{ActiveProfile: poolProfile(webOut, free)}, false, true},
		"profile without server": {Input{ActiveProfile: poolProfile(free)}, false, false},
		// One server that can is enough: the provider's router may pick it.
		"mixed profile": {Input{ActiveProfile: poolProfile(webOut, strings.Replace(activeOut, "{", `{"tag":"node-b",`, 1))}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			udp, err := ExitServer(tc.in.Active, tc.in.ActiveProfile)
			if udp != tc.udp || (err == nil) != tc.fits {
				t.Fatalf("carries UDP: %v, %v", udp, err)
			}
			in := tc.in
			in.State, in.Exit = testState(t), &Exit{Device: testDevice(), Over: warp.HTTP2}
			if _, err := Build(in); (err == nil) != tc.fits || err != nil && !errors.Is(err, ErrExitServer) {
				t.Fatalf("Build = %v", err)
			}
			in.Exit = nil
			if _, err := Build(in); err != nil {
				t.Fatalf("without the exit hop: %v", err)
			}
		})
	}
}

type exitEngine struct {
	*xray.Core
	t *testing.T
}

func newExitEngine(t *testing.T) exitEngine {
	e := exitEngine{xray.New(""), t}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func (e exitEngine) use(in Input) {
	e.t.Helper()
	out, _ := build(e.t, in)
	p, err := xray.ParseProfile(out.Config)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.Apply(context.Background(), p); err != nil {
		e.t.Fatal(err)
	}
}

// from is the address a site sees, or "" when nothing answers.
func (e exitEngine) from(dial func(context.Context, string, string) (net.Conn, error), timeout time.Duration) string {
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true, DialContext: dial}}
	resp, err := client.Get(warptest.Site)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	for line := range strings.Lines(string(body)) {
		if ip, ok := strings.CutPrefix(strings.TrimSpace(line), "ip="); ok {
			return ip
		}
	}
	return ""
}

func (e exitEngine) wantFrom(when, want string) {
	e.t.Helper()
	if got := e.from(e.Dial, 10*time.Second); got != want {
		e.t.Fatalf("%s: a site sees %q, want %q", when, got, want)
	}
}

// held is a connection that stays open through the running config.
func (e exitEngine) held() net.Conn {
	e.t.Helper()
	conn, err := e.Dial(context.Background(), "tcp", "203.0.113.9:80")
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = conn.Close() })
	const request = "GET / HTTP/1.1\r\nHost: x\r\n\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		e.t.Fatal(err)
	}
	if n, err := conn.Read(make([]byte, 4096)); err != nil || n == 0 {
		e.t.Fatalf("held connection: %d bytes, %v", n, err)
	}
	return conn
}

// ends reports whether conn is closed within the time. Xray's connections ignore deadlines.
func ends(conn net.Conn, within time.Duration) bool {
	done := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 1))
		done <- err
	}()
	select {
	case err := <-done:
		return err != nil
	case <-time.After(within):
		return false
	}
}

func wantCut(t *testing.T, what string, conn net.Conn) {
	t.Helper()
	if !ends(conn, 3*time.Second) {
		t.Fatalf("%s is still open", what)
	}
}

// Turning the hop on and off, and changing the server under it, while Xray runs.
func TestExitHopLive(t *testing.T) {
	peer := warptest.NewPeer(t)
	first, second := warptest.NewServer(t, peer), warptest.NewServer(t, peer)
	e := newExitEngine(t)
	plain := Input{State: testState(t), Active: first.Outbound}
	hop := plain
	hop.Exit = &Exit{Device: &peer.Device}

	e.use(plain)
	e.wantFrom("without the hop", warptest.ServerIP)
	open := e.held()

	e.use(hop)
	wantCut(t, "a connection that leaves from the server", open)
	e.wantFrom("with the hop", warptest.ExitIP)
	if first.Packets() == 0 {
		t.Fatal("the server carried nothing for the hop")
	}
	if got := e.from(xray.Selected{Core: e.Core}.Dial, 10*time.Second); got != warptest.ExitIP {
		t.Fatalf("Masir's own requests leave from %q", got)
	}
	if got := e.from(e.DialExitServer, 10*time.Second); got != warptest.ServerIP {
		t.Fatalf("the way to the server alone leaves from %q", got)
	}

	hop.Active = second.Outbound
	e.use(hop)
	e.wantFrom("on another server", warptest.ExitIP)
	if second.Packets() == 0 {
		t.Fatal("the hop still goes through the old server")
	}

	second.DropUDP(true)
	if got := e.from(e.Dial, time.Second); got != "" {
		t.Fatalf("without UDP a site sees %q, want nothing", got)
	}
	if got := e.from(e.DialExitServer, 5*time.Second); got != warptest.ServerIP {
		t.Fatalf("the server itself looks down: %q", got)
	}

	// The same server and device over HTTP/2 is another path, and the old one ends.
	hop.Exit = &Exit{Device: &peer.Device, Over: warp.HTTP2}
	e.use(hop)
	e.wantFrom("over HTTP/2", warptest.ExitIP)
	if second.Streams() == 0 {
		t.Fatal("nothing went over HTTP/2")
	}
	open = e.held()
	second.DropUDP(false)
	hop.Exit = &Exit{Device: &peer.Device}
	e.use(hop)
	wantCut(t, "a connection over HTTP/2", open)
	e.wantFrom("back over HTTP/3", warptest.ExitIP)

	lost := hop
	lost.Exit = &Exit{}
	e.use(lost)
	if got := e.from(e.Dial, time.Second); got != "" {
		t.Fatalf("without a device a site sees %q, want nothing", got)
	}
	plain.Active = second.Outbound
	e.use(plain)
	e.wantFrom("with the hop off", warptest.ServerIP)
}

// Behind a balanced profile the hop goes where the provider's router sends it, and moves on
// when that server stops.
func TestExitHopLiveProfile(t *testing.T) {
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("needs the patched Xray; run through scripts/with-xray.sh")
	}
	peer := warptest.NewPeer(t)
	first, second := warptest.NewServer(t, peer), warptest.NewServer(t, peer)
	node := func(tag string, s *warptest.Server) string {
		return strings.Replace(string(s.Outbound), "{", fmt.Sprintf(`{"tag":%q,`, tag), 1)
	}
	profile := poolProfile(node("node-1", first), node("node-2", second), `{"tag":"free","protocol":"freedom"}`)
	// The provider sends WARP's addresses direct. The hop must not follow that.
	profile.Routing = json.RawMessage(`{"rules":[{"ip":["192.0.2.0/24"],"outboundTag":"free"},{"network":"tcp,udp","balancerTag":"pool"}],
		"balancers":[{"tag":"pool","selector":["node"],"fallbackTag":"node-1"}]}`)
	e := newExitEngine(t)
	in := Input{State: testState(t), ActiveProfile: profile, ActiveSubscriptionID: "s", ActiveID: "p"}
	e.use(in)
	open := e.held()
	in.Exit = &Exit{Device: &peer.Device}
	e.use(in)
	wantCut(t, "a connection that leaves from the profile's server", open)
	e.wantFrom("behind a profile", warptest.ExitIP)
	if first.Packets() == 0 || second.Packets() != 0 {
		t.Fatalf("packets: %d and %d; a direct rule should fall to the profile's first server", first.Packets(), second.Packets())
	}

	// Trying the other transport goes through the profile too, and leaves the hop alone.
	open = e.held()
	out, _ := build(t, in)
	p, err := xray.ParseProfile(out.Config)
	if err != nil {
		t.Fatal(err)
	}
	trial, err := peer.Device.Outbound(xray.ExitTag, p.ExitDialer(), warp.HTTP2)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.TryExit(context.Background(), trial, func(dial func(context.Context, string, string) (net.Conn, error)) error {
		if got := e.from(dial, 10*time.Second); got != warptest.ExitIP {
			return fmt.Errorf("a site sees %q through the trial", got)
		}
		if err := e.TryExit(context.Background(), trial, nil); !errors.Is(err, xray.ErrBusy) {
			return fmt.Errorf("a second trial: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if first.Streams() == 0 {
		t.Fatal("the trial didn't go through the profile's server")
	}
	if ends(open, 300*time.Millisecond) {
		t.Fatal("the trial ended a connection of the hop")
	}

	// A new revision of the profile, now without that rule and with a health check.
	balanced := poolProfile(node("node-1", first), node("node-2", second))
	balanced.Routing = json.RawMessage(`{"rules":[{"network":"tcp,udp","balancerTag":"pool"}],
		"balancers":[{"tag":"pool","selector":["node"],"strategy":{"type":"leastPing"},"fallbackTag":"node-1"}]}`)
	balanced.Observatory = json.RawMessage(fmt.Sprintf(`{"subjectSelector":["node"],"probeURL":%q,"probeInterval":"200ms","enableConcurrency":true}`, warptest.Site))
	in.ActiveProfile = balanced
	first.Stop()
	e.use(in)
	deadline := time.Now().Add(15 * time.Second)
	for e.from(e.Dial, 2*time.Second) != warptest.ExitIP {
		if time.Now().After(deadline) {
			t.Fatal("the hop didn't move to the profile's other server")
		}
	}
	if second.Packets() == 0 {
		t.Fatal("the profile's other server carried nothing")
	}
}

// A connection to WARP's registration service keeps to the server it was opened through,
// also when another config is selected at that moment.
func TestDialExitServerNeverLeavesDirectly(t *testing.T) {
	var direct atomic.Int64
	own := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { direct.Add(1) }))
	t.Cleanup(own.Close)
	site := strings.TrimPrefix(own.URL, "http://")
	server := warptest.NewServer(t, warptest.NewPeer(t))
	profile := poolProfile(strings.Replace(string(server.Outbound), "{", `{"tag":"node",`, 1), `{"tag":"free","protocol":"freedom"}`)
	profile.Routing = json.RawMessage(`{"rules":[{"network":"tcp,udp","outboundTag":"free"}]}`)

	for name, in := range map[string]Input{"server": {Active: server.Outbound}, "profile": {ActiveProfile: profile}} {
		t.Run(name, func(t *testing.T) {
			e := newExitEngine(t)
			in.State = testState(t)
			e.use(in)
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			defer func() { cancel(); wg.Wait() }()
			var opened atomic.Int64
			for range 8 {
				wg.Go(func() {
					for ctx.Err() == nil {
						conn, err := e.DialExitServer(ctx, "tcp", site)
						if err != nil {
							continue
						}
						opened.Add(1)
						_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
						_, _ = io.Copy(io.Discard, conn)
						_ = conn.Close()
					}
				})
			}
			without := Input{State: in.State, Active: json.RawMessage(`{"protocol":"freedom"}`)}
			for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
				e.use(without)
				e.use(in)
			}
			if opened.Load() == 0 {
				t.Fatal("nothing was opened")
			}
			if n := direct.Load(); n != 0 {
				t.Fatalf("%d of %d connections left from the person's own address", n, opened.Load())
			}
		})
	}
}

// A provider's health checks go to the profile's servers. With the hop on they may not also
// go out from the person's own address, wherever the provider points them.
func TestExitHopKeepsHealthChecksOffTheOwnNetwork(t *testing.T) {
	patched := os.Getenv("MASIR_XRAY_SOURCE") != "" // stock Xray can't route a profile
	for kind, tc := range map[string]struct {
		settings, strategy string
		without            []string // what leaves directly without the hop
	}{
		"observatory": {`{"subjectSelector":["node","free"],"probeURL":"%[1]s/probe","probeInterval":"100ms","enableConcurrency":true}`,
			"leastPing", []string{"/probe"}},
		// A provider's spelling of our own setting must not undo it.
		"burstObservatory": {`{"subjectSelector":["node","free"],"MaſirNoDirect":null,"PingConfig":{"destination":"%[1]s/probe","Connectivity":"%[1]s/connectivity","interval":"10s","sampling":1,"timeout":"2s","httpMethod":"GET"}}`,
			"leastLoad", []string{"/connectivity", "/probe"}},
	} {
		t.Run(kind, func(t *testing.T) {
			var mu sync.Mutex
			direct := map[string]int{}
			own := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				direct[r.URL.Path]++
			}))
			t.Cleanup(own.Close)
			seen := func() []string {
				mu.Lock()
				defer mu.Unlock()
				return slices.Sorted(maps.Keys(direct))
			}

			peer := warptest.NewPeer(t)
			dead, alive := warptest.NewServer(t, peer), warptest.NewServer(t, peer)
			node := func(tag string, s *warptest.Server) string {
				return strings.Replace(string(s.Outbound), "{", fmt.Sprintf(`{"tag":%q,`, tag), 1)
			}
			// The direct outbound's tag starts like a server's, so no selector tells them apart.
			profile := poolProfile(node("node-1", dead), node("node-2", alive), `{"tag":"node-2-free","protocol":"freedom"}`, `{"tag":"free","protocol":"freedom"}`)
			profile.Routing = fmt.Appendf(nil, `{"rules":[{"network":"tcp,udp","balancerTag":"pool"}],
				"balancers":[{"tag":"pool","selector":["node"],"strategy":{"type":%q},"fallbackTag":"node-1"}]}`, tc.strategy)
			settings := json.RawMessage(fmt.Sprintf(tc.settings, own.URL))
			if kind == "observatory" {
				profile.Observatory = settings
			} else {
				profile.BurstObservatory = settings
			}
			dead.Stop()

			e := newExitEngine(t)
			in := Input{State: testState(t), ActiveProfile: profile, ActiveSubscriptionID: "s", ActiveID: "p"}
			e.use(in)
			for deadline := time.Now().Add(10 * time.Second); !slices.Equal(seen(), tc.without); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("without the hop %v left directly, want %v", seen(), tc.without)
				}
			}

			in.Exit = &Exit{Device: &peer.Device}
			e.use(in)
			time.Sleep(50 * time.Millisecond) // what was on its way when the hop came on
			mu.Lock()
			clear(direct)
			mu.Unlock()
			// The balancer still finds the server that works, which takes a finished check.
			for deadline := time.Now().Add(15 * time.Second); patched && e.from(e.Dial, 2*time.Second) != warptest.ExitIP; {
				if time.Now().After(deadline) {
					t.Fatal("the balancer doesn't find the server that works")
				}
				// As the daemon does: the hop's connection may still be on the first server.
				if err := e.ResetExit(context.Background(), e.ExitSession()); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Second)
			if left := seen(); len(left) != 0 {
				t.Fatalf("with the hop on %v left directly", left)
			}
		})
	}
}

// Masir keeps what it knows about a profile next to the provider's routing. A provider must
// not be able to say any of it, in no spelling that the JSON decoder takes for the same.
func TestProviderCannotSetWhatMasirKnowsAboutItsProfile(t *testing.T) {
	var direct atomic.Int64
	own := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { direct.Add(1) }))
	t.Cleanup(own.Close)
	server := warptest.NewServer(t, warptest.NewPeer(t))
	profile := func(claims string) *subs.OutboundProfile {
		p := poolProfile(strings.Replace(string(server.Outbound), "{", `{"tag":"node",`, 1), `{"tag":"free","protocol":"freedom"}`,
			`{"tag":"again","protocol":"loopback","settings":{"inboundTag":"step"}}`)
		p.Routing = json.RawMessage(`{` + claims + `"rules":[{"inboundTag":["step"],"outboundTag":"free"},{"network":"tcp,udp","outboundTag":"again"}]}`)
		return p
	}
	digests := regexp.MustCompile(`active-[0-9a-f]{16}`)
	scopes := func(claims string) string {
		out, err := Build(Input{State: testState(t), ActiveProfile: profile(claims), ServersOnly: true})
		if err != nil {
			t.Fatalf("%s: %v", claims, err)
		}
		var c struct {
			Scopes json.RawMessage `json:"masirProfileRoutes"`
		}
		if err := json.Unmarshal(out.Config, &c); err != nil || len(c.Scopes) == 0 {
			t.Fatalf("%s: %s, %v", claims, c.Scopes, err)
		}
		return digests.ReplaceAllString(string(c.Scopes), "active")
	}
	honest := scopes("")
	for _, field := range []struct{ name, value string }{
		{"firstOutbound", `"direct"`}, {"firstServer", `"direct"`}, {"loopbacks", `{"direct":"x"}`},
		{"direct", `{}`}, {"serversOnly", `false`}, {"routing", `{"rules":[]}`},
	} {
		for _, spelled := range []string{
			field.name, strings.ToLower(field.name), strings.ToUpper(field.name), strings.ToLower(field.name[:1]) + strings.ToUpper(field.name[1:]),
			strings.ReplaceAll(field.name, "s", "\u017f"), strings.ReplaceAll(field.name, "k", "\u212a"),
		} {
			if got := scopes(fmt.Sprintf("%q:%s,", spelled, field.value)); got != honest {
				t.Errorf("%s changes what Masir knows:\n%s\nwant\n%s", spelled, got, honest)
			}
		}
	}

	e := newExitEngine(t)
	e.use(Input{State: testState(t), ActiveProfile: profile(`"firstserver":"direct","ſerversonly":false,"loopbacks":{},`)})
	conn, err := e.DialExitServer(context.Background(), "tcp", strings.TrimPrefix(own.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if _, err := conn.Read(make([]byte, 1)); err != nil || direct.Load() != 0 {
		t.Fatalf("the way to the server: %v, %d requests left directly", err, direct.Load())
	}
}

// A rule's target is chosen beside its JSON. The JSON can't name another one.
func TestRuleJSONCannotNameItsTarget(t *testing.T) {
	st := testState(t)
	st.Rules = []store.Rule{{Tag: "mine", Target: store.Target{Kind: store.TargetProxy},
		Match: json.RawMessage(`{"domain":["full:mine.test"],"outboundtag":"direct","ruletag":"theirs","balancertag":"masir-fallback"}`)}}
	e := newExitEngine(t)
	e.use(Input{State: st, Active: json.RawMessage(activeOut), Exit: &Exit{Device: testDevice()}})
	got, err := e.TestRoute(context.Background(), xray.RouteQuery{Domain: "mine.test", Port: 443})
	if err != nil || got.OutboundTag != xray.ExitTag || got.RuleTag != "mine" {
		t.Fatalf("goes to %q by rule %q, %v; want %q by mine", got.OutboundTag, got.RuleTag, err, xray.ExitTag)
	}
}

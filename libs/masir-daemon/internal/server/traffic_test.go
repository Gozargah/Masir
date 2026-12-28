package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestSelectConfigCollectsPreviousProxyTraffic(t *testing.T) {
	s := newTestServer(t)
	subID, cfgs := addSub(t, s, "Next")
	if err := s.subs.SetActive(subs.Active{SubscriptionID: "old", ConfigID: "old", Outbound: []byte(`{"protocol":"freedom"}`)}); err != nil {
		t.Fatal(err)
	}
	on(t, s)
	if _, err := s.SetFallback(context.Background(), &pb.SetFallbackRequest{Fallback: pb.Fallback_FALLBACK_PROXY}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRouting(context.Background(), &pb.AddRoutingRequest{RuleTag: "test-proxy", RuleJson: `{"ip":["127.0.0.1/32"]}`, Target: "proxy"}); err != nil {
		t.Fatal(err)
	}
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		conn, err := echo.Accept()
		if err == nil {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		}
	}()
	conn, err := s.xray.Dial(context.Background(), "tcp", echo.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("traffic for the old server")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, len("traffic for the old server"))); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		raw, _, ok, err := s.xray.OutboundTraffic(context.Background())
		if err != nil || !ok {
			t.Fatalf("outbound stats: ok=%v err=%v", ok, err)
		}
		if raw["proxy"].Up > 0 && raw["proxy"].Down > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("proxy traffic was not counted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := s.SelectConfig(context.Background(), &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgs["Next"]}); err != nil {
		t.Fatal(err)
	}
	s.trafficMu.Lock()
	defer s.trafficMu.Unlock()
	if got := s.cumulativeServer["old/old"]; got.Up == 0 || got.Down == 0 {
		t.Fatalf("previous server did not receive its pending traffic: %+v", got)
	}
	if got := s.cumulativeServer[subID+"/"+cfgs["Next"]]; got.Up != 0 || got.Down != 0 {
		t.Fatalf("new server received old traffic: %+v", got)
	}
}

func TestWaitingCollectorDoesNotHoldStateLock(t *testing.T) {
	s := newTestServer(t)
	s.collectMu.Lock()
	done := make(chan struct{})
	go func() { s.collectTraffic(context.Background()); close(done) }()
	// Once the collector has had time to reach collectMu, status must remain readable.
	time.Sleep(50 * time.Millisecond)
	read := make(chan struct{})
	go func() { _ = s.status(); close(read) }()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
		s.collectMu.Unlock()
		t.Fatal("status blocked behind traffic collection")
	}
	s.collectMu.Unlock()
	<-done
}

func TestRateIsBytesPerSecondBetweenReadings(t *testing.T) {
	t0 := time.Now()
	prev := TrafficReading{Up: 1000, Down: 5000, Valid: true}
	cur := TrafficReading{Up: 1500, Down: 9000, Valid: true}
	got := rate(prev, t0, cur, t0.Add(500*time.Millisecond))
	if got == nil || got.UplinkBps != 1000 || got.DownlinkBps != 8000 || got.UplinkTotal != 1500 || got.DownlinkTotal != 9000 {
		t.Fatalf("got %+v", got)
	}
}

func TestRateWaitsForAFirstReading(t *testing.T) {
	if rate(TrafficReading{}, time.Time{}, TrafficReading{Up: 1, Valid: true}, time.Now()) != nil {
		t.Fatal("a rate without an earlier reading")
	}
}

func TestRateCountsFromZeroAfterARestart(t *testing.T) {
	t0 := time.Now()
	prev := TrafficReading{Up: 9000, Down: 9000, Valid: true}
	cur := TrafficReading{Up: 100, Down: 300, Valid: true}
	got := rate(prev, t0, cur, t0.Add(time.Second))
	if got.UplinkBps != 100 || got.DownlinkBps != 300 {
		t.Fatalf("got %+v", got)
	}
}

func TestOutboundTrafficAccumulationAndRestart(t *testing.T) {
	s := New(xray.New(""), identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})

	// Reading 1 (generation 1, fresh start)
	raw1 := map[string]xray.Traffic{
		"proxy":  {Up: 100, Down: 200},
		"direct": {Up: 50, Down: 60},
	}
	s.updateTraffic(raw1, 1, true, "sub1", "cfg1", nil)

	s.trafficMu.Lock()
	if got := s.cumulativeOutbound["proxy"]; got.Up != 100 || got.Down != 200 {
		t.Fatalf("expected proxy 100/200, got %+v", got)
	}
	if got := s.cumulativeServer["sub1/cfg1"]; got.Up != 100 || got.Down != 200 {
		t.Fatalf("expected server sub1/cfg1 100/200, got %+v", got)
	}
	s.trafficMu.Unlock()

	// Reading 2 (generation 1, delta accumulation)
	raw2 := map[string]xray.Traffic{
		"proxy":  {Up: 150, Down: 250}, // +50 up, +50 down
		"direct": {Up: 70, Down: 80},   // +20 up, +20 down
	}
	s.updateTraffic(raw2, 1, true, "sub1", "cfg1", nil)

	s.trafficMu.Lock()
	if got := s.cumulativeOutbound["proxy"]; got.Up != 150 || got.Down != 250 {
		t.Fatalf("expected proxy 150/250, got %+v", got)
	}
	if got := s.cumulativeServer["sub1/cfg1"]; got.Up != 150 || got.Down != 250 {
		t.Fatalf("expected server sub1/cfg1 150/250, got %+v", got)
	}
	s.trafficMu.Unlock()

	// Reading 3 (generation 2, Xray restarted, server changed to sub1/cfg2)
	// New instance counters start from 0
	raw3 := map[string]xray.Traffic{
		"proxy":  {Up: 40, Down: 60},
		"direct": {Up: 10, Down: 15},
	}
	s.updateTraffic(raw3, 2, true, "sub1", "cfg2", nil)

	s.trafficMu.Lock()
	// Outbound proxy should be 150 + 40 = 190 up, 250 + 60 = 310 down
	if got := s.cumulativeOutbound["proxy"]; got.Up != 190 || got.Down != 310 {
		t.Fatalf("expected proxy 190/310 after restart, got %+v", got)
	}
	// Old server sub1/cfg1 should retain its traffic (survived restart)
	if got := s.cumulativeServer["sub1/cfg1"]; got.Up != 150 || got.Down != 250 {
		t.Fatalf("expected sub1/cfg1 to retain 150/250, got %+v", got)
	}
	// New server sub1/cfg2 should have 40/60
	if got := s.cumulativeServer["sub1/cfg2"]; got.Up != 40 || got.Down != 60 {
		t.Fatalf("expected sub1/cfg2 40/60, got %+v", got)
	}
	s.trafficMu.Unlock()

	// Reading 4: Pinned server rule tag
	pinnedTag := "sub-sub2-cfg3"
	tagToServer := map[string]string{pinnedTag: "sub2/cfg3"}
	raw4 := map[string]xray.Traffic{
		"proxy":   {Up: 40, Down: 60},
		pinnedTag: {Up: 300, Down: 400},
	}
	s.updateTraffic(raw4, 2, true, "sub1", "cfg2", tagToServer)

	s.trafficMu.Lock()
	if got := s.cumulativeServer["sub2/cfg3"]; got.Up != 300 || got.Down != 400 {
		t.Fatalf("expected pinned server sub2/cfg3 300/400, got %+v", got)
	}
	s.trafficMu.Unlock()

	// Reading 5: Stopped / Idle (ok = false)
	s.updateTraffic(nil, 0, false, "sub1", "cfg2", nil)
	s.trafficMu.Lock()
	// Cumulative values must remain intact
	if got := s.cumulativeOutbound["proxy"]; got.Up != 190 || got.Down != 310 {
		t.Fatalf("expected proxy to remain 190/310 when stopped, got %+v", got)
	}
	if got := s.cumulativeServer["sub1/cfg1"]; got.Up != 150 || got.Down != 250 {
		t.Fatalf("expected sub1/cfg1 to remain 150/250 when stopped, got %+v", got)
	}
	s.trafficMu.Unlock()
}

func TestGetOutboundTrafficRPC(t *testing.T) {
	s := New(xray.New(""), identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})

	s.trafficMu.Lock()
	s.cumulativeOutbound["direct"] = xray.Traffic{Up: 10, Down: 20}
	s.cumulativeOutbound["proxy"] = xray.Traffic{Up: 100, Down: 200}
	s.cumulativeServer["s1/c2"] = xray.Traffic{Up: 30, Down: 40}
	s.cumulativeServer["s1/c1"] = xray.Traffic{Up: 50, Down: 60}
	s.trafficMu.Unlock()

	resp, err := s.GetOutboundTraffic(context.Background(), &pb.GetOutboundTrafficRequest{})
	if err != nil {
		t.Fatalf("GetOutboundTraffic error: %v", err)
	}

	if len(resp.Outbounds) != 2 {
		t.Fatalf("expected 2 outbounds, got %d", len(resp.Outbounds))
	}
	// Verify sorted order
	if resp.Outbounds[0].Tag != "direct" || resp.Outbounds[1].Tag != "proxy" {
		t.Fatalf("unexpected outbounds order: %+v", resp.Outbounds)
	}
	if resp.Outbounds[1].UplinkBytes != 100 || resp.Outbounds[1].DownlinkBytes != 200 {
		t.Fatalf("unexpected proxy bytes: %+v", resp.Outbounds[1])
	}

	if len(resp.Servers) != 2 {
		t.Fatalf("expected 2 servers, got %d", len(resp.Servers))
	}
	// Verify sorted by (SubscriptionId, ConfigId)
	if resp.Servers[0].SubscriptionId != "s1" || resp.Servers[0].ConfigId != "c1" {
		t.Fatalf("expected first server s1/c1, got %+v", resp.Servers[0])
	}
	if resp.Servers[0].UploadBytes != 50 || resp.Servers[0].DownloadBytes != 60 {
		t.Fatalf("unexpected s1/c1 bytes: %+v", resp.Servers[0])
	}
	if resp.Servers[1].SubscriptionId != "s1" || resp.Servers[1].ConfigId != "c2" {
		t.Fatalf("expected second server s1/c2, got %+v", resp.Servers[1])
	}
}

func TestOutboundTrafficInStatusAndSubscriptionsRPC(t *testing.T) {
	s := newTestServer(t)
	subID, cfgs := addSub(t, s, "ServerA")
	cfgID := cfgs["ServerA"]

	// Select the server as active
	if _, err := s.SelectConfig(context.Background(), &pb.SelectConfigRequest{
		SubscriptionId: subID,
		ConfigId:       cfgID,
	}); err != nil {
		t.Fatalf("SelectConfig error: %v", err)
	}

	// Populate cumulative traffic
	s.trafficMu.Lock()
	s.cumulativeOutbound["proxy"] = xray.Traffic{Up: 500, Down: 1000}
	s.cumulativeServer[subID+"/"+cfgID] = xray.Traffic{Up: 500, Down: 1000}
	s.trafficMu.Unlock()

	// 1. GetStatus
	statusResp, err := s.GetStatus(context.Background(), &pb.GetStatusRequest{})
	if err != nil {
		t.Fatalf("GetStatus error: %v", err)
	}
	var foundProxy bool
	for _, ot := range statusResp.Status.OutboundTraffic {
		if ot.Tag == "proxy" {
			foundProxy = true
			if ot.UplinkBytes != 500 || ot.DownlinkBytes != 1000 {
				t.Fatalf("unexpected proxy bytes in status: %+v", ot)
			}
		}
	}
	if !foundProxy {
		t.Fatalf("proxy not found in status outbound_traffic: %+v", statusResp.Status.OutboundTraffic)
	}

	// 2. ListSubscriptions(include_configs: true)
	listResp, err := s.ListSubscriptions(context.Background(), &pb.ListSubscriptionsRequest{IncludeConfigs: true})
	if err != nil {
		t.Fatalf("ListSubscriptions error: %v", err)
	}
	if len(listResp.Subscriptions) == 0 || len(listResp.Subscriptions[0].Configs) == 0 {
		t.Fatalf("expected at least one subscription with configs: %+v", listResp)
	}
	cfg := listResp.Subscriptions[0].Configs[0]
	if cfg.UploadBytes != 500 || cfg.DownloadBytes != 1000 {
		t.Fatalf("expected 500/1000 upload/download bytes on config, got %d/%d", cfg.UploadBytes, cfg.DownloadBytes)
	}

	// 3. GetActiveConfig
	actResp, err := s.GetActiveConfig(context.Background(), &pb.GetActiveConfigRequest{})
	if err != nil {
		t.Fatalf("GetActiveConfig error: %v", err)
	}
	if actResp.Config == nil || actResp.Config.UploadBytes != 500 || actResp.Config.DownloadBytes != 1000 {
		t.Fatalf("expected 500/1000 upload/download bytes on active config, got %+v", actResp.Config)
	}
}

func TestTrafficSurvivesXrayPowerCycle(t *testing.T) {
	s := newTestServer(t)
	subID, cfgs := addSub(t, s, "Alpha")
	cfgID := cfgs["Alpha"]

	if _, err := s.SelectConfig(context.Background(), &pb.SelectConfigRequest{
		SubscriptionId: subID,
		ConfigId:       cfgID,
	}); err != nil {
		t.Fatalf("SelectConfig error: %v", err)
	}

	on(t, s)
	if !s.xray.Running() {
		t.Fatal("expected Xray to be running")
	}

	// Simulate traffic collected while running
	s.trafficMu.Lock()
	s.cumulativeOutbound["proxy"] = xray.Traffic{Up: 2048, Down: 4096}
	s.cumulativeServer[subID+"/"+cfgID] = xray.Traffic{Up: 2048, Down: 4096}
	s.trafficMu.Unlock()

	// Power off (stops Xray)
	if _, err := s.SetPower(context.Background(), &pb.SetPowerRequest{On: false}); err != nil {
		t.Fatalf("SetPower(false) error: %v", err)
	}
	if s.xray.Running() {
		t.Fatal("expected Xray to be stopped")
	}

	// Traffic should still be reported when stopped/idle
	respOff, err := s.GetOutboundTraffic(context.Background(), &pb.GetOutboundTrafficRequest{})
	if err != nil {
		t.Fatalf("GetOutboundTraffic when stopped error: %v", err)
	}
	if len(respOff.Servers) != 1 || respOff.Servers[0].UploadBytes != 2048 || respOff.Servers[0].DownloadBytes != 4096 {
		t.Fatalf("unexpected traffic while stopped: %+v", respOff)
	}

	// Power on (restarts Xray)
	on(t, s)
	if !s.xray.Running() {
		t.Fatal("expected Xray to be running again")
	}

	// Traffic must survive the power cycle
	respOn, err := s.GetOutboundTraffic(context.Background(), &pb.GetOutboundTrafficRequest{})
	if err != nil {
		t.Fatalf("GetOutboundTraffic when restarted error: %v", err)
	}
	if len(respOn.Servers) != 1 || respOn.Servers[0].UploadBytes != 2048 || respOn.Servers[0].DownloadBytes != 4096 {
		t.Fatalf("traffic did not survive restart: %+v", respOn)
	}
}

// A provider that changes its list at every refresh gives each profile new outbound tags.
// The old ones must leave the counters and the status, and take no traffic with them.
func TestReplacedProfilesLeaveOnlyTheirTraffic(t *testing.T) {
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("needs the patched Xray; run through scripts/with-xray.sh")
	}
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()

	s := newTestServer(t)
	ctx := context.Background()
	s.state.Settings.Power = true
	s.state.Settings.Fallback = store.FallbackProxy
	s.state.Settings.RulesEnabled = true
	s.state.Rules = []store.Rule{{Tag: "echo", Match: json.RawMessage(`{"ip":["127.0.0.1/32"]}`), Target: store.Target{Kind: store.TargetProxy}}}
	use := func(revision int) {
		t.Helper()
		profile := &subs.OutboundProfile{
			Outbounds: []json.RawMessage{
				json.RawMessage(fmt.Sprintf(`{"tag":"node-%d","protocol":"freedom"}`, revision)),
				json.RawMessage(`{"tag":"spare","protocol":"freedom"}`),
			},
			Routing: json.RawMessage(`{}`),
		}
		if err := s.subs.SetActive(subs.Active{SubscriptionID: "feed", ConfigID: "pool", Outbound: []byte(`{"protocol":"freedom"}`), Profile: profile}); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		err := s.reconcileLocked(ctx)
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	const message = "some traffic"
	exchange := func(conn net.Conn) {
		t.Helper()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte(message)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(conn, make([]byte, len(message))); err != nil {
			t.Fatal(err)
		}
	}
	dial := func() net.Conn {
		t.Helper()
		conn, err := s.xray.Dial(ctx, "tcp", echo.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	var sent uint64
	send := func() {
		t.Helper()
		conn := dial()
		defer conn.Close()
		exchange(conn)
		sent += uint64(len(message))
	}
	wantTotal := func(when string) {
		t.Helper()
		var got xray.Traffic
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			s.collectTraffic(ctx)
			if got = s.serverTraffic("feed", "pool"); got == (xray.Traffic{Up: sent, Down: sent}) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: total = %+v, want %d each way", when, got, sent)
			}
		}
	}
	size := func() (counters, status int) {
		t.Helper()
		raw, _, ok, err := s.xray.OutboundTraffic(ctx)
		if err != nil || !ok {
			t.Fatalf("outbound stats: ok=%v err=%v", ok, err)
		}
		return len(raw), len(s.status().OutboundTraffic)
	}

	use(0)
	send()
	wantTotal("first profile")
	counters, status := size()
	_, gen, _, _ := s.xray.OutboundTraffic(ctx)

	// One connection outlives its profile, and its traffic still counts.
	open := dial()
	defer open.Close()
	exchange(open)
	sent += uint64(len(message))
	const revisions = 15
	for i := 1; i <= revisions; i++ {
		use(i)
		send()
	}
	wantTotal("after the changes")
	if grown, _ := size(); grown < counters+revisions {
		t.Fatalf("setup: %d counters after %d changes, want them to pile up first", grown, revisions)
	}

	// The connection's own profile keeps two outbounds, each counted once or twice.
	settled := func(extra int) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			s.collectTraffic(ctx)
			c, st := size()
			if c <= counters+extra && st <= status+extra {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("still %d counters and %d in the status, from %d and %d", c, st, counters, status)
			}
		}
	}
	settled(3)
	wantTotal("after the old counters left")
	exchange(open)
	sent += uint64(len(message))
	wantTotal("a connection of a replaced profile")
	open.Close()
	settled(0)
	wantTotal("after the last connection ended")

	// A profile that comes back counts from zero, and that adds to the total.
	use(1)
	send()
	wantTotal("a profile that came back")
	if _, now, _, _ := s.xray.OutboundTraffic(ctx); now != gen {
		t.Fatal("Xray restarted, which clears the counters by itself")
	}

	// Xray can also stop before the old counters could go.
	use(2)
	if err := s.xray.Close(); err != nil {
		t.Fatal(err)
	}
	use(3)
	settled(0)
	wantTotal("after a restart")
}

// Xray can stop before a pinned server's counters could go. Its row must not outlive them.
func TestRowsOfRemovedServersEndWithXray(t *testing.T) {
	s := newTestServer(t)
	pins := map[string]string{"sub-s1-gone": "s1/gone", "sub-s1-kept": "s1/kept"}
	s.updateTraffic(map[string]xray.Traffic{"sub-s1-gone": {Up: 5, Down: 7}, "sub-s1-kept": {Up: 1, Down: 2}, "proxy": {Up: 3, Down: 4}}, 1, true, "", "", pins)
	s.updateTraffic(map[string]xray.Traffic{"sub-s1-kept": {Up: 1, Down: 2}}, 2, true, "", "", pins)

	if row, ok := s.cumulativeOutbound["sub-s1-gone"]; ok {
		t.Fatalf("the removed server still has a row: %+v", row)
	}
	if got := s.cumulativeOutbound["sub-s1-kept"]; got != (xray.Traffic{Up: 2, Down: 4}) {
		t.Fatalf("a server that still runs = %+v, want both readings", got)
	}
	if got := s.cumulativeOutbound["proxy"]; got != (xray.Traffic{Up: 3, Down: 4}) {
		t.Fatalf("the selected server's row = %+v", got)
	}
	if got := s.serverTraffic("s1", "gone"); got != (xray.Traffic{Up: 5, Down: 7}) {
		t.Fatalf("the removed server's total = %+v", got)
	}
}

// A connection can outlive the rule that pinned its server. What it still sends belongs to
// that server, and its row is forgotten once the connection ends.
func TestAnUnpinnedServerKeepsCountingItsOpenConnections(t *testing.T) {
	s := newTestServer(t)
	const tag = "sub-s1-c1"
	total := func(want uint64) {
		t.Helper()
		if got := s.serverTraffic("s1", "c1"); got != (xray.Traffic{Up: want, Down: 2 * want}) {
			t.Fatalf("the server's total = %+v, want %d up and %d down", got, want, 2*want)
		}
	}
	read := func(gen, up uint64, pins map[string]string) {
		s.updateTraffic(map[string]xray.Traffic{tag: {Up: up, Down: 2 * up}}, gen, true, "", "", pins)
	}
	pins := map[string]string{tag: "s1/c1"}
	read(1, 5, pins)
	read(1, 12, nil) // no rule pins it now
	total(12)

	// Nothing may stay behind once the counters are gone, whichever way they go.
	s.dropOutbounds([]string{tag})
	if row, ok := s.cumulativeOutbound[tag]; ok || len(s.outboundServer) != 0 {
		t.Fatalf("after it was forgotten: row %+v, servers %v", row, s.outboundServer)
	}
	total(12)
	read(1, 3, pins)
	s.updateTraffic(map[string]xray.Traffic{"proxy": {}}, 2, true, "", "", nil)
	if len(s.outboundServer) != 0 {
		t.Fatalf("after Xray restarted: servers %v", s.outboundServer)
	}
	total(15)
}

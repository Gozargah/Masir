package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/invitation"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
)

type starDaemon struct {
	*fakeDaemon
	status *pb.Status
	custom bool
}

func (f *starDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: f.status}, nil
}
func (f *starDaemon) SetPower(context.Context, *pb.SetPowerRequest, ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	return &pb.SetPowerResponse{}, nil
}
func (f *starDaemon) SetTunEnabled(context.Context, *pb.SetTunEnabledRequest, ...grpc.CallOption) (*pb.SetTunEnabledResponse, error) {
	return &pb.SetTunEnabledResponse{}, nil
}
func (f *starDaemon) TestLatency(context.Context, *pb.TestLatencyRequest, ...grpc.CallOption) (*pb.TestLatencyResponse, error) {
	return &pb.TestLatencyResponse{LatencyMs: 42}, nil
}
func (f *starDaemon) GetSubscription(context.Context, *pb.GetSubscriptionRequest, ...grpc.CallOption) (*pb.GetSubscriptionResponse, error) {
	return &pb.GetSubscriptionResponse{Subscription: &pb.Subscription{Id: "sub"}}, nil
}
func (f *starDaemon) TestRouting(context.Context, *pb.TestRoutingRequest, ...grpc.CallOption) (*pb.TestRoutingResponse, error) {
	return &pb.TestRoutingResponse{OutboundTag: "direct", Matched: true, MatchedUserRule: f.custom}, nil
}
func (f *starDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest, ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	return &pb.ListSubscriptionsResponse{Subscriptions: []*pb.Subscription{{Id: "sub", Configs: []*pb.SubscriptionConfig{{Id: "cfg", Name: "Test"}}}}}, nil
}
func (f *starDaemon) SelectConfig(context.Context, *pb.SelectConfigRequest, ...grpc.CallOption) (*pb.SelectConfigResponse, error) {
	return &pb.SelectConfigResponse{}, nil
}

func (f *starDaemon) ListRoutingRules(context.Context, *pb.ListRoutingRulesRequest, ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	return &pb.ListRoutingRulesResponse{Rules: []*pb.RoutingRule{{RuleTag: "web", RuleJson: `{"domain":["full:example.test"]}`, Target: "direct"}}}, nil
}

func (f *starDaemon) AddRouting(context.Context, *pb.AddRoutingRequest, ...grpc.CallOption) (*pb.AddRoutingResponse, error) {
	return &pb.AddRoutingResponse{}, nil
}

func (f *starDaemon) AlterRouting(context.Context, *pb.AlterRoutingRequest, ...grpc.CallOption) (*pb.AlterRoutingResponse, error) {
	return &pb.AlterRoutingResponse{}, nil
}

func (f *starDaemon) UpdateSubscription(context.Context, *pb.UpdateSubscriptionRequest, ...grpc.CallOption) (*pb.UpdateSubscriptionResponse, error) {
	return &pb.UpdateSubscriptionResponse{Subscription: &pb.Subscription{Id: "sub", ConfigCount: 1}}, nil
}

func setupStarDaemon(t *testing.T) *starDaemon {
	t.Helper()
	home := t.TempDir()
	for _, env := range []string{"HOME", "APPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(env, home)
	}
	t.Setenv("CI", "")
	t.Setenv("TERM", "xterm")
	old, tty := cachedClient, starInteractive
	t.Cleanup(func() { cachedClient, starInteractive = old, tty })
	f := &starDaemon{fakeDaemon: newFakeDaemon(), status: &pb.Status{XrayRunning: true, Settings: &pb.Settings{Power: true}, ActiveConfigId: "cfg", ActiveSubscriptionId: "sub"}}
	close(f.gate("cfg"))
	cachedClient = f
	return f
}

func TestStarAfterInteractiveWins(t *testing.T) {
	f := setupStarDaemon(t)
	check := func(cmd func(args) error, a args, want bool) string {
		t.Helper()
		out := updateOutput(t, func() error { return cmd(a) })
		if strings.Contains(out, "Star on GitHub") != want {
			t.Fatalf("want invitation=%v, output %q", want, out)
		}
		return out
	}
	proxy := args{flags: map[string][]string{"proxy": {"true"}}}
	route := args{pos: []string{"example.test"}}
	check(cmdConnect, proxy, false) // piped output must not count
	starInteractive = func() bool { return true }
	t.Setenv("CI", "true")
	check(cmdConnect, proxy, false)
	t.Setenv("CI", "")
	out := check(cmdUse, args{pos: []string{"cfg"}, flags: map[string][]string{"json": {"true"}}}, false)
	if !json.Valid([]byte(out)) {
		t.Fatalf("invalid JSON %q", out)
	}
	check(cmdRulesTest, route, false) // default route
	f.custom = true
	f.status.LastError = "failed to apply"
	check(cmdRulesTest, route, false)
	f.status.LastError = ""
	check(cmdConnect, proxy, false)
	check(cmdUse, args{flags: map[string][]string{"fastest": {"true"}}}, false)
	out = check(cmdRulesTest, route, true)
	if !strings.Contains(out, "Thanks for using Masir!") || !strings.Contains(out, invitation.Repository) || strings.Index(out, "example.test") > strings.Index(out, "Thanks") {
		t.Fatalf("missing thank-you after result %q", out)
	}
	t.Log(out)
	check(cmdConnect, proxy, false)
}

func TestStarCountsOnlyAppliedRuleChanges(t *testing.T) {
	f := setupStarDaemon(t)
	starInteractive = func() bool { return true }
	run := func(cmd func(args) error, a args) bool {
		t.Helper()
		return strings.Contains(updateOutput(t, func() error { return cmd(a) }), "Star on GitHub")
	}
	add := args{flags: map[string][]string{"domain": {"example.org"}, "outbound": {"direct"}}}
	edit := args{pos: []string{"web"}, flags: map[string][]string{"outbound": {"block"}}}
	noop := args{pos: []string{"web"}, flags: map[string][]string{"outbound": {"direct"}}}
	if run(cmdConnect, args{flags: map[string][]string{"proxy": {"true"}}}) || run(cmdRulesAdd, add) || run(cmdRulesEdit, edit) {
		t.Fatal("counted changes while routing rules were disabled")
	}
	f.status.Settings.RulesEnabled = true
	if run(cmdRulesEdit, noop) || run(cmdRulesAdd, add) || !run(cmdRulesEdit, edit) {
		t.Fatal("expected only the third successful action to show the invitation")
	}
}

func TestStarSubscriptionRefreshNeedsVerifiedConnection(t *testing.T) {
	setupStarDaemon(t)
	starInteractive = func() bool { return true }
	for range 3 {
		out := updateOutput(t, func() error { return cmdSubUpdate(args{}) })
		if strings.Contains(out, "Star on GitHub") {
			t.Fatal("offered before verified connection")
		}
	}
	out := updateOutput(t, func() error { return cmdConnect(args{flags: map[string][]string{"proxy": {"true"}}}) })
	if !strings.Contains(out, "Star on GitHub") {
		t.Fatal("subscription refreshes did not count")
	}
}

func TestStarSubscriptionRefreshSkipsOfferWhenActiveStale(t *testing.T) {
	f := setupStarDaemon(t)
	starInteractive = func() bool { return true }
	if out := updateOutput(t, func() error { return cmdConnect(args{flags: map[string][]string{"proxy": {"true"}}}) }); strings.Contains(out, "Star on GitHub") {
		t.Fatalf("unexpected early offer: %q", out)
	}
	if out := updateOutput(t, func() error { return cmdSubUpdate(args{}) }); strings.Contains(out, "Star on GitHub") {
		t.Fatalf("unexpected early offer on second win: %q", out)
	}
	f.status.ActiveStale = true
	if out := updateOutput(t, func() error { return cmdSubUpdate(args{}) }); strings.Contains(out, "Star on GitHub") {
		t.Fatalf("offered invitation while ActiveStale: %q", out)
	}
	f.status.ActiveStale = false
	if out := updateOutput(t, func() error { return cmdSubUpdate(args{}) }); !strings.Contains(out, "Star on GitHub") {
		t.Fatalf("expected invitation once healthy again: %q", out)
	}
}

func TestStarNeedsHealthyConnection(t *testing.T) {
	if healthyForStar(nil) || verifiedForStar(nil, &connectivity{Internet: probeResult{OK: true}, Proxy: probeResult{OK: true}}) {
		t.Fatal("nil status must not be healthy or panic")
	}
	st := &pb.Status{XrayRunning: true, Settings: &pb.Settings{Power: true}, ActiveConfigId: "id"}
	good := probeResult{OK: true}
	for _, c := range []*connectivity{nil, {Proxy: good}, {Internet: good}, {Internet: good, Proxy: good, SubscriptionIssue: "expired"}, {Internet: good, Proxy: good, NamesFail: true}} {
		if verifiedForStar(st, c) {
			t.Fatalf("accepted %v", c)
		}
	}
	c := &connectivity{Internet: good, Proxy: good}
	if !verifiedForStar(st, c) {
		t.Fatal("healthy connection rejected")
	}
	for _, warn := range []func(*pb.Status){
		func(s *pb.Status) { s.XrayRunning = false }, func(s *pb.Status) { s.ActiveStale = true },
		func(s *pb.Status) { s.FellBackRules = 1 }, func(s *pb.Status) { s.LastError = "failed" },
		func(s *pb.Status) { s.Settings.Tun = true }, func(s *pb.Status) { s.Settings.Power = false },
		func(s *pb.Status) { s.RuleProblems = []*pb.RuleProblem{{Suspended: true}} },
	} {
		s := &pb.Status{XrayRunning: true, Settings: &pb.Settings{Power: true}, ActiveConfigId: "id"}
		warn(s)
		if verifiedForStar(s, c) {
			t.Fatalf("accepted warning: %v", s)
		}
	}
}

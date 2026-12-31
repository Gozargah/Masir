package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// routeDaemon answers every test of a destination with res.
type routeDaemon struct {
	*editRulesDaemon
	status *pb.Status
	res    *pb.TestRoutingResponse
	err    error
	asked  []*pb.TestRoutingRequest
}

func (d *routeDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: d.status}, nil
}

func (d *routeDaemon) TestRouting(_ context.Context, req *pb.TestRoutingRequest, _ ...grpc.CallOption) (*pb.TestRoutingResponse, error) {
	d.asked = append(d.asked, req)
	return d.res, d.err
}

func (d *routeDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest, ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	return &pb.ListSubscriptionsResponse{Subscriptions: []*pb.Subscription{{Id: "s1", Name: "Work", Configs: []*pb.SubscriptionConfig{{Id: "c1", Name: "London"}, {Id: "c2", Name: "Berlin"}}}}}, nil
}

func (d *routeDaemon) GetSubscription(context.Context, *pb.GetSubscriptionRequest, ...grpc.CallOption) (*pb.GetSubscriptionResponse, error) {
	res, _ := d.ListSubscriptions(context.Background(), nil)
	return &pb.GetSubscriptionResponse{Subscription: res.Subscriptions[0], Configs: res.Subscriptions[0].Configs}, nil
}

// useRouteDaemon makes d the only daemon a command can reach.
func useRouteDaemon(t *testing.T, res *pb.TestRoutingResponse) *routeDaemon {
	t.Helper()
	d := &routeDaemon{editRulesDaemon: &editRulesDaemon{rules: editRules("ads", "bank", "video")}, res: res,
		status: &pb.Status{Revision: 1, XrayRunning: true, ProxyRunning: true, TunRunning: true, Settings: &pb.Settings{Power: true, RulesEnabled: true},
			ActiveSubscriptionId: "s1", ActiveConfigId: "c1", ActiveConfigName: "London"}}
	useEditRulesDaemon(t, d.editRulesDaemon) // the environment, and the client put back after
	cachedClient = d
	return d
}

func rulesTest(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return captureCommandOutput(t, func() error {
		return executeCLI(context.Background(), append([]string{"rules", "test"}, args...))
	})
}

func TestRulesTestNamesTheRule(t *testing.T) {
	own := func(tag, out string) *pb.TestRoutingResponse {
		return &pb.TestRoutingResponse{Matched: true, MatchedUserRule: true, RuleTag: tag, OutboundTag: out}
	}
	masirs := func(tag, out string) *pb.TestRoutingResponse {
		return &pb.TestRoutingResponse{Matched: true, RuleTag: tag, OutboundTag: out}
	}
	for name, tc := range map[string]struct {
		res  *pb.TestRoutingResponse
		off  bool // the switch of all the rules
		want []string
	}{
		"a rule":            {res: own("bank", "direct"), want: []string{"direct", `rule #2 "bank"`}},
		"a pinned server":   {res: own("video", "sub-s1-c2"), want: []string{"Berlin (pinned, Work)", `rule #3 "video"`}},
		"a new rule":        {res: own("fresh", "block"), want: []string{"block", `rule "fresh"`}},
		"the default":       {res: masirs("masir-default-route", "proxy"), want: []string{"proxy · London", "default (no rule matches • change with `masir mode`)"}},
		"rules off":         {res: masirs("masir-default-route", "proxy"), off: true, want: []string{"default (rules are off • change with `masir mode`)"}},
		"the proxy port":    {res: masirs("masir-proxy-default-route", "proxy"), want: []string{"default (no rule matches; the proxy port uses"}},
		"a built-in route":  {res: masirs("masir-dns-hijack", "dns-out"), want: []string{"DNS (answered by masir)", "a built-in route (Masir answers DNS lookups itself)"}},
		"an unknown route":  {res: masirs("masir-new", "direct"), want: []string{"a built-in route (masir-new)"}},
		"an older daemon":   {res: own("", "direct"), want: []string{"one of your rules (`masir update`"}},
		"older, no rule":    {res: masirs("", "direct"), want: []string{"none of your rules"}},
		"a server's routes": {res: masirs("masir-default-route", "masir-profile/s1/c1/active-ab/direct"), want: []string{"proxy · London, whose own routes pick direct"}},
		"a pinned server's": {res: own("video", "masir-profile/s1/c2/pinned-ab/node"), want: []string{"Berlin (pinned, Work), whose own routes pick node"}},
	} {
		d := useRouteDaemon(t, tc.res)
		d.status.Settings.RulesEnabled = !tc.off
		out, err := rulesTest(t, "example.com")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// The box may wrap a long line.
		flat := strings.Join(strings.Fields(strings.NewReplacer("│", " ").Replace(out)), " ")
		for _, want := range append(tc.want, "Destination example.com:443 (tcp)", "Goes to", "Decided by") {
			if !strings.Contains(flat, want) {
				t.Errorf("%s: no %q in\n%s", name, want, out)
			}
		}
	}
}

// The question names the way an app's traffic arrives, which decides where it goes when no
// rule matches.
func TestRulesTestAsksAsAnAppsTraffic(t *testing.T) {
	d := useRouteDaemon(t, &pb.TestRoutingResponse{Matched: true, RuleTag: "masir-default-route", OutboundTag: "proxy"})
	for _, step := range []struct {
		tun  bool
		args []string
		want *pb.TestRoutingRequest
	}{
		{true, []string{"example.com"}, &pb.TestRoutingRequest{Domain: "example.com", Port: 443, Network: "tcp", InboundTag: "tun-in"}},
		{false, []string{"8.8.8.8", "--port", "53", "--network", "udp"}, &pb.TestRoutingRequest{Ip: "8.8.8.8", Port: 53, Network: "udp", InboundTag: "masir-proxy"}},
	} {
		d.status.TunRunning, d.asked = step.tun, nil
		if _, err := rulesTest(t, step.args...); err != nil {
			t.Fatal(err)
		}
		if len(d.asked) != 1 || d.asked[0].String() != step.want.String() {
			t.Errorf("%q asked %v, want %v", step.args, d.asked, step.want)
		}
	}
}

func TestRulesTestJSON(t *testing.T) {
	for name, tc := range map[string]struct {
		res  *pb.TestRoutingResponse
		want map[string]any
	}{
		"a rule": {&pb.TestRoutingResponse{Matched: true, MatchedUserRule: true, RuleTag: "bank", OutboundTag: "direct"},
			map[string]any{"outbound": "direct", "decidedBy": "rule", "rule": "bank", "ruleNumber": 2.0}},
		"the default": {&pb.TestRoutingResponse{Matched: true, RuleTag: "masir-default-route", OutboundTag: "proxy"},
			map[string]any{"outbound": "proxy", "decidedBy": "default", "rule": "masir-default-route"}},
		"a built-in route": {&pb.TestRoutingResponse{Matched: true, RuleTag: "masir-lan-bypass", OutboundTag: "direct"},
			map[string]any{"outbound": "direct", "decidedBy": "builtin", "rule": "masir-lan-bypass"}},
		"an older daemon": {&pb.TestRoutingResponse{Matched: true, MatchedUserRule: true, OutboundTag: "direct"},
			map[string]any{"outbound": "direct", "decidedBy": "rule"}},
		"an older daemon, no rule": {&pb.TestRoutingResponse{Matched: true, OutboundTag: "direct"},
			map[string]any{"outbound": "direct", "decidedBy": "unknown"}},
	} {
		useRouteDaemon(t, tc.res)
		out, err := rulesTest(t, "example.com", "--json")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		tc.want["destination"], tc.want["port"], tc.want["network"] = "example.com", 443.0, "tcp"
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, %s", name, err, out)
		}
	}
}

func TestRulesTestWhileOff(t *testing.T) {
	d := useRouteDaemon(t, nil)
	d.status = &pb.Status{Revision: 1, Settings: &pb.Settings{}}
	d.err = status.Error(codes.FailedPrecondition, "xray is not running")
	for _, args := range [][]string{{"example.com"}, {"example.com", "--json"}} {
		out, _ := rulesTest(t, args...)
		if !strings.Contains(out, "masir is off") || !strings.Contains(out, "masir connect") || strings.Contains(out, "Goes to") {
			t.Errorf("%q: output %q", args, out)
		}
	}
}

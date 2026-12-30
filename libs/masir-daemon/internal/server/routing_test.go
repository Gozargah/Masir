package server

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	routes "github.com/Gozargah/Masir/libs/masir-core/route"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func testRoute(t *testing.T, s *Server, req *pb.TestRoutingRequest) *pb.TestRoutingResponse {
	t.Helper()
	res, err := s.TestRouting(context.Background(), req)
	if err != nil {
		t.Fatalf("%v: %v", req, err)
	}
	return res
}

func TestRoutingNamesTheRuleThatWon(t *testing.T) {
	s := newTestServer(t)
	on(t, s)
	ctx := context.Background()
	addDomainRule(t, s, "off", "full:example.test", "block")
	addDomainRule(t, s, "bank", "full:example.test", "direct")
	addDomainRule(t, s, "later", "full:example.test", "block")
	addRule(t, s, "lan", `{"ip":["192.168.7.0/24"]}`, "block")
	setRule := func(tag string, enabled bool) {
		t.Helper()
		if _, err := s.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: []string{tag}, Enabled: enabled}); err != nil {
			t.Fatal(err)
		}
	}
	setRule("off", false)

	for name, tc := range map[string]struct {
		req      *pb.TestRoutingRequest
		tag, out string
		by       routes.Decider
	}{
		"the first rule that is on": {&pb.TestRoutingRequest{Domain: "example.test", Port: 443}, "bank", "direct", routes.UserRule},
		"a rule for addresses":      {&pb.TestRoutingRequest{Ip: "192.168.7.1", Port: 443}, "lan", "block", routes.UserRule},
		"a built-in route after":    {&pb.TestRoutingRequest{Ip: "192.168.8.1", Port: 443}, routes.LANBypass, "direct", routes.BuiltIn},
		"a built-in route before":   {&pb.TestRoutingRequest{Domain: "example.test", Port: 53, Network: "udp"}, routes.DNSHijack, "dns-out", routes.BuiltIn},
		"no rule, in the tunnel":    {&pb.TestRoutingRequest{Ip: "8.8.4.4", Port: 443, InboundTag: routes.TunInbound}, routes.Default, "direct", routes.ByMode},
		"no rule, no server":        {&pb.TestRoutingRequest{Ip: "8.8.4.4", Port: 443, InboundTag: routes.ProxyInbound}, routes.ProxyDefault, "block", routes.ByProxy},
	} {
		res := testRoute(t, s, tc.req)
		if res.RuleTag != tc.tag || res.OutboundTag != tc.out || routes.DecidedBy(res) != tc.by || res.MatchedUserRule != (tc.by == routes.UserRule) {
			t.Errorf("%s: %v, want rule %q to %s", name, res, tc.tag, tc.out)
		}
	}

	setRule("off", true)
	if res := testRoute(t, s, &pb.TestRoutingRequest{Domain: "example.test", Port: 443}); res.RuleTag != "off" || res.OutboundTag != "block" {
		t.Fatalf("once the first rule is on: %v", res)
	}
	// The switch over all the rules leaves the default.
	off := false
	if _, err := s.UpdateSettings(ctx, &pb.UpdateSettingsRequest{RulesEnabled: &off}); err != nil {
		t.Fatal(err)
	}
	if res := testRoute(t, s, &pb.TestRoutingRequest{Domain: "example.test", Port: 443}); res.RuleTag != routes.Default || res.MatchedUserRule {
		t.Fatalf("with the rules off: %v", res)
	}
}

// Nothing runs that could be asked, and the answer says so.
func TestRoutingWhileOff(t *testing.T) {
	s := newTestServer(t)
	if _, err := s.TestRouting(context.Background(), &pb.TestRoutingRequest{Domain: "example.test", Port: 443}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("got %v, want FailedPrecondition", err)
	}
}

// A client from before rule_tag reads the rest of the answer, and an answer from a daemon
// of that time names no rule.
func TestRuleTagIsAdditive(t *testing.T) {
	raw, err := proto.Marshal(&pb.TestRoutingResponse{OutboundTag: "direct", Matched: true, MatchedUserRule: true, RuleTag: "bank"})
	if err != nil {
		t.Fatal(err)
	}
	var old []byte
	for rest := raw; len(rest) > 0; {
		num, _, n := protowire.ConsumeField(rest)
		if n < 0 {
			t.Fatal(protowire.ParseError(n))
		}
		if num != 4 {
			old = append(old, rest[:n]...)
		}
		rest = rest[n:]
	}
	var res pb.TestRoutingResponse
	if err := proto.Unmarshal(old, &res); err != nil {
		t.Fatal(err)
	}
	if res.OutboundTag != "direct" || !res.Matched || !res.MatchedUserRule || res.RuleTag != "" || routes.DecidedBy(&res) != routes.Unnamed {
		t.Fatalf("without field 4: %v", &res)
	}
}

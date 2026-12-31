package route

import (
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestDecidedBy(t *testing.T) {
	for _, tc := range []struct {
		res  *pb.TestRoutingResponse
		want Decider
	}{
		{&pb.TestRoutingResponse{Matched: true, MatchedUserRule: true, RuleTag: "bank"}, UserRule},
		{&pb.TestRoutingResponse{Matched: true, RuleTag: Default}, ByMode},
		{&pb.TestRoutingResponse{Matched: true, RuleTag: ProxyDefault}, ByProxy},
		{&pb.TestRoutingResponse{Matched: true, RuleTag: LANBypass}, BuiltIn},
		{&pb.TestRoutingResponse{Matched: true, RuleTag: "masir-of-tomorrow"}, BuiltIn},
		{&pb.TestRoutingResponse{Matched: true, MatchedUserRule: true}, Unnamed},
		{&pb.TestRoutingResponse{Matched: true}, Unnamed},
		{&pb.TestRoutingResponse{OutboundTag: "direct"}, Undecided},
	} {
		if got := DecidedBy(tc.res); got != tc.want {
			t.Errorf("%v: decided by %d, want %d", tc.res, got, tc.want)
		}
	}
}

func TestServer(t *testing.T) {
	for tag, want := range map[string][3]string{
		"sub-s1-c2":                              {"s1", "c2", ""},
		"masir-profile/s1/c2/active-ab12/direct": {"s1", "c2", "direct"},
		"masir-profile/s1/c2/pinned-ab12/a/b":    {"s1", "c2", "a/b"},
		"proxy":                                  {},
		"sub-s1":                                 {},
		"masir-profile/active-ab12/proxy":        {},
		"my-outbound":                            {},
	} {
		sub, cfg, member, ok := Server(tag)
		if got := [3]string{sub, cfg, member}; ok != (want != [3]string{}) || ok && got != want {
			t.Errorf("%s: %q, %v, want %q", tag, got, ok, want)
		}
	}
}

func TestInbound(t *testing.T) {
	for want, st := range map[string]*pb.Status{
		TunInbound:   {TunRunning: true, ProxyRunning: true},
		ProxyInbound: {ProxyRunning: true},
		"":           nil,
	} {
		if got := Inbound(st); got != want {
			t.Errorf("%v: %q, want %q", st, got, want)
		}
	}
}

package server

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func country(target string) []*pb.NewRule {
	return []*pb.NewRule{
		{RuleTag: "iran-websites", RuleJson: `{"domain":["geosite:category-ir"]}`, Target: target},
		{RuleTag: "iran-addresses", RuleJson: `{"ip":["geoip:ir"]}`, Target: target},
	}
}

func TestACountryIsAddedAsTwoRulesInOneStep(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	addRule(t, s, "old", `{"domain":["full:old.test"]}`, "proxy")
	if _, err := s.AddRules(ctx, &pb.AddRulesRequest{Rules: []*pb.NewRule{
		{RuleTag: "a", RuleJson: `{"domain":["full:a.test"]}`, Target: "direct"},
		{RuleTag: "b", RuleJson: `{"ip":["10.0.0.0/8"]}`, Target: "direct"},
	}, Prepend: true}); err != nil {
		t.Fatal(err)
	}
	if got := ruleOrder(t, s); got != "a b old" {
		t.Fatalf("in front: %s", got)
	}
	if _, err := s.AddRules(ctx, &pb.AddRulesRequest{Rules: []*pb.NewRule{
		{RuleTag: "c", RuleJson: `{"domain":["full:c.test"]}`, Target: "block"},
		{RuleTag: "d", RuleJson: `{"ip":["192.0.2.1"]}`, Target: "block"},
	}}); err != nil {
		t.Fatal(err)
	}
	if got := ruleOrder(t, s); got != "a b old c d" {
		t.Fatalf("at the end: %s", got)
	}
	// They are ordinary rules from here on: one goes, or changes, without the other.
	if _, err := s.RemoveRouting(ctx, &pb.RemoveRoutingRequest{RuleTag: "b"}); err != nil {
		t.Fatal(err)
	}
	if got := ruleOrder(t, s); got != "a old c d" {
		t.Fatalf("after removing one: %s", got)
	}
}

func TestRulesAddedTogetherAreAllInOrNone(t *testing.T) {
	ctx := context.Background()
	s, _ := geoServer(t, []string{"de"}, []string{"category-ir"})
	s.state.Settings.AlwaysOnProxy = true
	addRule(t, s, "taken", `{"domain":["full:old.test"]}`, "direct")
	good := &pb.NewRule{RuleTag: "good", RuleJson: `{"domain":["full:a.test"]}`, Target: "direct"}
	for name, tc := range map[string]struct {
		rules []*pb.NewRule
		want  codes.Code
	}{
		"none":                    {nil, codes.InvalidArgument},
		"a name that is taken":    {[]*pb.NewRule{good, {RuleTag: "taken", RuleJson: `{"ip":["192.0.2.1"]}`, Target: "direct"}}, codes.AlreadyExists},
		"the same name twice":     {[]*pb.NewRule{good, {RuleTag: "good", RuleJson: `{"ip":["192.0.2.1"]}`, Target: "direct"}}, codes.AlreadyExists},
		"a match that is no rule": {[]*pb.NewRule{good, {RuleTag: "bad", RuleJson: `null`, Target: "direct"}}, codes.InvalidArgument},
		"a server that is gone":   {[]*pb.NewRule{good, {RuleTag: "pin", RuleJson: `{"ip":["192.0.2.1"]}`, Target: "config:a/b"}}, codes.NotFound},
		// The websites are on the lists here and the country's addresses aren't.
		"addresses the geo data lacks": {country("direct"), codes.InvalidArgument},
	} {
		t.Run(name, func(t *testing.T) {
			for _, prepend := range []bool{true, false} {
				if _, err := s.AddRules(ctx, &pb.AddRulesRequest{Rules: tc.rules, Prepend: prepend}); status.Code(err) != tc.want {
					t.Errorf("AddRules = %v, want %v", err, tc.want)
				}
				if got := ruleOrder(t, s); got != "taken" {
					t.Errorf("rules left: %s", got)
				}
			}
		})
	}
}

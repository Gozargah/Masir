package main

import (
	"context"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/rulename"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The app asks nobody for a rule's name, but the daemon and the command line tell rules
// apart by it, so a new rule gets one made from what it matches and where it goes, the one
// `masir rules add` would give it.

// ruleWhere is where a new rule sends its traffic, as its name says it: the target, or the
// name of the server it is pinned to.
func (a *app) ruleWhere(target string) string {
	if ref, ok := strings.CutPrefix(target, "config:"); ok {
		sub, cfg, _ := strings.Cut(ref, "/")
		if s, ok := a.subscriptions.byKey[serverKey{sub, cfg}]; ok {
			return s.cfg.GetName()
		}
	}
	return target
}

// ruleNames are the names the rules in the list have.
func (a *app) ruleNames() map[string]bool {
	names := make(map[string]bool, len(a.rules.rules))
	for _, r := range a.rules.rules {
		names[r.RuleTag] = true
	}
	return names
}

// addNamedRules adds the rules, in front of the others, and names them after what they match
// and where they go. The app's list can be behind the daemon's, as when the
// command line has just added a rule, and there is no field in which to change a name that
// is refused: the next one is tried.
func addNamedRules(ctx context.Context, d pb.DaemonServiceClient, where string, taken map[string]bool, rules []*pb.RoutingRule) error {
	for tries := 1; ; tries++ {
		given := map[string]bool{}
		for _, r := range rules {
			r.RuleTag = rulename.New(r.RuleJson, where, func(name string) bool { return taken[name] || given[name] })
			given[r.RuleTag] = true
		}
		err := addRules(ctx, d, rules)
		if status.Code(err) != codes.AlreadyExists || tries == 50 {
			return err
		}
		if len(rules) == 1 {
			taken[rules[0].RuleTag] = true
			continue
		}
		// The answer doesn't say which of them it was.
		list, listErr := d.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
		if listErr != nil {
			return err
		}
		for _, r := range list.Rules {
			taken[r.RuleTag] = true
		}
	}
}

// addRules adds one rule with the request every daemon has, and several with the one that
// adds all of them or none.
func addRules(ctx context.Context, d pb.DaemonServiceClient, rules []*pb.RoutingRule) error {
	if len(rules) == 1 {
		r := rules[0]
		_, err := d.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: r.RuleTag, RuleJson: r.RuleJson, Target: r.Target, WhenMissing: r.WhenMissing, Prepend: true})
		return err
	}
	req := &pb.AddRulesRequest{Prepend: true}
	for _, r := range rules {
		req.Rules = append(req.Rules, &pb.NewRule{RuleTag: r.RuleTag, RuleJson: r.RuleJson, Target: r.Target, WhenMissing: r.WhenMissing})
	}
	_, err := d.AddRules(ctx, req)
	return err
}

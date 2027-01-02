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

// addNamedRule adds the rule under a name that isn't taken, and returns it. The list can be
// behind the daemon's, as when the command line has just added a rule, and there is no
// field in which to change a name that is refused: the next one is tried.
func addNamedRule(ctx context.Context, d pb.DaemonServiceClient, match, where string, taken map[string]bool, req *pb.AddRoutingRequest) (string, error) {
	for tries := 1; ; tries++ {
		req.RuleTag = rulename.New(match, where, func(name string) bool { return taken[name] })
		_, err := d.AddRouting(ctx, req)
		if status.Code(err) != codes.AlreadyExists || tries == 50 {
			return req.RuleTag, err
		}
		taken[req.RuleTag] = true
	}
}

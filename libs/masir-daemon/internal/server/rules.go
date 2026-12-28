package server

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/rulecheck"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// geoData is where the daemon's Xray reads geoip.dat and geosite.dat.
func (s *Server) geoData() rulecheck.Data {
	dir := s.xray.AssetDir()
	return rulecheck.Data{GeoIP: filepath.Join(dir, "geoip.dat"), GeoSite: filepath.Join(dir, "geosite.dat")}
}

// rulesInEffect are the rules st runs with. With the rules switched off none of them
// runs, so none can fail to build.
func rulesInEffect(st store.State) []store.Rule {
	if !st.Settings.RulesEnabled {
		return nil
	}
	return st.Rules
}

// gate is the step before Xray is started, restarted or changed: it checks that every
// enabled rule can be built with the geo data on disk. Xray builds a config whole or not
// at all, so one rule using a category the data lacks would otherwise stop the proxy,
// and traffic would leave unprotected. Expects s.mu held.
//
// With a caller waiting (attended), a broken set is refused, with the problems for the
// caller to put to the user: whoever turns masir on decides what happens to the rules.
// With nobody to ask, what runs is left alone, and a daemon with nothing running (just
// started) suspends the broken rules only when that can't send their traffic anywhere
// less protected than the rule did. A suspended rule is not disabled: it comes back by
// itself once the data can build it.
func (s *Server) gate(st store.State, hasProxy, runs, attended bool) (skip map[string]bool, err error) {
	prevProblems := slices.Clone(s.ruleProblems)
	prevSuspended := maps.Clone(s.suspended)
	defer func() {
		// ruleProblems and suspended are part of status. Notify when they change
		// even if apply fails before its normal success notification.
		if !sameProblems(prevProblems, s.ruleProblems) || !maps.Equal(prevSuspended, s.suspended) {
			s.changes.notify()
		}
	}()

	problems := rulecheck.Check(rulesInEffect(st), s.geoData())
	s.ruleProblems, s.suspended = problems, nil
	if len(problems) == 0 || !runs {
		return nil, nil // nothing to hold back, or nothing is starting
	}
	if attended {
		return nil, rulesBroken(problems, "")
	}
	if s.xray.Running() {
		return nil, rulesBroken(problems, "what runs was left as it is")
	}
	proxyFallback := st.Settings.Fallback == store.FallbackProxy && hasProxy
	skip = map[string]bool{}
	for _, p := range problems {
		for _, r := range st.Rules {
			if r.Tag == p.Tag && !s.safeToSuspend(r, proxyFallback) {
				return nil, rulesBroken(problems, fmt.Sprintf("not started: dropping %q could send its traffic out unprotected", r.Tag))
			}
		}
		skip[p.Tag] = true
	}
	s.suspended = skip
	s.Log("warn", fmt.Sprintf("started without %d rule(s) the geo data can't build: %s", len(skip), tags(problems)))
	return skip, nil
}

// safeToSuspend reports whether leaving a rule out puts its traffic on a path at least as
// protected as the rule gave it. A rule to the proxy, a pinned server or a custom outbound
// falls through to the default route, which is only as protected when that is the proxy; a
// block rule's traffic would simply be let through, as would that of a rule that blocks
// because its server is gone. Expects s.mu held.
func (s *Server) safeToSuspend(r store.Rule, proxyFallback bool) bool {
	switch r.Target.Kind {
	case store.TargetDirect:
		return true
	case store.TargetBlock:
		return false
	case store.TargetConfig:
		if r.Target.BlockIfMissing {
			if _, ok := s.resolveTarget(r.Target); !ok {
				return false
			}
		}
		return proxyFallback
	default:
		return proxyFallback
	}
}

func tags(problems []rulecheck.Problem) string {
	var out []string
	for _, p := range problems {
		out = append(out, p.Tag)
	}
	return strings.Join(out, ", ")
}

func sameProblems(a, b []rulecheck.Problem) bool {
	return slices.EqualFunc(a, b, func(x, y rulecheck.Problem) bool {
		return x.Tag == y.Tag && x.Message == y.Message && slices.Equal(x.Missing, y.Missing)
	})
}

// rulesBroken is the refusal: FailedPrecondition with reason RULES_BROKEN, which clients
// answer by asking CheckRules for the details.
func rulesBroken(problems []rulecheck.Problem, note string) error {
	msg := fmt.Sprintf("%d rule(s) can't be built with the installed geo data: %s", len(problems), tags(problems))
	if note != "" {
		msg += " (" + note + ")"
	}
	st := status.New(codes.FailedPrecondition, msg)
	if d, err := st.WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: "RULES_BROKEN"}); err == nil {
		return d.Err()
	}
	return st.Err()
}

func toPBProblems(problems []rulecheck.Problem, suspended map[string]bool) []*pb.RuleProblem {
	out := make([]*pb.RuleProblem, len(problems))
	for i, p := range problems {
		out[i] = &pb.RuleProblem{RuleTag: p.Tag, Missing: p.Missing, Message: p.Message, Suspended: suspended[p.Tag]}
	}
	return out
}

func (s *Server) CheckRules(ctx context.Context, _ *pb.CheckRulesRequest) (*pb.CheckRulesResponse, error) {
	saved := s.stateNextStartWillLoad().Rules
	s.mu.Lock()
	current := slices.Clone(s.state.Rules)
	suspended := maps.Clone(s.suspended)
	geo := s.geoData()
	s.mu.Unlock()
	if !sameRules(saved, current) {
		// Someone edited the file while the daemon ran. What counts is what the next start
		// will load, so that is what is checked, and the caller is told it isn't what runs.
		return &pb.CheckRulesResponse{Problems: toPBProblems(rulecheck.Check(saved, geo), nil), SavedDiffers: true}, nil
	}
	return &pb.CheckRulesResponse{Problems: toPBProblems(rulecheck.Check(current, geo), suspended)}, nil
}

// sameRules reports whether two rule lists are the same rules, in the same order.
func sameRules(a, b []store.Rule) bool {
	return store.RulesEqual(a, b)
}

func (s *Server) SetRuleEnabled(ctx context.Context, req *pb.SetRuleEnabledRequest) (*pb.SetRuleEnabledResponse, error) {
	if len(req.RuleTags) == 0 {
		return nil, status.Error(codes.InvalidArgument, "name at least one rule")
	}
	if req.Enabled {
		// Say which categories are missing, rather than Xray's own message.
		s.mu.Lock()
		picked := make([]store.Rule, 0, len(req.RuleTags))
		for _, r := range s.state.Rules {
			if slices.Contains(req.RuleTags, r.Tag) {
				r.Disabled = false
				picked = append(picked, r)
			}
		}
		geo := s.geoData()
		s.mu.Unlock()
		problems := rulecheck.Check(picked, geo)
		if len(problems) > 0 {
			var lines []string
			for _, p := range problems {
				lines = append(lines, fmt.Sprintf("%s: %s", p.Tag, p.Message))
			}
			return nil, status.Error(codes.FailedPrecondition, "can't be enabled: "+strings.Join(lines, "; "))
		}
	}
	verb := "disabled"
	if req.Enabled {
		verb = "enabled"
	}
	err := s.change(ctx, "rules "+verb+": "+strings.Join(req.RuleTags, ", "), func(st *store.State) error {
		for _, tag := range req.RuleTags {
			if err := st.SetRuleEnabled(tag, req.Enabled, req.Reason); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &pb.SetRuleEnabledResponse{}, nil
}

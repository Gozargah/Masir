package server

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/compose"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// ListRoutingRules lists the saved rules in order. A rule only has a resolved outbound
// once the config it belongs to has been applied, so when that fails (a geo category the
// installed data lacks, say) the rules are still listed, unresolved, and can be fixed or
// removed.
func (s *Server) ListRoutingRules(ctx context.Context, _ *pb.ListRoutingRulesRequest) (*pb.ListRoutingRulesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	applied := make(map[string]compose.ResolvedRule, len(s.resolved))
	for _, rr := range s.resolved {
		applied[rr.Rule.Tag] = rr
	}
	out := make([]*pb.RoutingRule, len(s.state.Rules))
	for i, r := range s.state.Rules {
		rule := &pb.RoutingRule{RuleTag: r.Tag, RuleJson: string(r.Match), Target: r.Target.String(),
			Disabled: r.Disabled, DisabledReason: r.DisabledReason, WhenMissing: whenMissing(r.Target), TargetName: r.Target.Name}
		if rr, ok := applied[r.Tag]; ok {
			rule.ResolvedOutboundTag, rule.FellBack = rr.OutboundTag, rr.FellBack
		}
		out[i] = rule
	}
	return &pb.ListRoutingRulesResponse{Rules: out, SupportsMovingRules: true}, nil
}

func (s *Server) AddRouting(ctx context.Context, req *pb.AddRoutingRequest) (*pb.AddRoutingResponse, error) {
	t, err := s.newRuleTarget(req.Target, req.WhenMissing)
	if err != nil {
		return nil, err
	}
	err = s.change(ctx, "rule added: "+req.RuleTag, func(st *store.State) error {
		return st.AddRule(req.RuleTag, []byte(req.RuleJson), t, req.Prepend)
	})
	if err != nil {
		return nil, err
	}
	s.track("rule_added", map[string]any{
		"matchers":    matcherKinds(req.RuleJson),
		"target_kind": targetKind(req.Target),
		"prepend":     req.Prepend,
	})
	return &pb.AddRoutingResponse{}, nil
}

// AddRules adds the rules in one change, so the first error leaves none of them.
func (s *Server) AddRules(ctx context.Context, req *pb.AddRulesRequest) (*pb.AddRulesResponse, error) {
	if len(req.Rules) == 0 {
		return nil, status.Error(codes.InvalidArgument, "no rules to add")
	}
	tags, targets := make([]string, len(req.Rules)), make([]store.Target, len(req.Rules))
	for i, r := range req.Rules {
		t, err := s.newRuleTarget(r.Target, r.WhenMissing)
		if err != nil {
			return nil, err
		}
		tags[i], targets[i] = r.RuleTag, t
	}
	err := s.change(ctx, "rules added: "+strings.Join(tags, ", "), func(st *store.State) error {
		for n := range req.Rules {
			i := n
			if req.Prepend {
				i = len(req.Rules) - 1 - n // the last one first, so the first one ends on top
			}
			if err := st.AddRule(tags[i], []byte(req.Rules[i].RuleJson), targets[i], req.Prepend); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, r := range req.Rules {
		s.track("rule_added", map[string]any{
			"matchers":    matcherKinds(r.RuleJson),
			"target_kind": targetKind(r.Target),
			"prepend":     req.Prepend,
		})
	}
	return &pb.AddRulesResponse{}, nil
}

func (s *Server) RemoveRouting(ctx context.Context, req *pb.RemoveRoutingRequest) (*pb.RemoveRoutingResponse, error) {
	err := s.change(ctx, "rule removed: "+req.RuleTag, func(st *store.State) error {
		return st.RemoveRule(req.RuleTag)
	})
	if err != nil {
		return nil, err
	}
	s.track("rule_removed", map[string]any{})
	return &pb.RemoveRoutingResponse{}, nil
}

func (s *Server) AlterRouting(ctx context.Context, req *pb.AlterRoutingRequest) (*pb.AlterRoutingResponse, error) {
	var target *store.Target
	if req.Target != nil {
		t, err := s.parseTarget(*req.Target)
		if err != nil {
			return nil, err
		}
		target = &t
	}
	var match []byte
	if req.RuleJson != nil {
		match = []byte(*req.RuleJson)
	}
	err := s.change(ctx, "rule altered: "+req.RuleTag, func(st *store.State) error {
		if err := st.AlterRule(req.RuleTag, match, target, blockIfMissing(req.WhenMissing)); err != nil {
			return err
		}
		if req.NewRuleTag != nil {
			return st.RenameRule(req.RuleTag, *req.NewRuleTag)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	props := map[string]any{"renamed": req.NewRuleTag != nil}
	if req.RuleJson != nil {
		props["matchers"] = matcherKinds(*req.RuleJson)
	}
	if req.Target != nil {
		props["target_kind"] = targetKind(*req.Target)
	}
	s.track("rule_altered", props)
	return &pb.AlterRoutingResponse{}, nil
}

func (s *Server) MoveRouting(ctx context.Context, req *pb.MoveRoutingRequest) (*pb.MoveRoutingResponse, error) {
	err := s.change(ctx, "rule moved: "+req.RuleTag, func(st *store.State) error {
		return st.MoveRule(req.RuleTag, int(req.Index))
	})
	if err != nil {
		return nil, err
	}
	s.track("rule_moved", map[string]any{"index": req.Index})
	return &pb.MoveRoutingResponse{}, nil
}

// errUnchanged ends a change that has nothing to apply, save or tell clients.
var errUnchanged = errors.New("unchanged")

func (s *Server) MoveRules(ctx context.Context, req *pb.MoveRulesRequest) (*pb.MoveRulesResponse, error) {
	unchanged := false
	err := s.change(ctx, "rules moved: "+strings.Join(req.RuleTags, ", "), func(st *store.State) error {
		moved, err := st.MoveRules(req.RuleTags, req.BeforeRuleTag)
		if err == nil && !moved {
			unchanged = true
			return errUnchanged
		}
		return err
	})
	if unchanged {
		return &pb.MoveRulesResponse{}, nil
	}
	if err != nil {
		return nil, err
	}
	s.track("rule_moved", map[string]any{"count": len(req.RuleTags)})
	return &pb.MoveRulesResponse{}, nil
}

func whenMissing(t store.Target) pb.MissingServer {
	switch {
	case t.Kind != store.TargetConfig:
		return pb.MissingServer_MISSING_SERVER_UNSPECIFIED
	case t.BlockIfMissing:
		return pb.MissingServer_MISSING_SERVER_BLOCK
	default:
		return pb.MissingServer_MISSING_SERVER_USE_SELECTED
	}
}

// blockIfMissing is nil when the request leaves the choice alone.
func blockIfMissing(w pb.MissingServer) *bool {
	if w == pb.MissingServer_MISSING_SERVER_UNSPECIFIED {
		return nil
	}
	block := w == pb.MissingServer_MISSING_SERVER_BLOCK
	return &block
}

// parseTarget also checks that a pinned config exists, and records its name so the
// pin can follow the config when its provider rotates the server's settings.
func (s *Server) parseTarget(raw string) (store.Target, error) {
	t, err := store.ParseTarget(raw)
	if err != nil {
		return store.Target{}, toStatus(err)
	}
	if t.Kind == store.TargetConfig {
		c, err := s.subs.Config(t.SubscriptionID, t.ConfigID)
		if err != nil {
			return store.Target{}, toStatus(err)
		}
		t.Name = c.Name
	}
	return t, nil
}

// newRuleTarget is parseTarget for a rule being added, which blocks once its server is
// gone unless the request says otherwise.
func (s *Server) newRuleTarget(raw string, missing pb.MissingServer) (store.Target, error) {
	t, err := s.parseTarget(raw)
	if err != nil {
		return store.Target{}, err
	}
	t.BlockIfMissing = t.Kind == store.TargetConfig && missing != pb.MissingServer_MISSING_SERVER_USE_SELECTED
	return t, nil
}

func (s *Server) TestRouting(ctx context.Context, req *pb.TestRoutingRequest) (*pb.TestRoutingResponse, error) {
	s.mu.Lock()
	generation := s.routingGeneration
	s.mu.Unlock()
	// PickRoute can wait for DNS. Keep status and traffic readers responsive.
	res, err := s.xray.TestRoute(ctx, xray.RouteQuery{
		Domain:     req.Domain,
		IP:         req.Ip,
		Port:       req.Port,
		Network:    req.Network,
		InboundTag: req.InboundTag,
	})
	if err != nil {
		return nil, toStatus(err)
	}
	out := &pb.TestRoutingResponse{OutboundTag: res.OutboundTag, Matched: res.Matched}
	if res.RuleTag != "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		// A tag can be reused across applies. Only credit a verified user match, and name no
		// rule that may be another one by now.
		if generation != s.routingGeneration {
			return out, nil
		}
		out.RuleTag = res.RuleTag
		for _, r := range s.resolved {
			if r.Rule.Tag == res.RuleTag {
				out.MatchedUserRule = true
				break
			}
		}
	}
	return out, nil
}

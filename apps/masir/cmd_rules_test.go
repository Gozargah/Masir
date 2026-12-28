package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
)

func (f *editRulesDaemon) RemoveRouting(_ context.Context, req *pb.RemoveRoutingRequest, _ ...grpc.CallOption) (*pb.RemoveRoutingResponse, error) {
	f.removed = append(f.removed, req.RuleTag)
	i := f.find(req.RuleTag)
	if i < 0 {
		return nil, errors.New("rule not found")
	}
	f.rules = slices.Delete(f.rules, i, i+1)
	return &pb.RemoveRoutingResponse{}, nil
}

func TestRulesRemove(t *testing.T) {
	interactive, pick, confirm := interactiveFn, pickRulesToRemove, confirmRemoveRules
	t.Cleanup(func() { interactiveFn, pickRulesToRemove, confirmRemoveRules = interactive, pick, confirm })
	interactiveFn = func() bool { return true }
	pickRulesToRemove = func(string, []ui.Option[string], []string, bool) ([]string, error) { return []string{"a", "b"}, nil }
	for _, tc := range []struct {
		name    string
		names   []string
		answer  bool
		quit    error
		asked   int
		removed []string
	}{
		{name: "named twice", names: []string{"a", "a"}, removed: []string{"a"}},
		{name: "picked", answer: true, asked: 1, removed: []string{"a", "b"}},
		{name: "picked, then declined", asked: 1},
		{name: "picked, then quit", quit: ui.ErrCancel, asked: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &editRulesDaemon{rules: editRules("a", "b", "c")}
			useEditRulesDaemon(t, f)
			asked := 0
			confirmRemoveRules = func(string, bool) (bool, error) { asked++; return tc.answer, tc.quit }
			out, err := captureCommandOutput(t, func() error { return cmdRulesRemove(args{pos: tc.names}) })
			if !errors.Is(err, tc.quit) {
				t.Fatalf("err = %v, want %v; output %q", err, tc.quit, out)
			}
			if asked != tc.asked || !slices.Equal(f.removed, tc.removed) {
				t.Fatalf("asked %d times and removed %v, want %d and %v", asked, f.removed, tc.asked, tc.removed)
			}
		})
	}
}

func TestPinningARuleToAServer(t *testing.T) {
	all := []subNodes{{sub: &pb.Subscription{Id: "s1", Name: "Work"},
		configs: []*pb.SubscriptionConfig{{Id: "aaa", Name: "Frankfurt"}, {Id: "bbb", Name: "My proxy 1"}, {Id: "ccc", Name: "My proxy 2"}}}}
	for _, tc := range []struct {
		flag, value, want string // want is the target, or "" when it is refused
	}{
		{"via", "aaa", "config:s1/aaa"},
		{"via", "s1/bbb", "config:s1/bbb"},
		{"via", "frankfurt", "config:s1/aaa"},
		{"via", "direct", "direct"},
		{"via", "nope", ""},
		{"outbound", "aaa", "config:s1/aaa"},
		{"outbound", "nope", ""},
		{"outbound", "prox", ""}, // a typing mistake, not the servers with it in their names
		{"outbound", "Frankfurt", ""},
	} {
		got, _, err := targetFromFlags(args{flags: map[string][]string{tc.flag: {tc.value}}}, all)
		if tc.want != "" {
			if err != nil || got != tc.want {
				t.Errorf("--%s %s = %q, %v, want %q", tc.flag, tc.value, got, err, tc.want)
			}
			continue
		}
		var ue *userError
		if !errors.As(err, &ue) || !slices.Equal(ue.advice.cmds, []string{"masir server list"}) {
			t.Errorf("--%s %s = %q, %v, want it refused, pointing to the list with the ids", tc.flag, tc.value, got, err)
		}
	}
	// Two servers with the name: the ids to choose from, not one of them.
	if got, _, err := targetFromFlags(args{flags: map[string][]string{"via": {"my proxy"}}}, all); err == nil || !strings.Contains(err.Error(), "s1/ccc") {
		t.Errorf("a name two servers share = %q, %v", got, err)
	}
}

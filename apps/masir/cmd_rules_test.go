package main

import (
	"context"
	"errors"
	"slices"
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

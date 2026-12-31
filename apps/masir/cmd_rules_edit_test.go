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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type editRulesDaemon struct {
	pb.DaemonServiceClient
	rules    []*pb.RoutingRule
	alterErr error
	alters   []*pb.AlterRoutingRequest
	moves    []*pb.MoveRoutingRequest // by position, as an older daemon takes them
	hasMove  bool                     // it has MoveRules
	moved    []string                 // what MoveRules was asked: "tags>before"
	removed  []string
	onMove   func(*editRulesDaemon)
	onAlter  func(*editRulesDaemon)
	moveErr  error
}

func (f *editRulesDaemon) CheckRules(context.Context, *pb.CheckRulesRequest, ...grpc.CallOption) (*pb.CheckRulesResponse, error) {
	return &pb.CheckRulesResponse{Problems: []*pb.RuleProblem{iranProblem}}, nil
}

func editRule(tag string, disabled bool) *pb.RoutingRule {
	return &pb.RoutingRule{RuleTag: tag, RuleJson: `{"domain":["example.com"]}`, Target: "proxy", Disabled: disabled}
}

func editRules(tags ...string) []*pb.RoutingRule {
	out := make([]*pb.RoutingRule, len(tags))
	for i, tag := range tags {
		out[i] = editRule(tag, false)
	}
	return out
}

func (f *editRulesDaemon) find(tag string) int {
	for i, r := range f.rules {
		if r.RuleTag == tag {
			return i
		}
	}
	return -1
}

func (f *editRulesDaemon) tags() []string {
	out := make([]string, len(f.rules))
	for i, r := range f.rules {
		out[i] = r.RuleTag
	}
	return out
}

func (f *editRulesDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{}}, nil
}

func (f *editRulesDaemon) ListRoutingRules(context.Context, *pb.ListRoutingRulesRequest, ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	out := make([]*pb.RoutingRule, len(f.rules))
	for i, r := range f.rules {
		out[i] = proto.Clone(r).(*pb.RoutingRule)
	}
	return &pb.ListRoutingRulesResponse{Rules: out}, nil
}

func (f *editRulesDaemon) AlterRouting(_ context.Context, req *pb.AlterRoutingRequest, _ ...grpc.CallOption) (*pb.AlterRoutingResponse, error) {
	f.alters = append(f.alters, req)
	if f.alterErr != nil {
		return nil, f.alterErr
	}
	i := f.find(req.RuleTag)
	if i < 0 {
		return nil, errors.New("rule not found")
	}
	r := proto.Clone(f.rules[i]).(*pb.RoutingRule)
	if req.RuleJson != nil {
		r.RuleJson = *req.RuleJson
	}
	if req.Target != nil {
		r.Target = *req.Target
	}
	if req.NewRuleTag != nil {
		r.RuleTag = *req.NewRuleTag
	}
	f.rules[i] = r
	if f.onAlter != nil {
		cb := f.onAlter
		f.onAlter = nil
		cb(f)
	}
	return &pb.AlterRoutingResponse{}, nil
}

func (f *editRulesDaemon) MoveRules(_ context.Context, req *pb.MoveRulesRequest, _ ...grpc.CallOption) (*pb.MoveRulesResponse, error) {
	if !f.hasMove {
		return nil, status.Error(codes.Unimplemented, "unknown method MoveRules")
	}
	f.moved = append(f.moved, strings.Join(req.RuleTags, ",")+">"+req.BeforeRuleTag)
	if f.moveErr != nil {
		return nil, f.moveErr
	}
	if f.onMove != nil {
		cb := f.onMove
		f.onMove = nil
		cb(f)
	}
	i := f.find(req.RuleTags[0])
	if i < 0 || req.BeforeRuleTag != "" && f.find(req.BeforeRuleTag) < 0 {
		return nil, status.Error(codes.NotFound, "move rules: not found")
	}
	r := f.rules[i]
	f.rules = slices.Delete(f.rules, i, i+1)
	at := len(f.rules)
	if req.BeforeRuleTag != "" {
		at = f.find(req.BeforeRuleTag)
	}
	f.rules = slices.Insert(f.rules, at, r)
	return &pb.MoveRulesResponse{}, nil
}

func (f *editRulesDaemon) MoveRouting(_ context.Context, req *pb.MoveRoutingRequest, _ ...grpc.CallOption) (*pb.MoveRoutingResponse, error) {
	f.moves = append(f.moves, req)
	if f.moveErr != nil {
		return nil, f.moveErr
	}
	if f.onMove != nil {
		cb := f.onMove
		f.onMove = nil
		cb(f)
	}
	i := f.find(req.RuleTag)
	if i < 0 {
		return nil, errors.New("rule not found")
	}
	r := f.rules[i]
	f.rules = slices.Delete(f.rules, i, i+1)
	idx := int(req.Index)
	if idx > len(f.rules) {
		idx = len(f.rules)
	}
	f.rules = slices.Insert(f.rules, idx, r)
	return &pb.MoveRoutingResponse{}, nil
}

func useEditRulesDaemon(t *testing.T, f *editRulesDaemon) {
	t.Helper()
	t.Setenv("CI", "true")
	t.Setenv("TERM", "dumb")
	old := cachedClient
	cachedClient = f
	t.Cleanup(func() { cachedClient = old })
}

func TestPositionOnlyMoveSkipsAlterRouting(t *testing.T) {
	f := &editRulesDaemon{
		rules:    []*pb.RoutingRule{editRule("broken", true), editRule("other", false)},
		alterErr: errors.New("broken rule can't be altered"),
	}
	useEditRulesDaemon(t, f)
	snapshot := []*pb.RoutingRule{editRule("broken", true), editRule("other", false)}
	orig := ruleDraft{name: "broken", match: ruleMatch{"domain": []any{"example.com"}}, target: "proxy", index: 0}
	draft := orig
	draft.index = 1 // position only
	out, err := captureCommandOutput(t, func() error { return saveRule(orig, draft, snapshot, nil) })
	if err != nil {
		t.Fatalf("saveRule = %v, output %q", err, out)
	}
	if len(f.alters) != 0 {
		t.Fatalf("position-only move sent %d AlterRouting calls", len(f.alters))
	}
	if len(f.moves) != 1 || f.moves[0].RuleTag != "broken" || f.moves[0].Index != 1 {
		t.Fatalf("moves = %+v, want one move of broken to the end", f.moves)
	}
	if got := f.tags(); !slices.Equal(got, []string{"other", "broken"}) {
		t.Fatalf("order = %v, want [other broken]", got)
	}
}

func TestStaleSnapshotMoveFollowsNeighborAnchor(t *testing.T) {
	// The editor listed [a b c] and chose "Last" for a; another client appended d.
	f := &editRulesDaemon{rules: editRules("a", "b", "c", "d")}
	useEditRulesDaemon(t, f)
	snapshot := editRules("a", "b", "c")
	orig := ruleDraft{name: "a", match: ruleMatch{"domain": []any{"example.com"}}, target: "proxy", index: 0}
	draft := orig
	draft.index = 2
	out, err := captureCommandOutput(t, func() error { return saveRule(orig, draft, snapshot, nil) })
	if err != nil {
		t.Fatalf("saveRule = %v, output %q", err, out)
	}
	if len(f.alters) != 0 {
		t.Fatalf("move-only edit sent AlterRouting: %+v", f.alters)
	}
	if got := f.tags(); !slices.Equal(got, []string{"b", "c", "d", "a"}) {
		t.Fatalf("order = %v, want [b c d a]: stale index moved a before d", got)
	}
}

func TestConcurrentMoveRaceRetriesAndPlacesRuleLast(t *testing.T) {
	f := &editRulesDaemon{rules: editRules("a", "b", "c")}
	// Simulate another rule being appended after our listing but before MoveRouting.
	f.onMove = func(f *editRulesDaemon) {
		f.rules = append(f.rules, editRule("d", false))
	}
	useEditRulesDaemon(t, f)
	snapshot := editRules("a", "b", "c")
	orig := ruleDraft{name: "a", match: ruleMatch{"domain": []any{"example.com"}}, target: "proxy", index: 0}
	draft := orig
	draft.index = 2
	out, err := captureCommandOutput(t, func() error { return saveRule(orig, draft, snapshot, nil) })
	if err != nil {
		t.Fatalf("saveRule = %v, output %q", err, out)
	}
	if len(f.moves) < 2 {
		t.Fatalf("moves = %+v, want a retry after the concurrent append", f.moves)
	}
	if got := f.tags(); !slices.Equal(got, []string{"b", "c", "d", "a"}) {
		t.Fatalf("order = %v, want a last after the concurrent append", got)
	}
}

func TestMoveWithRemovedAnchorAbortsBeforeAlter(t *testing.T) {
	f := &editRulesDaemon{rules: editRules("a", "b")} // c was removed concurrently
	useEditRulesDaemon(t, f)
	snapshot := editRules("a", "b", "c")
	orig := ruleDraft{name: "a", match: ruleMatch{"domain": []any{"example.com"}}, target: "proxy", index: 0}
	draft := orig
	draft.target = "direct"
	draft.index = 1 // before c in the snapshot
	out, err := captureCommandOutput(t, func() error { return saveRule(orig, draft, snapshot, nil) })
	if err == nil {
		t.Fatalf("saveRule succeeded with its position anchor gone; output %q", out)
	}
	if len(f.alters) != 0 || len(f.moves) != 0 {
		t.Fatalf("partial edit: alters=%d moves=%d", len(f.alters), len(f.moves))
	}
	if got := f.tags(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("order changed: %v", got)
	}
}

func TestCombinedEditMoveRollsBackWhenAnchorDisappearsAfterAlter(t *testing.T) {
	f := &editRulesDaemon{rules: editRules("a", "b", "c")}
	f.onAlter = func(f *editRulesDaemon) {
		if i := f.find("c"); i >= 0 {
			f.rules = slices.Delete(f.rules, i, i+1)
		}
	}
	useEditRulesDaemon(t, f)
	snapshot := editRules("a", "b", "c")
	orig := ruleDraft{name: "a", match: ruleMatch{"domain": []any{"example.com"}}, target: "proxy", index: 0}
	draft := orig
	draft.target = "direct"
	draft.index = 1 // before c in the snapshot; c disappears right after AlterRouting
	out, err := captureCommandOutput(t, func() error { return saveRule(orig, draft, snapshot, nil) })
	if err == nil {
		t.Fatalf("saveRule succeeded despite failed move; output %q", out)
	}
	if len(f.alters) != 2 {
		t.Fatalf("alters = %d, want the change and its rollback", len(f.alters))
	}
	i := f.find("a")
	if i < 0 || f.rules[i].Target != "proxy" {
		t.Fatalf("rule was not restored: %+v", f.rules)
	}
	if got := f.tags(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("order = %v, want [a b]", got)
	}
	if strings.Contains(out, "Rule updated") {
		t.Fatalf("failed move claimed success: %q", out)
	}
	if !strings.Contains(out, "undone") {
		t.Fatalf("output = %q, want the undone change reported", out)
	}
}

func TestCombinedEditMoveReportsPartialWhenRollbackFails(t *testing.T) {
	f := &editRulesDaemon{rules: editRules("a", "b", "c")}
	f.onAlter = func(f *editRulesDaemon) {
		if i := f.find("c"); i >= 0 {
			f.rules = slices.Delete(f.rules, i, i+1)
		}
		f.alterErr = errors.New("rollback rejected")
	}
	useEditRulesDaemon(t, f)
	snapshot := editRules("a", "b", "c")
	orig := ruleDraft{name: "a", match: ruleMatch{"domain": []any{"example.com"}}, target: "proxy", index: 0}
	draft := orig
	draft.target = "direct"
	draft.index = 1
	out, err := captureCommandOutput(t, func() error { return saveRule(orig, draft, snapshot, nil) })
	if err == nil {
		t.Fatalf("saveRule succeeded despite failed move; output %q", out)
	}
	if len(f.alters) != 2 {
		t.Fatalf("alters = %d, want the change and attempted rollback", len(f.alters))
	}
	if i := f.find("a"); i < 0 || f.rules[i].Target != "direct" {
		t.Fatalf("expected the partial change to remain: %+v", f.rules)
	}
	if !strings.Contains(strings.ToLower(out), "partially updated") || !strings.Contains(out, "rollback rejected") {
		t.Fatalf("output = %q, want an explicit partial-update error with rollback failure", out)
	}
}

func TestRulesListQuotesEnableCommand(t *testing.T) {
	f := &editRulesDaemon{rules: []*pb.RoutingRule{{
		RuleTag:        "my rule",
		RuleJson:       `{"domain":["example.com"]}`,
		Target:         "direct",
		Disabled:       true,
		DisabledReason: "geo data lacks something",
	}}}
	useEditRulesDaemon(t, f)
	out, err := captureCommandOutput(t, func() error { return cmdRulesList(args{}) })
	if err != nil {
		t.Fatalf("cmdRulesList = %v, output %q", err, out)
	}
	want := "masir rules enable " + quoteArg("my rule")
	if !strings.Contains(out, want) {
		t.Fatalf("list output = %q, want %q", out, want)
	}
}

func TestCombinedRenameTargetAndMove(t *testing.T) {
	f := &editRulesDaemon{rules: editRules("a", "b", "c")}
	useEditRulesDaemon(t, f)
	snapshot := editRules("a", "b", "c")
	orig := ruleDraft{name: "a", match: ruleMatch{"domain": []any{"example.com"}}, target: "proxy", index: 0}
	draft := orig
	draft.name = "z"
	draft.target = "direct"
	draft.index = 2
	out, err := captureCommandOutput(t, func() error { return saveRule(orig, draft, snapshot, nil) })
	if err != nil {
		t.Fatalf("saveRule = %v, output %q", err, out)
	}
	if len(f.alters) != 1 || len(f.moves) != 1 {
		t.Fatalf("alters=%d moves=%d, want one of each", len(f.alters), len(f.moves))
	}
	if got := f.tags(); !slices.Equal(got, []string{"b", "c", "z"}) {
		t.Fatalf("order = %v, want [b c z]", got)
	}
	i := f.find("z")
	if i < 0 || f.rules[i].Target != "direct" {
		t.Fatalf("renamed rule = %+v", f.rules)
	}
	if f.alters[0].NewRuleTag == nil || *f.alters[0].NewRuleTag != "z" || f.alters[0].Target == nil || *f.alters[0].Target != "direct" {
		t.Fatalf("alter request = %+v", f.alters[0])
	}
}

func TestIfMissingFlag(t *testing.T) {
	unset, block, active := pb.MissingServer_MISSING_SERVER_UNSPECIFIED, pb.MissingServer_MISSING_SERVER_BLOCK, pb.MissingServer_MISSING_SERVER_USE_SELECTED
	pinned := ruleDraft{name: "a", match: ruleMatch{}, target: "config:s/c", missing: active}
	for name, tc := range map[string]struct {
		flags map[string][]string
		want  pb.MissingServer
		fails bool
	}{
		"left alone":             {map[string][]string{"rename": {"b"}}, active, false},
		"block":                  {map[string][]string{"if-missing": {"block"}}, block, false},
		"moved to another proxy": {map[string][]string{"via": {"config:s/d"}}, active, false},
		"no longer pinned":       {map[string][]string{"outbound": {"direct"}}, unset, false},
		"unknown value":          {map[string][]string{"if-missing": {"direct"}}, unset, true},
		"needs a pin":            {map[string][]string{"outbound": {"direct"}, "if-missing": {"block"}}, unset, true},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := draftFromFlags(args{flags: tc.flags}, pinned, nil)
			if (err != nil) != tc.fails {
				t.Fatalf("err = %v", err)
			}
			if err == nil && d.missing != tc.want {
				t.Fatalf("missing = %v, want %v", d.missing, tc.want)
			}
		})
	}
}

func TestIfMissingAloneIsSavedAndNamesAGoneProxy(t *testing.T) {
	f := &editRulesDaemon{rules: editRules("a")}
	useEditRulesDaemon(t, f)
	orig := ruleDraft{name: "a", match: ruleMatch{"domain": []any{"example.com"}}, target: "config:s/c", missing: pb.MissingServer_MISSING_SERVER_USE_SELECTED}
	draft := orig
	draft.missing = pb.MissingServer_MISSING_SERVER_BLOCK
	if _, err := captureCommandOutput(t, func() error { return saveRule(orig, draft, f.rules, nil) }); err != nil {
		t.Fatal(err)
	}
	if len(f.alters) != 1 || f.alters[0].WhenMissing != pb.MissingServer_MISSING_SERVER_BLOCK {
		t.Fatalf("alters = %v", f.alters)
	}
	gone := &pb.RoutingRule{Target: "config:s/c", TargetName: "Berlin", FellBack: true, ResolvedOutboundTag: "block"}
	if got := ui.StripANSI(ruleTargetText(gone, nil)); got != "Berlin unavailable → blocked" {
		t.Fatalf("text = %q", got)
	}
}

func TestQuittingTheBrokenRulesQuestionLeavesTheRuleAsItWas(t *testing.T) {
	quitAtTheQuestion(t)
	t.Cleanup(func() { inRulesPrompt = false })
	orig := ruleDraft{name: "a", match: ruleMatch{"domain": []any{"example.com"}}, target: "proxy", index: 0}
	changed, moved, both := orig, orig, orig
	changed.target, both.target = "direct", "direct"
	moved.index, both.index = 2, 2
	for name, tc := range map[string]struct {
		f     *editRulesDaemon
		draft ruleDraft
	}{
		"change":          {&editRulesDaemon{alterErr: brokenErr(t)}, changed},
		"move":            {&editRulesDaemon{moveErr: brokenErr(t), hasMove: true}, moved},
		"change and move": {&editRulesDaemon{moveErr: brokenErr(t), hasMove: true}, both},
		"older daemon":    {&editRulesDaemon{moveErr: brokenErr(t)}, both},
	} {
		tc.f.rules = editRules("a", "b", "c")
		useEditRulesDaemon(t, tc.f)
		code := 0
		out := printed(t, func() { code = report(saveRule(orig, tc.draft, editRules("a", "b", "c"), nil)) })
		if code != 130 || strings.Contains(out, "error:") {
			t.Errorf("%s: exit %d, want 130 and no failure:\n%s", name, code, out)
		}
		if i := tc.f.find("a"); i != 0 || tc.f.rules[i].Target != "proxy" {
			t.Errorf("%s: the rule changed: %+v", name, tc.f.rules)
		}
	}
}

func TestUnsetRefusesANameThatIsNoMatcher(t *testing.T) {
	for _, tc := range []struct {
		unset string
		fails bool
		want  string // the match that is left
	}{
		{"domain", false, `{"inboundTag":["tun"],"port":"443"}`},
		{"inboundTag", false, `{"domain":["example.com"],"port":"443"}`}, // from JSON; no flag sets it
		{"inboundTag,inboundTag", false, `{"domain":["example.com"],"port":"443"}`},
		{"source-port", false, `{"domain":["example.com"],"inboundTag":["tun"],"port":"443"}`}, // known, and not in this rule
		{"sourcePort", false, `{"domain":["example.com"],"inboundTag":["tun"],"port":"443"}`},
		{"app", false, `{"domain":["example.com"],"inboundTag":["tun"],"port":"443"}`},
		{"domains", true, ""},
		{"port,domains", true, ""},
	} {
		rule := editRule("netflix", false)
		rule.RuleJson = `{"domain":["example.com"],"inboundTag":["tun"],"port":"443"}`
		f := &editRulesDaemon{rules: []*pb.RoutingRule{rule}}
		useEditRulesDaemon(t, f)
		_, err := captureCommandOutput(t, func() error {
			return cmdRulesEdit(args{pos: []string{"netflix"}, flags: map[string][]string{"unset": {tc.unset}, "rename": {"films"}}})
		})
		if tc.fails {
			if err == nil || !strings.Contains(err.Error(), `"domains"`) || !strings.Contains(err.Error(), "source-port") || len(f.alters) != 0 {
				t.Errorf("--unset %s: %v, %d changes, want it refused with the names that work", tc.unset, err, len(f.alters))
			}
			continue
		}
		if err != nil {
			t.Errorf("--unset %s: %v", tc.unset, err)
		} else if f.rules[0].RuleJson != tc.want {
			t.Errorf("--unset %s left %s, want %s", tc.unset, f.rules[0].RuleJson, tc.want)
		}
	}
}

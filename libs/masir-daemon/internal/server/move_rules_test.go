package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func listedRules(t *testing.T, s *Server) []*pb.RoutingRule {
	t.Helper()
	res, err := s.ListRoutingRules(context.Background(), &pb.ListRoutingRulesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.SupportsMovingRules {
		t.Fatal("the daemon doesn't say it can move rules")
	}
	return res.Rules
}

func ruleOrder(t *testing.T, s *Server) string {
	t.Helper()
	var tags []string
	for _, r := range listedRules(t, s) {
		tags = append(tags, r.RuleTag)
	}
	return strings.Join(tags, " ")
}

func addDomainRule(t *testing.T, s *Server, tag, domain, target string) {
	t.Helper()
	addRule(t, s, tag, `{"domain":["`+domain+`"]}`, target)
}

func moveRules(s *Server, before string, tags ...string) error {
	_, err := s.MoveRules(context.Background(), &pb.MoveRulesRequest{RuleTags: tags, BeforeRuleTag: before})
	return err
}

// xrayStart changes when Xray is started again.
func xrayStart(t *testing.T, s *Server) uint64 {
	t.Helper()
	_, gen, running, err := s.xray.OutboundTraffic(context.Background())
	if err != nil || !running {
		t.Fatalf("xray runs: %v, %v", running, err)
	}
	return gen
}

func TestMovingRulesChangesWhichMatchesFirst(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	sub, ids := addSub(t, s, "Main")
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: ids["Main"]}); err != nil {
		t.Fatal(err)
	}
	pin := "config:" + sub + "/" + ids["Main"]
	addDomainRule(t, s, "all", "domain:shop.test", "direct")
	addDomainRule(t, s, "off", "domain:off.test", "block")
	addDomainRule(t, s, "ads", "full:ads.shop.test", "block")
	addDomainRule(t, s, "pinned", "full:pay.shop.test", pin)
	if _, err := s.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: []string{"off"}, Reason: "later"}); err != nil {
		t.Fatal(err)
	}
	on(t, s)
	was, started, before := listedRules(t, s), xrayStart(t, s), statusOf(t, s)
	if got := route(t, s, "ads.shop.test"); got != "direct" {
		t.Fatalf("ads -> %s before the move", got)
	}
	changes, unsubscribe := s.changes.subscribe()
	defer unsubscribe()

	if err := moveRules(s, "all", "pinned", "ads"); err != nil {
		t.Fatal(err)
	}
	if got := ruleOrder(t, s); got != "pinned ads all off" {
		t.Fatalf("order = %s", got)
	}
	if ads, pinned, rest := route(t, s, "ads.shop.test"), route(t, s, "pay.shop.test"), route(t, s, "shop.test"); ads != "block" || pinned != "sub-"+sub+"-"+ids["Main"] || rest != "direct" {
		t.Fatalf("after the move ads -> %s, pinned -> %s, the rest -> %s", ads, pinned, rest)
	}
	if xrayStart(t, s) != started {
		t.Fatal("the move started Xray again")
	}
	select {
	case <-changes:
	default:
		t.Fatal("a second client isn't told about the move")
	}
	now := statusOf(t, s)
	if now.ActiveConfigId != before.ActiveConfigId || now.ActiveSubscriptionId != before.ActiveSubscriptionId {
		t.Fatal("the move changed the selected server")
	}

	// A rule that is off moves too, and only the order of the rules changed.
	if err := moveRules(s, "ads", "off"); err != nil {
		t.Fatal(err)
	}
	if got := ruleOrder(t, s); got != "pinned off ads all" {
		t.Fatalf("order = %s", got)
	}
	for _, r := range listedRules(t, s) {
		i := slices.IndexFunc(was, func(o *pb.RoutingRule) bool { return o.RuleTag == r.RuleTag })
		if i < 0 || !proto.Equal(r, was[i]) {
			t.Errorf("the move changed a rule: %v", r)
		}
	}
	if xrayStart(t, s) != started {
		t.Fatal("moving a rule that is off started Xray again")
	}
}

func TestRefusedRuleMoveChangesNothing(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	for _, tag := range []string{"a", "b", "c"} {
		addDomainRule(t, s, tag, "full:"+tag+".test", "direct")
	}
	on(t, s)
	if _, err := s.RemoveRouting(ctx, &pb.RemoveRoutingRequest{RuleTag: "b"}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(s.dir, "routing.json")
	saved, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(file)
	revision, applied := s.changes.revision.Load(), s.routingGeneration
	for name, tc := range map[string]struct {
		before string
		tags   []string
		want   codes.Code
	}{
		"before one removed meanwhile":    {"b", []string{"c"}, codes.NotFound},
		"one removed meanwhile":           {"a", []string{"c", "b"}, codes.NotFound},
		"nothing":                         {"a", nil, codes.InvalidArgument},
		"twice":                           {"", []string{"c", "c"}, codes.InvalidArgument},
		"before itself":                   {"c", []string{"c"}, codes.InvalidArgument},
		"before one of masir's own rules": {xray.SelectedInboundTag, []string{"c"}, codes.NotFound},
		"one of masir's own rules":        {"a", []string{xray.SelectedInboundTag}, codes.NotFound},
		"to where it is":                  {"c", []string{"a"}, codes.OK},
		"all to where they are":           {"", []string{"a", "c"}, codes.OK},
	} {
		if err := moveRules(s, tc.before, tc.tags...); status.Code(err) != tc.want {
			t.Errorf("%s: %v, want %s", name, err, tc.want)
		}
	}
	if got := ruleOrder(t, s); got != "a c" {
		t.Fatalf("order = %s", got)
	}
	now, _ := os.ReadFile(file)
	if after, err := os.Stat(file); err != nil || string(now) != string(saved) || !after.ModTime().Equal(info.ModTime()) {
		t.Fatalf("the saved rules were written: %v", err)
	}
	if s.changes.revision.Load() != revision || s.routingGeneration != applied {
		t.Fatal("a move that changed nothing was applied or told to clients")
	}
}

// Older clients move by position.
func TestMoveRoutingStillTakesAnIndex(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	for _, tag := range []string{"a", "b", "c"} {
		addDomainRule(t, s, tag, "full:"+tag+".test", "direct")
	}
	for _, tc := range []struct {
		tag   string
		index uint32
		want  string
	}{{"c", 0, "c a b"}, {"c", 1, "a c b"}, {"a", 99, "c b a"}} {
		if _, err := s.MoveRouting(ctx, &pb.MoveRoutingRequest{RuleTag: tc.tag, Index: tc.index}); err != nil {
			t.Fatal(err)
		}
		if got := ruleOrder(t, s); got != tc.want {
			t.Fatalf("%s to %d gave %s, want %s", tc.tag, tc.index, got, tc.want)
		}
	}
	if _, err := s.MoveRouting(ctx, &pb.MoveRoutingRequest{RuleTag: "gone"}); status.Code(err) != codes.NotFound {
		t.Fatalf("a missing rule: %v", err)
	}
}

func TestRuleOrderSurvivesEditsAndARestart(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	for _, tag := range []string{"a", "b", "c", "d"} {
		addDomainRule(t, s, tag, "full:"+tag+".test", "direct")
	}
	if err := moveRules(s, "a", "d", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveRouting(ctx, &pb.RemoveRoutingRequest{RuleTag: "b"}); err != nil {
		t.Fatal(err)
	}
	addDomainRule(t, s, "last", "full:last.test", "block")
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "first", RuleJson: `{"domain":["full:first.test"]}`, Target: "block", Prepend: true}); err != nil {
		t.Fatal(err)
	}
	renamed := "dee"
	if _, err := s.AlterRouting(ctx, &pb.AlterRoutingRequest{RuleTag: "d", NewRuleTag: &renamed}); err != nil {
		t.Fatal(err)
	}
	const want = "first dee a c last"
	if got := ruleOrder(t, s); got != want {
		t.Fatalf("order = %s, want %s", got, want)
	}

	xc := xray.New("")
	t.Cleanup(func() { _ = xc.Close() })
	again := New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	again.StartIdle()
	boot(ctx, t, again, s.dir)
	if got := ruleOrder(t, again); got != want {
		t.Fatalf("after a restart the order = %s, want %s", got, want)
	}
}

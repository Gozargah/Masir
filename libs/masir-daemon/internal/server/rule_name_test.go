package server

import (
	"context"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/rulename"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The app and `rules add` name a rule nobody named. The daemon takes that name like any
// other: later commands find the rule by it, and a setup file carries it.
func TestADerivedNameIsARuleName(t *testing.T) {
	ctx := context.Background()
	first, second := newTestServer(t), newTestServer(t)
	taken := func(name string) bool {
		for _, r := range first.state.Rules {
			if r.Tag == name {
				return true
			}
		}
		return false
	}
	add := func(what, where, match string) {
		t.Helper()
		if _, err := first.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: rulename.New(what, where, taken), RuleJson: match, Target: where, Prepend: true}); err != nil {
			t.Fatal(err)
		}
	}
	add("Telegram", "direct", `{"process":["/Applications/Telegram.app/"]}`)
	add("Telegram", "direct", `{"domain":["telegram.org"]}`)
	add("masir", "block", `{"port":"1"}`)
	add("Iran websites", "direct", `{"domain":["domain:ir"]}`)
	// "masir-block" would be one of the daemon's own.
	if got := ruleOrder(t, first); got != "iran-websites-direct rule-masir-block telegram-direct-2 telegram-direct" {
		t.Fatalf("rules: %s", got)
	}
	renamed := "chat"
	if _, err := first.AlterRouting(ctx, &pb.AlterRoutingRequest{RuleTag: "telegram-direct", NewRuleTag: &renamed}); err != nil {
		t.Fatal(err)
	}
	if _, err := first.MoveRules(ctx, &pb.MoveRulesRequest{RuleTags: []string{"telegram-direct-2"}, BeforeRuleTag: "iran-websites-direct"}); err != nil {
		t.Fatal(err)
	}

	exported, _ := export(t, first)
	apply(t, second, exported)
	if got, want := ruleOrder(t, second), ruleOrder(t, first); got != want {
		t.Errorf("the other machine has %q, want %q", got, want)
	}
	if again, _ := export(t, second); again != exported {
		t.Errorf("the other machine exports something else:\n%s\nwant:\n%s", again, exported)
	}
}

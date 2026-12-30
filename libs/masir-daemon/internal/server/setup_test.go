package server

import (
	"context"
	"slices"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// `masir export` and `masir apply` rebuild a setup out of these requests, so what they
// answer and leave behind has to stay as it is here.

func TestAnOwnServersDocumentMakesTheSameServerAgain(t *testing.T) {
	ctx := context.Background()
	first, second := newTestServer(t), newTestServer(t)
	for text, name := range map[string]string{
		"trojan://pw@link.example.com:443?security=tls&sni=link.example.com#Linked": "Linked",
		trojan("json.example.com"): "Json",
	} {
		added, err := first.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: text, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		c := added.Configs[0]
		doc, err := first.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: subs.LocalID, ConfigId: c.Id})
		if err != nil {
			t.Fatal(err)
		}
		again, err := second.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: doc.Json, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if got := again.Configs[0]; got.ContentId != c.ContentId || got.Name != name {
			t.Errorf("%s came back as %q with other settings: %s", name, got.Name, doc.Json)
		}
	}
}

func TestOwnServersAreListedNewestFirst(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	for _, name := range []string{"a", "b", "c"} {
		if _, err := s.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: trojan(name + ".example.com"), Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: true})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range list.Subscriptions[0].Configs {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"c", "b", "a"}) {
		t.Errorf("listed as %v", names)
	}
}

// Apply adds a rule that is off with a match for nothing, turns it off, and only then gives
// it its own match.
func TestARuleThatIsOffStaysOffWhenItsMatchChanges(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	match := `{"domain":["full:real.example"]}`
	_, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "off", RuleJson: `{"domain":["full:masir.invalid"]}`, Target: "block"})
	if err == nil {
		_, err = s.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: []string{"off"}, Reason: "why"})
	}
	if err == nil {
		_, err = s.AlterRouting(ctx, &pb.AlterRoutingRequest{RuleTag: "off", RuleJson: &match})
	}
	if err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
	if r := list.Rules[0]; !r.Disabled || r.DisabledReason != "why" || r.RuleJson != match || r.Target != "block" {
		t.Errorf("the rule is %v", r)
	}
}

func TestAMovedRuleLandsAtItsIndexInTheNewOrder(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	for _, name := range []string{"a", "b", "c", "d"} {
		if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: name, RuleJson: `{"network":"udp"}`, Target: "block"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		name string
		to   uint32
		want string
	}{{"a", 2, "bcad"}, {"d", 0, "dbca"}, {"d", 3, "bcad"}} {
		if _, err := s.MoveRouting(ctx, &pb.MoveRoutingRequest{RuleTag: step.name, Index: step.to}); err != nil {
			t.Fatal(err)
		}
		list, _ := s.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
		var got string
		for _, r := range list.Rules {
			got += r.RuleTag
		}
		if got != step.want {
			t.Errorf("%s to %d: %s, want %s", step.name, step.to, got, step.want)
		}
	}
}

// Rules and the selection name servers by id, so a rename must not change one.
func TestASubscriptionKeepsItsServersWhenRenamed(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	id, before := addSub(t, s, "One", "Two")
	name, interval := "Renamed", uint32(360)
	res, err := s.AlterSubscription(ctx, &pb.AlterSubscriptionRequest{Id: id, Name: &name, CustomUpdateIntervalMinutes: &interval})
	if err != nil {
		t.Fatal(err)
	}
	if sub := res.Subscription; sub.Id != id || sub.Name != name || sub.CustomUpdateIntervalMinutes != interval {
		t.Errorf("altered to %v", sub)
	}
	got, _ := s.GetSubscription(ctx, &pb.GetSubscriptionRequest{Id: id})
	for _, c := range got.Configs {
		if before[c.Name] != c.Id {
			t.Errorf("server %q has a new id", c.Name)
		}
	}
}

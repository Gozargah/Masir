package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
)

// configOrder is the servers of a subscription by name, as both ways to list them give them.
func configOrder(t *testing.T, s *Server, sub string) (order string, custom bool) {
	t.Helper()
	ctx := context.Background()
	names := func(configs []*pb.SubscriptionConfig) string {
		var out []string
		for _, c := range configs {
			out = append(out, c.Name)
		}
		return strings.Join(out, " ")
	}
	got, err := s.GetSubscription(ctx, &pb.GetSubscriptionRequest{Id: sub})
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: true})
	if err != nil {
		t.Fatal(err)
	}
	if !list.SupportsMovingConfigs {
		t.Fatal("the daemon doesn't say it can move servers")
	}
	i := slices.IndexFunc(list.Subscriptions, func(s *pb.Subscription) bool { return s.Id == sub })
	if i < 0 {
		t.Fatalf("%s isn't listed", sub)
	}
	listed := list.Subscriptions[i]
	if names(got.Configs) != names(listed.Configs) || got.Subscription.CustomConfigOrder != listed.CustomConfigOrder {
		t.Fatalf("listed as %s, read as %s", names(listed.Configs), names(got.Configs))
	}
	return names(got.Configs), listed.CustomConfigOrder
}

func balancer(name string, hosts ...string) string {
	var outs []string
	for _, h := range hosts {
		outs = append(outs, strings.Replace(trojan(h), `{"protocol"`, `{"tag":"proxy-`+h+`","protocol"`, 1))
	}
	return `{"remarks":"` + name + `","outbounds":[` + strings.Join(outs, ",") + `],"routing":{"rules":[{"type":"field","network":"tcp,udp","balancerTag":"pool"}],` +
		`"balancers":[{"tag":"pool","selector":["proxy-"],"strategy":{"type":"random"}}]}}`
}

// The order of servers is only for showing them, whether the one that runs is a balancer
// with members of its own, a provider's server or one of the user's. A rule pinned to a
// server that is gone goes by its name, of which two servers here have one.
func TestMovingServersNeverTouchesRouting(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	single := func(name, host string) string {
		return strings.Replace(trojan(host), `{"protocol"`, `{"tag":"`+name+`","protocol"`, 1)
	}
	body := "[" + strings.Join([]string{balancer("Pool", "a.test", "b.test"), single("Netflix", "n1.test"), single("Netflix", "n2.test"), single("Last", "last.test")}, ",") + "]"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()
	added, err := s.AddSubscription(ctx, &pb.AddSubscriptionRequest{Url: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	sub := added.Subscription.Id
	got, err := s.GetSubscription(ctx, &pb.GetSubscriptionRequest{Id: sub})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Configs) != 4 || got.Configs[0].BalancerMembers != 2 {
		t.Fatalf("servers = %v", got.Configs)
	}
	pool, netflix, namesake, last := got.Configs[0].Id, got.Configs[1].Id, got.Configs[2].Id, got.Configs[3].Id
	own, err := s.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: "[" + single("Mine", "mine.test") + "," + single("Other", "other.test") + "]"})
	if err != nil {
		t.Fatal(err)
	}
	for tag, target := range map[string]string{"netflix": sub + "/" + netflix, "mine": subs.LocalID + "/" + own.Configs[0].Id} {
		if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: tag, RuleJson: `{"domain":["full:` + tag + `.test"]}`, Target: "config:" + target}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range s.state.Rules {
		if r := &s.state.Rules[i]; r.Tag == "netflix" {
			r.Target.ConfigID = "0123456789abcdef" // the provider replaced it since
		}
	}
	if c, ok := s.subs.Find(sub, "0123456789abcdef", "Netflix"); !ok || c.ID != netflix {
		t.Fatalf("the rule's server is found as %s", c.ID)
	}

	move := func(sub, before string, ids ...string) func() {
		return func() {
			t.Helper()
			if _, err := s.MoveConfigs(ctx, &pb.MoveConfigsRequest{SubscriptionId: sub, ConfigIds: ids, BeforeConfigId: before}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, active := range []serverRef{{sub, pool}, {sub, last}, {subs.LocalID, own.Configs[1].Id}} {
		if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: active.sub, ConfigId: active.config}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			on(t, s)
			if got := route(t, s, "netflix.test"); !strings.HasPrefix(got, "sub-"+sub+"-") {
				t.Fatalf("the pinned rule isn't kept: %s", got)
			}
		}
		touchesNothingThatRuns(t, s, "netflix.test", move(sub, pool, last, namesake))
		if order, custom := configOrder(t, s, sub); order != "Last Netflix Pool Netflix" || !custom {
			t.Fatalf("order = %s, custom %v", order, custom)
		}
		touchesNothingThatRuns(t, s, "mine.test", move(subs.LocalID, own.Configs[0].Id, own.Configs[1].Id))
		if order, custom := configOrder(t, s, subs.LocalID); order != "Other Mine" || custom {
			t.Fatalf("My Servers = %s, custom %v", order, custom)
		}
		touchesNothingThatRuns(t, s, "netflix.test", func() {
			if _, err := s.ResetConfigOrder(ctx, &pb.ResetConfigOrderRequest{SubscriptionId: sub}); err != nil {
				t.Fatal(err)
			}
		})
		if order, custom := configOrder(t, s, sub); order != "Pool Netflix Netflix Last" || custom {
			t.Fatalf("after the reset = %s, custom %v", order, custom)
		}
		move(subs.LocalID, "", own.Configs[1].Id)()
	}
}

type serverRef struct{ sub, config string }

func TestRefusedServerMove(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	sub, ids := addSub(t, s, "A", "B", "C")
	_, other := addSub(t, s, "Other")
	const gone = "0123456789abcdef"
	revision := s.changes.revision.Load()
	for name, tc := range map[string]struct {
		req  *pb.MoveConfigsRequest
		want codes.Code
	}{
		"before one removed meanwhile":        {&pb.MoveConfigsRequest{SubscriptionId: sub, ConfigIds: []string{ids["C"]}, BeforeConfigId: gone}, codes.NotFound},
		"one removed meanwhile":               {&pb.MoveConfigsRequest{SubscriptionId: sub, ConfigIds: []string{ids["C"], gone}, BeforeConfigId: ids["A"]}, codes.NotFound},
		"into another subscription":           {&pb.MoveConfigsRequest{SubscriptionId: sub, ConfigIds: []string{ids["C"]}, BeforeConfigId: other["Other"]}, codes.NotFound},
		"in a subscription removed meanwhile": {&pb.MoveConfigsRequest{SubscriptionId: gone, ConfigIds: []string{ids["C"]}}, codes.NotFound},
		"nothing":                             {&pb.MoveConfigsRequest{SubscriptionId: sub, BeforeConfigId: ids["A"]}, codes.InvalidArgument},
		"twice":                               {&pb.MoveConfigsRequest{SubscriptionId: sub, ConfigIds: []string{ids["C"], ids["C"]}}, codes.InvalidArgument},
		"before itself":                       {&pb.MoveConfigsRequest{SubscriptionId: sub, ConfigIds: []string{ids["C"]}, BeforeConfigId: ids["C"]}, codes.InvalidArgument},
	} {
		if _, err := s.MoveConfigs(ctx, tc.req); status.Code(err) != tc.want {
			t.Errorf("%s: %v, want %s", name, err, tc.want)
		}
	}
	// A move to where it already is and a reset of nothing succeed, with nothing to tell.
	if _, err := s.MoveConfigs(ctx, &pb.MoveConfigsRequest{SubscriptionId: sub, ConfigIds: []string{ids["A"]}, BeforeConfigId: ids["B"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetConfigOrder(ctx, &pb.ResetConfigOrderRequest{SubscriptionId: sub}); err != nil {
		t.Fatal(err)
	}
	if order, custom := configOrder(t, s, sub); order != "A B C" || custom || s.changes.revision.Load() != revision {
		t.Fatalf("order = %s, custom %v, clients told %v", order, custom, s.changes.revision.Load() != revision)
	}
	for id, want := range map[string]codes.Code{gone: codes.NotFound, subs.LocalID: codes.NotFound} {
		if _, err := s.ResetConfigOrder(ctx, &pb.ResetConfigOrderRequest{SubscriptionId: id}); status.Code(err) != want {
			t.Errorf("reset of %s: %v, want %s", id, err, want)
		}
	}
}

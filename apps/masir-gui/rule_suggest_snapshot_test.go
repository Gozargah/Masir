package main

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// suggestRules are somebody's rules: a few sites and apps, a country's websites, and enough
// more to fill the list.
func suggestRules(a *app) {
	a.rules.rules = []*pb.RoutingRule{
		{RuleTag: "opencode-ai-direct", RuleJson: `{"domain":["domain:opencode.ai"]}`, Target: "direct"},
		{RuleTag: "anthropic", RuleJson: `{"domain":["domain:anthropic.com","domain:claude.ai"]}`, Target: "config:s1/c2"},
		{RuleTag: "riot-client-direct", RuleJson: `{"process":["/Applications/Riot Client.app/"]}`, Target: "direct"},
		{RuleTag: "spotify-proxy", RuleJson: `{"process":["/Applications/Spotify.app/"]}`, Target: "proxy"},
		{RuleTag: "league-of-legends-direct", RuleJson: `{"process":["/Applications/League of Legends.app/"]}`, Target: "direct"},
		{RuleTag: "eu-posthog-com-proxy", RuleJson: `{"domain":["domain:eu.posthog.com"]}`, Target: "proxy"},
		{RuleTag: "iran-websites-direct", RuleJson: `{"domain":["geosite:category-ir"]}`, Target: "direct"},
	}
	for i := len(a.rules.rules); i < 24; i++ {
		a.rules.rules = append(a.rules.rules, &pb.RoutingRule{RuleTag: fmt.Sprintf("site%d-direct", i), RuleJson: fmt.Sprintf(`{"domain":["domain:site%d.test"]}`, i), Target: "direct"})
	}
	a.listsLoaded = true
	a.indexRules()
}

// suggestApps are apps with no path of this machine.
func suggestApps(a *app) {
	a.ruleApps = ruleAppState{rev: a.ruleApps.rev + 1}
	for _, v := range []struct {
		name    string
		running bool
	}{{"League of Legends", false}, {"Riot Client", true}, {"Spotify", true}, {"Spotube", false}, {"Telegram", true}, {"Terminal", false}} {
		a.ruleApps.all = append(a.ruleApps.all, ruleApp{Name: v.name, Path: "/Applications/" + v.name + ".app/", Icon: "/Applications/" + v.name + ".app", Running: v.running}.withSearch())
	}
}

// suggestLists are those of ruleShotLists and a few more.
type suggestLists struct{ pb.DaemonServiceClient }

func (suggestLists) ListGeoCategories(ctx context.Context, r *pb.ListGeoCategoriesRequest, _ ...grpc.CallOption) (*pb.ListGeoCategoriesResponse, error) {
	res, err := ruleShotLists{}.ListGeoCategories(ctx, r)
	if r.Kind == pb.GeoKind_GEO_KIND_SITE {
		for _, code := range []string{"category-ru", "spotify"} {
			res.Categories = append(res.Categories, &pb.GeoCategory{Code: code, Entries: 240})
		}
	}
	return res, err
}

// suggestShot opens the rules with apps and lists loaded, types into the search, and picks an
// offer if one is named.
func suggestShot(text, pick string, then func(*app, *ui.Tester)) func(*app, *ui.Tester) {
	return func(a *app, tt *ui.Tester) {
		suggestRules(a)
		a.d = suggestLists{a.d}
		a.ruleCatalogsAt = time.Time{}
		_ = tt.Click("RULES")
		suggestApps(a)
		a.refreshUI()
		tt.Advance(time.Second)
		if text != "" {
			tt.Type(text)
			tt.Advance(time.Second)
		}
		if pick != "" {
			_ = tt.Click(pick)
			tt.Advance(time.Second)
		}
		if then != nil {
			then(a, tt)
		}
	}
}

type suggestState struct {
	name, text, pick string
	then             func(*app, *ui.Tester)
}

// suggestStates are the states of the design, in its order, and a few more.
func suggestStates() []suggestState {
	const telegram = "Add a rule for Telegram: App, running"
	return []suggestState{
		{"1-nothing-typed", "", "", nil},
		{"2-only-yours", "league", "", nil},
		{"3-yours-and-more", "spot", "", nil},
		{"4-no-rule-yet", "telegram", "", nil},
		{"5-picked", "telegram", telegram, nil},
		{"6-added", "telegram", telegram, func(a *app, tt *ui.Tester) {
			a.d = &ruleEditorDaemon{fakeDaemon: ukServers()}
			_ = tt.Click("Send to Direct")
			tt.Frame()
			// Lit when the picture is taken, seconds later.
			a.ruleFind.addedAt = a.ruleFind.addedAt.Add(2400 * time.Millisecond)
		}},
		{"7-link", "https://eu.posthog.com/login", "", nil},
		{"8-range", "185.143.232.0/22", "", nil},
		{"9-port", "25", "", nil},
		{"10-country", "iran", "", nil},
		{"11-misspelled", "telegarm", "", nil},
		{"12-nothing", "zarinplaza", "", nil},
		{"half-an-address", "185.143.", "", nil},
		{"failed", "telegram", telegram, func(a *app, tt *ui.Tester) {
			a.ruleFind.err = "Couldn't reach the background service. Check the rule and try again."
			a.refreshUI()
			tt.Advance(time.Second)
		}},
		{"picked-last", "telegram", "Add a rule for Telegram Servers: Address list", nil},
		{"keyboard", "telegram", "", func(a *app, tt *ui.Tester) {
			for _, k := range []ui.Key{ui.KeyDown, ui.KeyEnter, ui.KeyRight, ui.KeyRight} {
				tt.Key(0, k)
			}
			tt.Advance(time.Second)
		}},
		{"country-picked", "russia", "Add a rule for Russia: Address list", nil},
		{"no-rules", "telegram", "", func(a *app, tt *ui.Tester) {
			a.rules.rules = nil
			a.indexRules()
			a.refreshUI()
			tt.Advance(time.Second)
		}},
		{"looking", "telegram", "", func(a *app, tt *ui.Tester) {
			a.ruleApps, a.ruleGeo, a.ruleGeoIP = ruleAppState{loading: true}, ruleGeoState{loading: true}, ruleGeoState{loading: true}
			a.ruleQuery = "terminal"
			a.refreshUI()
			tt.Advance(time.Second)
		}},
	}
}

func suggestShots() []struct {
	name string
	dark bool
	do   func(*app, *ui.Tester)
} {
	type shot = struct {
		name string
		dark bool
		do   func(*app, *ui.Tester)
	}
	var shots []shot
	for _, dark := range []bool{true, false} {
		theme := map[bool]string{true: "dark", false: "light"}[dark]
		for _, v := range suggestStates() {
			shots = append(shots, shot{"rules-search-" + v.name + "-" + theme, dark, suggestShot(v.text, v.pick, v.then)})
		}
	}
	return shots
}

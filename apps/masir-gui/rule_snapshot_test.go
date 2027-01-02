package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// ruleShotApps are apps with no path of this machine, so their tiles show the same picture
// wherever the images are made.
func ruleShotApps(a *app) {
	a.ruleApps = ruleAppState{rev: a.ruleApps.rev + 1}
	for _, v := range []struct {
		name    string
		running bool
	}{{"Discord", false}, {"Notes", false}, {"Spotify", true}, {"Steam", false}, {"Telegram", true}, {"Terminal", false}} {
		a.ruleApps.all = append(a.ruleApps.all, ruleApp{Name: v.name, Path: "/Applications/" + v.name + ".app/", Icon: "/Applications/" + v.name + ".app", Running: v.running}.withSearch())
	}
}

// ruleShotLists is a daemon with a few lists in its geo data.
type ruleShotLists struct{ pb.DaemonServiceClient }

func (ruleShotLists) ListGeoCategories(_ context.Context, r *pb.ListGeoCategoriesRequest, _ ...grpc.CallOption) (*pb.ListGeoCategoriesResponse, error) {
	codes := []string{"0x0", "category-ads-all", "category-bank-ir", "category-bank-ru", "category-ir", "google", "netflix", "telegram", "youtube"}
	if r.Kind == pb.GeoKind_GEO_KIND_IP {
		codes = []string{"ad", "cn", "de", "ir", "private", "ru", "telegram", "us"}
	}
	res := &pb.ListGeoCategoriesResponse{}
	for _, code := range codes {
		res.Categories = append(res.Categories, &pb.GeoCategory{Code: code, Entries: 240})
	}
	return res, nil
}

func ruleShotRules(a *app, n int) {
	a.rules.rules = []*pb.RoutingRule{
		{RuleTag: "ads-block", RuleJson: `{"domain":["geosite:category-ads-all"]}`, Target: "block"},
		{RuleTag: "mybank-com-direct", RuleJson: `{"domain":["domain:mybank.com"]}`, Target: "direct"},
	}
	for i := len(a.rules.rules); i < n; i++ {
		a.rules.rules = append(a.rules.rules, &pb.RoutingRule{RuleTag: fmt.Sprintf("rule-%d", i), RuleJson: fmt.Sprintf(`{"port":"%d"}`, 1000+i), Target: "proxy"})
	}
	a.listsLoaded = true
	a.indexRules()
}

// ruleShots are the rule editor and the pages it picks on, each in both themes.
func ruleShots() []struct {
	name string
	dark bool
	do   func(*app, *ui.Tester)
} {
	type shot = struct {
		name string
		dark bool
		do   func(*app, *ui.Tester)
	}
	newRule := func(target string, values map[string]string, lead string) func(*app) {
		return func(a *app) {
			a.newRule()
			st := &a.rulePage
			st.lead, st.target = lead, target
			for key, v := range values {
				st.values[key] = v
			}
			st.follow(lead)
		}
	}
	edit := func(match, target string, change func(*pb.RoutingRule)) func(*app) {
		return func(a *app) {
			r := &pb.RoutingRule{RuleTag: "shown", RuleJson: match, Target: target}
			if change != nil {
				change(r)
			}
			a.rules.rules[5] = r
			a.indexRules()
			a.editRule(r)
		}
	}
	var many []string
	for i := range 14 {
		many = append(many, fmt.Sprintf("domain:shop%d.example", i+1))
	}
	gone := func(r *pb.RoutingRule) {
		r.TargetName, r.FellBack, r.ResolvedOutboundTag = "Berlin", true, "block"
	}
	states := []struct {
		name string
		do   func(*app)
	}{
		{"new", func(a *app) { a.newRule() }},
		{"new-app", newRule("proxy", map[string]string{"process": "/Applications/Spotify.app/"}, "process")},
		{"new-websites", newRule("direct", map[string]string{"domain": "domain:mybank.com\nfull:pay.example.org\ngeosite:category-bank-ir"}, "domain")},
		{"new-advanced", newRule("config:s1/c2", map[string]string{"process": "/Applications/Steam.app/", "port": "27015-27050", "network": "udp"}, "process")},
		{"new-country", func(a *app) {
			a.newRule()
			a.answerCountry("ir", countryBoth)
			a.rulePage.target = "direct"
		}},
		{"new-older-service", func(a *app) {
			a.newRule()
			a.answerCountry("ir", countryBoth)
			st := &a.rulePage
			st.target, st.err, st.split = "direct", olderServiceText, true
		}},
		{"new-half-a-country", func(a *app) {
			a.newRule()
			a.rulePage.add("ip", "geoip:ir")
			a.rulePage.target, a.rulePage.half = "direct", "domain"
		}},
		{"new-everything", newRule("block", map[string]string{"process": "/Applications/Steam.app/\ncurl", "domain": "geosite:netflix", "ip": "geoip:de\n10.0.0.0/8", "port": "443", "network": "tcp", "protocol": "tls", "source": "192.168.1.20", "sourcePort": "5000-6000"}, "process")},
		{"prefilled", func(a *app) { a.newRuleAbout(ruleStart{startWebsite, "https://www.netflix.com/browse"}) }},
		{"restored", func(a *app) {
			newRule("", map[string]string{"domain": "domain:netflix.com"}, "domain")(a)
			(&shell{a: a}).stop()
			a.newRule()
		}},
		{"edit", func(a *app) { a.editRule(a.rules.rules[1]) }},
		{"edit-changed", func(a *app) { a.editRule(a.rules.rules[1]); a.rulePage.target = "block" }},
		{"edit-name", func(a *app) { a.editRule(a.rules.rules[1]); a.rulePage.naming = true }},
		{"edit-name-refused", func(a *app) {
			a.editRule(a.rules.rules[1])
			a.rulePage.naming, a.rulePage.name = true, "ads-block"
			a.rulePage.nameErr = a.nameProblem("ads-block")
		}},
		{"edit-remove", func(a *app) { a.editRule(a.rules.rules[1]); a.rulePage.removing = true }},
		{"edit-many", edit(`{"domain":["`+strings.Join(many, `","`)+`"]}`, "direct", nil)},
		{"edit-off", edit(`{"protocol":["bittorrent"]}`, "block", func(r *pb.RoutingRule) { r.Disabled = true })},
		{"edit-server-gone", edit(`{"domain":["domain:netflix.com"]}`, "config:s1/gone", gone)},
		{"edit-terminal", edit(`{"domain":["domain:netflix.com"],"attrs":{":method":"GET"},"inboundTag":["socks"]}`, "proxy", nil)},
		{"edit-terminal-shown", func(a *app) {
			edit(`{"domain":["domain:netflix.com"],"attrs":{":method":"GET"},"inboundTag":["socks"]}`, "proxy", nil)(a)
			a.rulePage.showExtra = true
		}},
		{"edit-removed-elsewhere", func(a *app) {
			a.editRule(a.rules.rules[1])
			a.rules.rules = a.rules.rules[2:]
		}},
		{"edit-unreadable", edit(`{`, "proxy", nil)},
		{"pick-app", func(a *app) { a.newRule(); ruleShotApps(a); a.openRulePick("process") }},
		{"pick-app-ticked", func(a *app) {
			a.newRule()
			ruleShotApps(a)
			a.rulePage.add("process", "/opt/tools/")
			a.openRulePick("process")
			a.tickEntry("process", "/Applications/Steam.app/", true)
		}},
		{"pick-app-path", func(a *app) {
			a.newRule()
			ruleShotApps(a)
			a.openRulePick("process")
			a.rulePage.pick.text = "/usr/local/bin/syncthing"
		}},
		{"pick-app-word", func(a *app) {
			a.newRule()
			ruleShotApps(a)
			a.openRulePick("process")
			a.rulePage.pick.text = "te"
		}},
		{"pick-app-loading", func(a *app) {
			a.newRule()
			a.ruleApps = ruleAppState{loading: true}
			a.openRulePick("process")
		}},
		{"pick-app-failed", func(a *app) {
			a.newRule()
			a.ruleApps = ruleAppState{err: "Couldn't list all of your apps. You can still paste a path."}
			a.openRulePick("process")
		}},
		{"pick-website", func(a *app) { a.newRule(); a.openRulePick("domain") }},
		{"pick-website-typed", func(a *app) {
			a.newRule()
			a.openRulePick("domain")
			a.rulePage.pick.text = "mybank.com/login"
		}},
		{"pick-website-search", func(a *app) {
			a.newRule()
			a.openRulePick("domain")
			a.rulePage.pick.text = "iran"
		}},
		{"pick-website-refused", func(a *app) {
			a.newRule()
			a.openRulePick("domain")
			a.rulePage.pick.text = "1.1.1.1"
		}},
		{"pick-website-loading", func(a *app) {
			a.newRule()
			a.ruleGeo = ruleGeoState{loading: true}
			a.openRulePick("domain")
		}},
		{"pick-website-failed", func(a *app) {
			a.newRule()
			a.ruleGeo = ruleGeoState{err: "Couldn't load the website lists."}
			a.openRulePick("domain")
		}},
		{"pick-match", func(a *app) {
			a.newRule()
			a.openRulePick("domain")
			a.rulePage.pick.text = "bank"
			a.openWebsiteMatch("")
		}},
		{"pick-country", func(a *app) { a.newRule(); a.openRulePage(ruleCountryPath) }},
		{"pick-country-part", func(a *app) { a.newRule(); a.openRulePage(ruleCountryPath); a.openCountry("ir") }},
		{"pick-country-addresses", func(a *app) { a.newRule(); a.openRulePage(ruleCountryPath); a.openCountry("de") }},
		{"pick-address", func(a *app) {
			a.newRule()
			a.openRulePickFor("ip", true)
		}},
		{"pick-address-typed", func(a *app) {
			a.newRule()
			a.rulePage.add("ip", "geoip:ir")
			a.openRulePick("ip")
			a.rulePage.pick.text = "10.0.0.0/8"
		}},
		{"pick-port", func(a *app) { a.newRule(); a.openRulePick("port") }},
		{"pick-port-refused", func(a *app) { a.newRule(); a.openRulePick("port"); a.rulePage.pick.text = "27015, 70000" }},
		{"pick-traffic", func(a *app) { a.newRule(); a.openRulePick("protocol") }},
		{"pick-device", func(a *app) { a.newRule(); a.openRulePick("source") }},
		{"pick-source-port", func(a *app) { a.newRule(); a.openRulePick("sourcePort") }},
		{"pick-more", func(a *app) {
			newRule("proxy", map[string]string{"process": "/Applications/Steam.app/"}, "process")(a)
			a.openRulePage(ruleMorePath)
		}},
		{"pick-server", func(a *app) { newRule("proxy", nil, "")(a); a.openRulePage(ruleServerPath) }},
		{"pick-missing", func(a *app) { newRule("config:s1/c2", nil, "")(a); a.openRulePage(ruleMissingPath) }},
	}
	var shots []shot
	for _, dark := range []bool{true, false} {
		theme := "light"
		if dark {
			theme = "dark"
		}
		for _, v := range states {
			shots = append(shots, shot{"rule-" + v.name + "-" + theme, dark, func(a *app, _ *ui.Tester) {
				ruleShotRules(a, 27)
				a.d = ruleShotLists{a.d}
				v.do(a)
				a.refreshUI()
			}})
		}
	}
	return shots
}

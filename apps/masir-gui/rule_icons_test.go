package main

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func iconRules(jsons ...string) []*pb.RoutingRule {
	var out []*pb.RoutingRule
	for i, j := range jsons {
		out = append(out, &pb.RoutingRule{RuleTag: string(rune('a' + i)), RuleJson: j, Target: "direct"})
	}
	return out
}

// Pictures a person knows come first, each once, and a rule that is off has none.
func TestRuleIconsPickWhatIsKnownAtAGlance(t *testing.T) {
	f := ukServers()
	f.rules = iconRules(
		`{"port":"25"}`,
		`{"domain":["domain:bank.test"]}`,
		`{"domain":["geosite:category-ir"]}`,
		`{"ip":["geoip:ir"]}`,
		`{"domain":["domain:github.com"]}`,
		`{"process":["/Applications/Off.app/"]}`,
		`{"process":["/Applications/Spotify.app/"]}`,
		`{"domain":["domain:books.test"]}`,
	)
	f.rules[5].Disabled = true
	a := newTestApp(f)
	a.siteIcons.known["github.com"] = new(ui.Bitmap)
	row := a.pickRuleIcons()
	if row.n != 5 || row.more != 3 {
		t.Fatalf("%d icons and %d more: %+v", row.n, row.more, row.infos)
	}
	if in := row.infos; in[0].flag == "" || in[1].site != "github.com" || in[2].appPath != "/Applications/Spotify.app/" || in[3].letter != "B" || in[4].icon != iconHash {
		t.Fatalf("icons = %+v", in)
	}
}

// They show with the rules open and closed. Only a pause and Direct have something else to say
// there.
func TestRuleIconsGiveWay(t *testing.T) {
	f := ukServers()
	f.rules = iconRules(`{"domain":["domain:bank.test"]}`, `{"domain":["domain:cafe.test"]}`)
	a := newTestApp(f)
	tt := tester(a)
	shows := func(text string) bool { return slices.Contains(tt.Texts(), text) } // all of it: "KB/s" has a B
	if !shows("B") || !shows("C") {
		t.Fatalf("closed: %q", tt.Texts())
	}
	click(t, tt, "RULES")
	letters := 0
	for _, text := range tt.Texts() {
		if text == "B" {
			letters++
		}
	}
	if letters != 2 { // the header's, and the row's
		t.Fatalf("open: %q", tt.Texts())
	}
	click(t, tt, "RULES")
	a.setFallback(pb.Fallback_FALLBACK_DIRECT)
	tt.Frame()
	if shows("B") || !tt.HasText("Direct") {
		t.Fatalf("direct: %q", tt.Texts())
	}
	a.setFallback(pb.Fallback_FALLBACK_PROXY)
	a.setRulesEnabled(false)
	tt.Frame()
	if shows("B") || !tt.HasText("Resume") {
		t.Fatalf("paused: %q", tt.Texts())
	}
	a.setRulesEnabled(true)
	tt.Frame()
	a.setRuleEnabled("a", false)
	tt.Frame()
	if shows("B") || !shows("C") || !shows("+1") {
		t.Fatalf("one off: %q", tt.Texts())
	}
}

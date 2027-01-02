package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// ruleEditorDaemon keeps the last request of each kind and has a few lists in its geo data.
type ruleEditorDaemon struct {
	*fakeDaemon
	add   *pb.AddRoutingRequest
	alter *pb.AlterRoutingRequest
	both  *pb.AddRulesRequest
	err   error
	older bool // it doesn't know AddRules
}

func (f *ruleEditorDaemon) AddRouting(_ context.Context, r *pb.AddRoutingRequest, _ ...grpc.CallOption) (*pb.AddRoutingResponse, error) {
	f.add = r
	return &pb.AddRoutingResponse{}, f.err
}

func (f *ruleEditorDaemon) AlterRouting(_ context.Context, r *pb.AlterRoutingRequest, _ ...grpc.CallOption) (*pb.AlterRoutingResponse, error) {
	f.alter = r
	return &pb.AlterRoutingResponse{}, f.err
}

func (f *ruleEditorDaemon) AddRules(_ context.Context, r *pb.AddRulesRequest, _ ...grpc.CallOption) (*pb.AddRulesResponse, error) {
	if f.older {
		return nil, status.Error(codes.Unimplemented, "unknown method AddRules")
	}
	f.both = r
	return &pb.AddRulesResponse{}, f.err
}

func (f *ruleEditorDaemon) ListGeoCategories(ctx context.Context, r *pb.ListGeoCategoriesRequest, _ ...grpc.CallOption) (*pb.ListGeoCategoriesResponse, error) {
	return ruleShotLists{}.ListGeoCategories(ctx, r)
}

// rulePages drives the editor as a person does, by what is on the screen.
type rulePages struct {
	*testing.T
	a  *app
	f  *ruleEditorDaemon
	tt *ui.Tester
}

func openRulePages(t *testing.T, open func(*app)) rulePages {
	t.Helper()
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	open(a)
	ruleShotApps(a)
	a.refreshUI()
	r := rulePages{t, a, f, tester(a)}
	r.tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	r.settle()
	return r
}

func (r rulePages) settle() {
	r.tt.Frame()
	r.tt.Advance(300 * time.Millisecond)
	r.tt.Frame()
}

func (r rulePages) click(labels ...string) {
	r.Helper()
	for _, label := range labels {
		if err := r.tt.Click(label); err != nil {
			r.Fatalf("on %s: %v: %q", r.a.path, err, r.tt.Texts())
		}
		r.settle()
	}
}

func (r rulePages) write(text string) {
	r.Helper()
	r.tt.Type(text)
	r.settle()
}

func (r rulePages) shows(texts ...string) {
	r.Helper()
	for _, text := range texts {
		if !r.tt.HasText(text) {
			r.Errorf("%s doesn't show %q: %q", r.a.path, text, r.tt.Texts())
		}
	}
}

func (r rulePages) on(path pagePath) {
	r.Helper()
	if r.a.path != path {
		r.Fatalf("on %s, want %s", r.a.path, path)
	}
}

func (r rulePages) disabled(label string, want bool) {
	r.Helper()
	before, added := r.a.path, r.f.add
	_ = r.tt.Click(label)
	r.settle()
	if moved := r.a.path != before || r.f.add != added || r.a.rulePage.err != ""; moved == want {
		r.Fatalf("%q disabled = %v, want %v", label, !moved, want)
	}
}

// saved is the one rule that was added, as match and target.
func (r rulePages) saved(match, target string) {
	r.Helper()
	if r.f.add == nil {
		r.Fatalf("nothing was saved: %q", r.a.rulePage.err)
	}
	if got := r.f.add; got.RuleJson != match || got.Target != target || !got.Prepend {
		r.Fatalf("saved %s to %s, first %v; want %s to %s", got.RuleJson, got.Target, got.Prepend, match, target)
	}
	r.on(mainPath)
	if first := r.a.rules.rules[0].RuleTag; first != r.f.add.RuleTag {
		r.Fatalf("the list starts with %q, want the new rule", first)
	}
}

// ---- the empty page ----

func TestANewRuleAsksTwoQuestionsInView(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	r.shows("New Rule", "WHAT IS IT ABOUT?", "An app", "A website or service", "A country", "An address or port", "Something else…",
		"WHERE DOES IT GO?", "Proxy", "Direct", "Block")
	if r.a.rulePage.target != "" {
		t.Fatalf("a destination is picked already: %q", r.a.rulePage.target)
	}
	if _, ok := r.tt.Find("What the rule does"); ok {
		t.Fatal("the page explains a rule that isn't there yet")
	}
	for _, label := range []string{"Remove rule", "Use this rule", "Name in the terminal"} {
		if _, ok := r.tt.Find(label); ok {
			t.Errorf("a new rule has %q", label)
		}
	}
}

func TestSaveWaitsForBothAnswers(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	r.disabled("Save rule", true)
	r.click("Direct")
	r.disabled("Save rule", true)

	r = openRulePages(t, (*app).newRule)
	r.click("A website or service")
	r.write("mybank.com")
	r.click("Add mybank.com")
	r.disabled("Save rule", true)
	r.shows("WHERE DOES IT GO?")
	r.click("Direct")
	r.shows("GOES TO", "THIS WEBSITE", "mybank.com skips the proxy and uses your normal connection. Checked first, before your 3 other rules.")
	r.click("Save rule")
	r.saved(`{"domain":["domain:mybank.com"]}`, "direct")
}

// ---- saving ----

func TestRuleEditorPreservesAdvancedConditions(t *testing.T) {
	st := decodeRule(&pb.RoutingRule{RuleTag: "work", Target: "direct", RuleJson: `{"domain":["domain:example.com"],"network":"tcp,udp","attrs":"attrs[':method'] == 'GET'","inboundTag":["tun"]}`})
	st.values["port"] = "443"
	raw, err := st.matchJSON()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	if string(m["inboundTag"]) != `["tun"]` || string(m["attrs"]) != `"attrs[':method'] == 'GET'"` {
		t.Fatalf("lost advanced matchers: %s", raw)
	}
	if string(m["network"]) != `"tcp,udp"` {
		t.Fatalf("network changed: %s", raw)
	}
}

func TestRuleValidation(t *testing.T) {
	for _, v := range []struct {
		k, v  string
		valid bool
	}{{"port", "443,1000-2000", true}, {"port", "65536", false}, {"port", "2000-1000", false}, {"port", "+80", false}, {"ip", "2001:db8::/32", true}, {"ip", "999.1.1.1", false}, {"ip", "geoip:private", true}, {"source", "geoip:private", false}, {"domain", "https://example.com/path", false}, {"domain", "regexp:[", false}, {"domain", "regexp:^a{1,3}$", true}, {"process", "/Applications/My App.app/\nC:\\Program Files\\App\\App.exe", true}, {"protocol", "tls,quic", true}, {"protocol", "anything", false}} {
		if err := validateRuleCondition(v.k, v.v); (err == nil) != v.valid {
			t.Errorf("%s %q: %v", v.k, v.v, err)
		}
	}
	st := decodeRule(nil)
	if _, err := st.matchJSON(); err == nil {
		t.Fatal("allowed catch-all rule")
	}
}

func TestRuleInvalidDataCannotBeOverwritten(t *testing.T) {
	st := decodeRule(&pb.RoutingRule{RuleJson: `null`})
	st.values["port"] = "443"
	if _, err := st.matchJSON(); err == nil {
		t.Fatal("allowed overwriting invalid original data")
	}
	st = decodeRule(&pb.RoutingRule{RuleJson: `{"protocol":["future-protocol"],"network":["tcp","udp"]}`})
	st.values["port"] = "443"
	raw, err := st.matchJSON()
	if err != nil || !strings.Contains(raw, `"network":["tcp","udp"]`) || !strings.Contains(raw, "future-protocol") {
		t.Fatalf("existing match changed: %s %v", raw, err)
	}
}

func TestRuleEditorFailureRetainsDraft(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	r.f.err = errors.New("save failed")
	r.a.rulePage.add("port", "443")
	r.a.rulePage.target = "proxy"
	r.a.refreshUI()
	r.settle()
	r.click("Save rule")
	r.on(ruleEditPath)
	if st := r.a.rulePage; st.busy || !strings.Contains(st.err, "Check the rule") || st.values["port"] != "443" {
		t.Fatalf("failed save lost the rule: %q %v", st.err, st.values)
	}
	r.shows(r.a.rulePage.err, "Port 443")
	if len(r.a.rules.rules) != 3 {
		t.Fatal("a rule that wasn't saved is in the list")
	}
}

func TestRuleCreateAfterRefreshShowsOneRow(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.newRule()
	a.rulePage.values["domain"], a.rulePage.target = "domain:example.com", "proxy"
	var pending []func()
	a.post = func(fn func()) { pending = append(pending, fn) }
	a.refreshUI()
	a.saveRule()
	// The daemon's revision refresh reaches the UI before AddRouting's completion.
	f.rules = append([]*pb.RoutingRule{{RuleTag: "example-com-proxy", RuleJson: `{"domain":["domain:example.com"]}`, Target: "proxy"}}, f.rules...)
	a.refreshLists()
	if len(pending) != 2 {
		t.Fatalf("expected save and refresh completions, got %d", len(pending))
	}
	pending[1]()
	pending[0]()
	rows := 0
	for _, item := range a.ruleListItems() {
		if item.rule.RuleTag == "example-com-proxy" {
			rows++
		}
	}
	if rows != 1 {
		t.Fatalf("new rule appears in %d UI rows; storage contains one", rows)
	}
}

// Nothing on the page may change what is on its way to the daemon.
func TestTheEditorIsStillDuringASave(t *testing.T) {
	r := openRulePages(t, func(a *app) {
		a.newRule()
		a.rulePage.add("domain", "domain:a.example")
		a.rulePage.target = "config:s1/c2"
	})
	release := held(r.a)
	r.click("Save rule")
	if !r.a.rulePage.busy {
		t.Fatal("the save didn't start")
	}
	for _, label := range []string{"Direct", "Remove a.example", "+ Another website", "Narrow it down…", "Change a.example", "Server: Germany", "If it's removed: Block this traffic", "Cancel", "Back", "Save rule"} {
		_ = r.tt.Click(label)
		r.settle()
		r.on(ruleEditPath)
	}
	if st := r.a.rulePage; st.target != "config:s1/c2" || st.values["domain"] != "domain:a.example" {
		t.Fatalf("changed during the save: %q %v", st.target, st.values)
	}
	release()
	r.settle()
	r.saved(`{"domain":["domain:a.example"]}`, "config:s1/c2")
}

// ---- an existing rule ----

func TestAClickOnARuleOpensItsEditor(t *testing.T) {
	a, _, tt := openRules(t)
	if err := tt.Click(ltr("bank.test")); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.path != ruleEditPath || a.rulePage.original != "r2" {
		t.Fatalf("on %s with %q", a.path, a.rulePage.original)
	}
	for _, text := range []string{"Rule", "THIS WEBSITE", "Only this exact name", "bank.test skips the proxy. Rule 2 of 3, off.", "Name in the terminal", "r2", "This rule is off. While off, later rules decide."} {
		if !tt.HasText(text) {
			t.Errorf("no %q: %q", text, tt.Texts())
		}
	}
}

func TestAnExistingRuleSavesOnlyOnceChanged(t *testing.T) {
	r := openRulePages(t, func(a *app) { a.editRule(a.ruleByTag("r1")) })
	unsaved := func() {
		t.Helper()
		_ = r.tt.Click("Save rule")
		r.settle()
		if r.f.alter != nil || r.a.path != ruleEditPath {
			t.Fatal("an unchanged rule could be saved")
		}
	}
	unsaved()
	r.click("Direct")
	r.click("Proxy") // and back
	unsaved()
	r.click("Block", "Save rule")
	if f := r.f.alter; f == nil || f.RuleTag != "r1" || f.GetTarget() != "block" || f.NewRuleTag != nil || f.GetRuleJson() != `{"domain":["geosite:google","full:a.test"]}` {
		t.Fatalf("saved %+v", f)
	}
	r.on(mainPath)
	if got := r.a.ruleByTag("r1"); got == nil || got.Target != "block" || r.a.rules.rules[0] != got {
		t.Fatalf("the list wasn't updated in place: %+v", got)
	}
}

func TestTheSwitchTurnsARuleOffFromItsPage(t *testing.T) {
	r := openRulePages(t, func(a *app) { a.editRule(a.ruleByTag("r1")) })
	r.a.rulePage.target = "direct" // the switch doesn't need, or lose, what isn't saved
	r.click("Use this rule")
	if rule := r.a.liveRule(); !rule.Disabled || !r.f.called("rule r1 off") {
		t.Fatal("the switch didn't turn the rule off")
	}
	r.shows("This rule is off. While off, later rules decide.")
	if r.a.rulePage.target != "direct" || r.a.path != ruleEditPath {
		t.Fatal("the switch lost the change on the page")
	}
}

func TestTheSwitchGoesBackWhenRefused(t *testing.T) {
	f := ukServers()
	f.failEnable = errFake
	a := newTestApp(f)
	a.editRule(a.ruleByTag("r1"))
	release := held(a)
	tt := tester(a)
	tt.Resize(float32(panelWidth), 600)
	tt.Frame()
	tt.Frame()
	sw, ok := tt.Find("Use this rule")
	if !ok {
		t.Fatalf("switch not found: %v", tt.Texts())
	}
	side := func(want, when string) {
		t.Helper()
		tt.Advance(time.Second)
		if got := switchKnobSide(tt, sw); got != want {
			t.Fatalf("knob %s is on the %s, want %s", when, got, want)
		}
	}
	side("right", "at first")
	if err := tt.Click("Use this rule"); err != nil {
		t.Fatal(err)
	}
	side("left", "before the answer")
	release()
	side("right", "after the refusal")
	if r := a.ruleByTag("r1"); r == nil || r.Disabled {
		t.Fatalf("daemon rule changed despite failure: %+v", r)
	}
}

func TestTheNameForTheTerminalCanBeChanged(t *testing.T) {
	r := openRulePages(t, func(a *app) { a.editRule(a.ruleByTag("r1")) })
	r.click("Change the name")
	r.tt.KeyPress(0, ui.KeyBackspace) // r1 to r2
	r.write("2")
	r.click("Save rule")
	if r.f.alter != nil {
		t.Fatal("saved a name another rule has")
	}
	r.shows("Another rule has this name.")
	r.click("Name in the terminal")
	r.write("b")
	if r.tt.HasText("Another rule has this name.") {
		t.Fatal("the refusal stays after the name changed")
	}
	r.click("Save rule")
	if f := r.f.alter; f == nil || f.RuleTag != "r1" || f.GetNewRuleTag() != "r2b" {
		t.Fatalf("saved %+v", f)
	}
	if r.a.ruleByTag("r1") != nil || r.a.ruleByTag("r2b") == nil {
		t.Fatal("the list doesn't have the new name")
	}
	for name, want := range map[string]bool{"": true, "masir-x": true, "fine": false} {
		if got := r.a.nameProblem(name) != ""; got != want {
			t.Errorf("%q refused = %v", name, got)
		}
	}
}

func TestManyEntriesAreFolded(t *testing.T) {
	var sites []string
	for _, c := range "abcdefghijkl" {
		sites = append(sites, `"domain:`+string(c)+`.example"`)
	}
	rule := &pb.RoutingRule{RuleTag: "long", RuleJson: `{"domain":[` + strings.Join(sites, ",") + `]}`, Target: "direct"}
	r := openRulePages(t, func(a *app) {
		a.rules.rules = append(a.rules.rules, rule)
		a.indexRules()
		a.editRule(rule)
	})
	r.shows("ANY OF THESE WEBSITES", "Show 7 more", "e.example", "+ Another website")
	if r.tt.HasText("f.example") {
		t.Fatal("the sixth entry shows")
	}
	r.click("Show 7 more")
	r.shows("f.example")
	if r.a.rulePage.changed() {
		t.Fatal("looking at the entries changed the rule")
	}
}

// An entry list of thousands is laid out a screen at a time, and the page stays as tall as
// a page may be.
func TestALongRuleBuildsOnlyVisibleRows(t *testing.T) {
	var sites []string
	for i := range 3000 {
		sites = append(sites, fmt.Sprintf(`"domain:site%d.example"`, i))
	}
	rule := &pb.RoutingRule{RuleTag: "long", RuleJson: `{"domain":[` + strings.Join(sites, ",") + `]}`, Target: "direct"}
	r := openRulePages(t, func(a *app) {
		a.rules.rules = append(a.rules.rules, rule)
		a.indexRules()
		a.editRule(rule)
		a.rulePage.opened["domain"] = true
	})
	r.tt.Resize(panelWidth, r.a.restHeight())
	r.settle()
	if h := r.a.restHeight(); h != ruleEditHeight {
		t.Fatalf("the page is %v tall, want %v", h, ruleEditHeight)
	}
	rows := 0
	for _, text := range r.tt.Texts() {
		if strings.HasSuffix(text, ".example") && strings.HasPrefix(text, "Change ") {
			rows++
		}
	}
	if rows == 0 || rows > 40 {
		t.Fatalf("built %d rows", rows)
	}
	if save, ok := r.tt.Find("Save rule"); !ok || save.Y+save.H > r.a.restHeight() {
		t.Fatalf("the buttons are out of view: %+v", save)
	}
}

func TestARuleWithAGoneServerOffersAnother(t *testing.T) {
	rule := &pb.RoutingRule{RuleTag: "bank", RuleJson: `{"domain":["domain:bank.example"]}`, Target: "config:gone/x", TargetName: "Berlin", FellBack: true, ResolvedOutboundTag: "block", WhenMissing: pb.MissingServer_MISSING_SERVER_BLOCK}
	r := openRulePages(t, func(a *app) {
		a.rules.rules = []*pb.RoutingRule{rule}
		a.indexRules()
		a.editRule(rule)
	})
	r.shows("Berlin left its subscription, so this traffic is blocked.")
	if _, name := r.a.pinnedServer("gone/x"); name != "Berlin" {
		t.Fatalf("a gone server is called %q", name)
	}
	r.click("Pick another server")
	r.on(ruleServerPath)
	r.click("Use marzban 🇩🇪 Deutschland")
	r.on(ruleEditPath)
	if r.tt.HasText(missingServerText(rule)) {
		t.Fatal("the warning stays after another server was picked")
	}
	r.click("Save rule")
	if f := r.f.alter; f == nil || f.GetTarget() != "config:s1/c2" {
		t.Fatalf("saved %+v", f)
	}
	rule.Disabled = true
	if missingServerText(rule) != "" {
		t.Fatal("a rule that is off has nothing to warn about")
	}
}

func TestConditionsFromTheTerminalAreShownAndKept(t *testing.T) {
	rule := &pb.RoutingRule{RuleTag: "odd", RuleJson: `{"attrs":{":method":"GET"},"domain":["domain:a.example"],"inboundTag":["socks"]}`, Target: "direct"}
	r := openRulePages(t, func(a *app) {
		a.rules.rules = append(a.rules.rules, rule)
		a.indexRules()
		a.editRule(rule)
	})
	r.shows("SET IN THE TERMINAL", "2 advanced conditions")
	r.click("Show what was set in the terminal")
	r.shows(`inboundTag: [`, `  ":method": "GET"`)
	r.click("Block", "Save rule")
	var m map[string]any
	if f := r.f.alter; f == nil || json.Unmarshal([]byte(f.GetRuleJson()), &m) != nil || m["attrs"] == nil || m["inboundTag"] == nil || m["domain"] == nil {
		t.Fatalf("lost a condition: %+v", f)
	}
}

func TestAnUnreadableRuleCanOnlyGoOrBeTurnedOff(t *testing.T) {
	rule := &pb.RoutingRule{RuleTag: "odd", RuleJson: `{`, Target: "direct"}
	r := openRulePages(t, func(a *app) {
		a.rules.rules = append(a.rules.rules, rule)
		a.indexRules()
		a.editRule(rule)
	})
	r.shows("Masir can't read what this rule matches, so it can't be changed here. You can still turn it off or remove it.")
	r.click("Block")
	_ = r.tt.Click("Save rule")
	if r.f.alter != nil {
		t.Fatal("saved over a match that can't be read")
	}
	if _, ok := r.tt.Find("Use this rule"); !ok {
		t.Fatal("no switch")
	}
}

// ---- prefilled ----

func TestANewRuleCanOpenWithItsFirstAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		start ruleStart
		match string // empty: both a country's rules
		title string
	}{
		"app":          {ruleStart{startApp, "/Applications/Spotify.app"}, `{"process":["/Applications/Spotify.app/"]}`, "Spotify"},
		"link":         {ruleStart{startWebsite, "https://www.netflix.com/browse"}, `{"domain":["domain:netflix.com"]}`, "netflix.com"},
		"list":         {ruleStart{startList, "youtube"}, `{"domain":["geosite:youtube"]}`, "YouTube"},
		"its value":    {ruleStart{startList, "geosite:youtube"}, `{"domain":["geosite:youtube"]}`, "YouTube"},
		"address":      {ruleStart{startAddress, "10.0.0.0/8"}, `{"ip":["10.0.0.0/8"]}`, "10.0.0.0/8"},
		"port":         {ruleStart{startPort, "udp 27015"}, `{"network":"udp","port":"27015"}`, "Port 27015"},
		"country":      {ruleStart{startCountry, "IR"}, "", "Iran"},
		"no site list": {ruleStart{startCountry, "de"}, `{"ip":["geoip:de"]}`, "Germany"},
	} {
		t.Run(name, func(t *testing.T) {
			r := openRulePages(t, func(a *app) { a.newRuleAbout(tc.start) })
			r.on(ruleEditPath)
			r.shows(tc.title, "WHERE DOES IT GO?")
			r.disabled("Save rule", true)
			r.click("Direct", "Save rule")
			if tc.match != "" {
				r.saved(tc.match, "direct")
			} else if r.f.both == nil || len(r.f.both.Rules) != 2 {
				t.Fatalf("saved %+v", r.f.both)
			}
		})
	}
	r := openRulePages(t, func(a *app) { a.newRuleAbout(ruleStart{startAddress, "nonsense"}) })
	r.shows("WHAT IS IT ABOUT?")
}

// A start from elsewhere doesn't take a rule that is half written, or its place.
func TestAStartLeavesTheDraft(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	a.rulePage.add("port", "443")
	(&shell{a: a}).stop()
	a.newRuleAbout(ruleStart{startWebsite, "a.example"})
	if a.rulePage.restored || a.rulePage.values["port"] != "" {
		t.Fatalf("opened the draft: %v", a.rulePage.values)
	}
	a.goBack()
	a.newRule()
	if a.rulePage.values["port"] != "443" {
		t.Fatalf("the draft is lost: %v", a.rulePage.values)
	}
}

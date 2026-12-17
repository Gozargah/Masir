package main

import (
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
)

func TestImportCompletionDoesNotPopRuleEditorDraft(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	var pending []func()
	a.async = func(fn func()) { pending = append(pending, fn) }
	a.refreshUI()
	a.subURL = "https://example.com/slow"
	a.openPage(addSubscriptionPath)
	a.addSubscription()
	if !a.subBusy || len(pending) == 0 {
		t.Fatalf("import did not start: busy=%v pending=%d", a.subBusy, len(pending))
	}
	a.goBack()
	a.newRule()
	a.rulePage.name = "draft"
	a.rulePage.values["port"] = "443"
	a.open, a.query, a.scrollToSubID = sectionRules, "keep", "keep-sub"
	a.refreshUI()
	if a.path != ruleEditPath {
		t.Fatalf("setup failed: path=%s", a.path)
	}
	pending[0]()
	if a.path != ruleEditPath || a.rulePage.name != "draft" || a.rulePage.values["port"] != "443" {
		t.Fatalf("import completion disturbed the rule draft: path=%s name=%q port=%q", a.path, a.rulePage.name, a.rulePage.values["port"])
	}
	if a.open != sectionRules || a.query != "keep" || a.scrollToSubID != "keep-sub" {
		t.Fatalf("background import changed main-page list state: open=%v query=%q scroll=%q", a.open, a.query, a.scrollToSubID)
	}
	if a.subBusy {
		t.Fatal("import stayed busy")
	}
}

func TestImportCompletionAfterPanelReopenDoesNotPopNewDraft(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	var pending []func()
	a.async = func(fn func()) { pending = append(pending, fn) }
	a.refreshUI()
	a.subURL = "https://example.com/slow"
	a.openPage(addSubscriptionPath)
	a.addSubscription()
	a.resetForOpen()
	a.newRule()
	a.rulePage.name = "fresh"
	a.rulePage.values["domain"] = "domain:fresh.test"
	a.open, a.query, a.scrollToSubID = sectionRules, "keep", "keep-sub"
	a.refreshUI()
	pending[0]()
	if a.path != ruleEditPath || a.rulePage.name != "fresh" || a.rulePage.values["domain"] != "domain:fresh.test" {
		t.Fatalf("stale import completion popped the new editor: path=%s name=%q domain=%q", a.path, a.rulePage.name, a.rulePage.values["domain"])
	}
	if a.open != sectionRules || a.query != "keep" || a.scrollToSubID != "keep-sub" {
		t.Fatalf("stale import completion changed main-page state: open=%v query=%q scroll=%q", a.open, a.query, a.scrollToSubID)
	}
}

func TestImportCompletionDoesNotClearAnotherAddSession(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	var pending []func()
	a.async = func(fn func()) { pending = append(pending, fn) }
	a.refreshUI()
	a.subURL = "https://example.com/first"
	a.openPage(addSubscriptionPath)
	a.addSubscription()
	a.goBack()
	a.openPage(addSubscriptionPath)
	a.subURL = "https://example.com/second"
	a.refreshUI()
	pending[0]()
	if a.path != addSubscriptionPath || a.subURL != "https://example.com/second" {
		t.Fatalf("stale import completion changed a newer add draft: path=%s url=%q", a.path, a.subURL)
	}
	if a.subBusy {
		t.Fatal("import stayed busy")
	}
}

func TestStaleRuleSaveDoesNotPopNewDraft(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	old := &pb.RoutingRule{RuleTag: "old", RuleJson: `{"domain":["domain:old.test"]}`, Target: "proxy"}
	a.rules.rules = append(a.rules.rules, old)
	a.refreshUI()
	a.editRule(old)
	a.rulePage.name = "old"
	a.refreshUI()
	var pending []func()
	a.async = func(fn func()) { pending = append(pending, fn) }
	a.refreshUI()
	a.saveRule()
	if !a.rulePage.busy || len(pending) == 0 {
		t.Fatalf("save did not start: busy=%v pending=%d", a.rulePage.busy, len(pending))
	}
	a.resetForOpen()
	a.newRule()
	a.rulePage.name = "fresh"
	a.rulePage.values["port"] = "443"
	a.open, a.query, a.scrollToSubID = sectionRules, "keep", "keep-sub"
	a.refreshUI()
	pending[0]()
	if a.path != ruleEditPath || a.rulePage.name != "fresh" || a.rulePage.values["port"] != "443" {
		t.Fatalf("stale save completion popped the new draft: path=%s name=%q port=%q", a.path, a.rulePage.name, a.rulePage.values["port"])
	}
	if a.open != sectionRules || a.query != "keep" || a.scrollToSubID != "keep-sub" {
		t.Fatalf("stale save completion changed main-page state: open=%v query=%q scroll=%q", a.open, a.query, a.scrollToSubID)
	}
	if a.ruleByTag("old") == nil {
		t.Fatal("completed save did not update the rules list")
	}
}

func switchKnobSide(tt *ui.Tester, sw ui.Rect) string {
	im := tt.Image()
	sample := func(x, y float32) int {
		r, g, b, _ := im.At(int(x), int(y)).RGBA()
		return int((r >> 8) + (g >> 8) + (b >> 8))
	}
	if sample(sw.X+5, sw.Y+sw.H/2) > sample(sw.X+sw.W-5, sw.Y+sw.H/2) {
		return "left"
	}
	return "right"
}

func TestRuleDetailsSwitchRevertsAfterRefusedToggle(t *testing.T) {
	f := ukServers()
	f.failEnable = errFake
	a := newTestApp(f)
	a.openRule(a.ruleByTag("r1"))
	release := held(a)
	tt := tester(a)
	tt.Resize(float32(panelWidth), 600)
	tt.Frame()
	tt.Frame()
	sw, ok := tt.Find("Enable rule")
	if !ok {
		t.Fatalf("switch not found: %v", tt.Texts())
	}
	if got := switchKnobSide(tt, sw); got != "right" {
		t.Fatalf("initial knob side = %s, want right", got)
	}
	if err := tt.Click("Enable rule"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if got := switchKnobSide(tt, sw); got != "left" {
		t.Fatalf("optimistic knob side = %s, want left", got)
	}
	release()
	tt.Frame()
	tt.Frame()
	if got := switchKnobSide(tt, sw); got != "right" {
		t.Fatalf("knob side after refused toggle = %s, want right", got)
	}
	if r := a.ruleByTag("r1"); r == nil || r.Disabled {
		t.Fatalf("daemon rule changed despite failure: %+v", r)
	}
}

func TestRenameUpdatesDetailsReview(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	old := &pb.RoutingRule{RuleTag: "old", RuleJson: `{"domain":["domain:old.test"]}`, Target: "direct"}
	a.rules.rules = append(a.rules.rules, old)
	a.refreshUI()
	a.openRule(old)
	a.editRule(old)
	a.rulePage.name = "renamed"
	a.rulePage.values["domain"] = "domain:new.test"
	a.refreshUI()
	a.saveRule()
	if a.path != ruleDetailsPath {
		t.Fatalf("save failed: path=%s err=%s", a.path, a.rulePage.err)
	}
	a.refreshUI()
	if a.ruleReview.original != "renamed" || a.ruleReview.values["domain"] != "domain:new.test" {
		t.Fatalf("details review stayed stale: original=%q domain=%q", a.ruleReview.original, a.ruleReview.values["domain"])
	}
	if a.rulePage.original != "renamed" || a.rulePage.values["domain"] != "domain:new.test" {
		t.Fatalf("details page stayed stale: original=%q domain=%q", a.rulePage.original, a.rulePage.values["domain"])
	}
	tt := tester(a)
	tt.Resize(float32(panelWidth), 600)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("new.test") || tt.HasText("old.test") {
		t.Fatalf("details shows stale conditions: %v", tt.Texts())
	}
}

func TestRuleMetaRefreshesForTargetChange(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	if m := a.metaFor(a.ruleByTag("r1")); !strings.Contains(m.search, "proxy") {
		t.Fatalf("initial meta missing target: %q", m.search)
	}
	f.rules[0].Target = "direct"
	a.refreshLists()
	m := a.metaFor(a.ruleByTag("r1"))
	if !strings.Contains(m.search, "direct") || strings.Contains(m.search, "proxy") {
		t.Fatalf("meta search stale after target change: %q", m.search)
	}

	r := &pb.RoutingRule{RuleTag: "target-test", RuleJson: `{"domain":["domain:a.test"]}`, Target: "proxy"}
	a.rules.rules = append(a.rules.rules, r)
	a.indexRules()
	a.metaFor(r)
	r.Target = "block"
	a.indexRules()
	m = a.metaFor(r)
	if !strings.Contains(m.search, "block") || strings.Contains(m.search, "proxy") {
		t.Fatalf("indexed meta search stale after target change: %q", m.search)
	}
}

func TestRuleEditorDisablesFieldsDuringSave(t *testing.T) {
	cases := []struct {
		name, field string
		prepare     func(a *app)
		read        func(a *app) string
	}{
		{"name", "Rule name", func(*app) {}, func(a *app) string { return a.rulePage.name }},
		{"port", "Ports or ranges", func(a *app) {
			a.rulePage.expanded = "port"
		}, func(a *app) string { return a.rulePage.values["port"] }},
		{"domain", "Domain or pattern", func(a *app) {
			a.rulePage.expanded = "domain"
			a.rulePage.domainMode = 1
			a.rulePage.values["domain"] = "domain:old.test"
		}, func(a *app) string { return a.rulePage.values["domain"] }},
		{"ip", "IP addresses or ranges", func(a *app) {
			a.rulePage.expanded = "ip"
			a.rulePage.ipMode = 1
			a.rulePage.values["ip"] = "1.1.1.1"
		}, func(a *app) string { return a.rulePage.values["ip"] }},
		{"process", "Application paths", func(a *app) {
			a.rulePage.expanded = "process"
			a.ruleApps.tab = ruleAppsManual
			a.rulePage.values["process"] = "/Applications/Browser.app/"
		}, func(a *app) string { return a.rulePage.values["process"] }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &ruleEditorDaemon{fakeDaemon: ukServers()}
			a := newTestApp(f.fakeDaemon)
			a.d = f
			a.newRule()
			a.rulePage.name = "old"
			a.rulePage.values["port"] = "443"
			tc.prepare(a)
			a.refreshUI()
			tt := tester(a)
			tt.Resize(float32(panelWidth), 620)
			tt.Frame()
			tt.Frame()
			var pending []func()
			a.async = func(fn func()) { pending = append(pending, fn) }
			a.refreshUI()
			if err := tt.Click("Save rule changes"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if !a.rulePage.busy || len(pending) == 0 {
				t.Fatalf("save did not start: busy=%v pending=%d", a.rulePage.busy, len(pending))
			}
			before := tc.read(a)
			_ = tt.Click(tc.field)
			tt.Type(" changed")
			tt.Frame()
			if got := tc.read(a); got != before {
				t.Fatalf("%s changed during save: got %q, want %q", tc.name, got, before)
			}
		})
	}
}

func TestSubscriptionEditDisablesFieldsDuringSave(t *testing.T) {
	f := &featureDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.openSubscription("s1")
	a.openSubscriptionEdit()
	st := &a.subscriptionPage
	st.name, st.url, st.interval = "Old", "https://example.com/sub", "60"
	a.refreshUI()
	tt := tester(a)
	tt.Resize(float32(panelWidth), 500)
	tt.Frame()
	tt.Frame()
	var pending []func()
	a.async = func(fn func()) { pending = append(pending, fn) }
	a.refreshUI()
	if err := tt.Click("Save changes"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !st.busy || len(pending) == 0 {
		t.Fatalf("save did not start: busy=%v pending=%d", st.busy, len(pending))
	}
	for _, field := range []string{"Name", "URL", "Interval (minutes; 0 = automatic)"} {
		_ = tt.Click(field)
		tt.Type("zzz")
		tt.Frame()
	}
	if st.name != "Old" || st.url != "https://example.com/sub" || st.interval != "60" {
		t.Fatalf("subscription fields changed during save: %+v", st)
	}
	pending[0]()
	if f.edited == nil || f.edited.GetName() != "Old" || f.edited.GetUrl() != "https://example.com/sub" || f.edited.GetCustomUpdateIntervalMinutes() != 60 {
		t.Fatalf("request was not the pre-typing snapshot: %+v", f.edited)
	}
}

func TestNetworkTCPAndUDPDisplaysAny(t *testing.T) {
	for _, raw := range []string{`{"network":["tcp","udp"]}`, `{"network":"tcp,udp"}`} {
		st := decodeRule(&pb.RoutingRule{RuleJson: raw})
		if got := st.conditionSummary("network"); got != "Any" {
			t.Fatalf("%s summary = %q, want Any", raw, got)
		}
	}
	one := decodeRule(&pb.RoutingRule{RuleJson: `{"network":"tcp"}`})
	if got := one.conditionSummary("network"); got != "tcp" {
		t.Fatalf("single network summary = %q, want tcp", got)
	}
}

func TestRejectedAppPathSelectionUnchecksRow(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	a.ruleApps.all[0].Path += "\n"
	a.refreshUI()
	a.filterRuleApps()
	tt := tester(a)
	tt.Resize(float32(panelWidth), 620)
	tt.Frame()
	tt.Frame()
	if tt.Checked("Select Browser") {
		t.Fatal("row started checked")
	}
	if err := tt.Click("Select Browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.Checked("Select Browser") {
		t.Fatal("row stayed checked after rejecting the path")
	}
	if len(a.ruleApps.selected) != 0 || a.rulePage.values["process"] != "" || a.ruleApps.err == "" {
		t.Fatalf("invalid path changed state: selected=%v process=%q err=%q", a.ruleApps.selected, a.rulePage.values["process"], a.ruleApps.err)
	}
}

func TestResetToAnyClearsEntryDraft(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	a.rulePage.expanded = "domain"
	a.rulePage.domainMode = 1
	a.rulePage.values["domain"] = "domain:old.test"
	a.rulePage.entry = "typed.example"
	a.refreshUI()
	a.resetRuleCondition("domain")
	if a.rulePage.values["domain"] != "" || a.rulePage.entry != "" {
		t.Fatalf("reset kept draft: domain=%q entry=%q", a.rulePage.values["domain"], a.rulePage.entry)
	}
}

func TestRuleEditorsResetDestinationSearch(t *testing.T) {
	a := newTestApp(ukServers())
	a.ruleDestinationQuery = "deutschland"
	a.newRule()
	if a.ruleDestinationQuery != "" {
		t.Fatalf("new rule kept destination search %q", a.ruleDestinationQuery)
	}
	a.ruleDestinationQuery = "england"
	a.editRule(a.ruleByTag("r1"))
	if a.ruleDestinationQuery != "" {
		t.Fatalf("edit rule kept destination search %q", a.ruleDestinationQuery)
	}
}

func TestUKFlagUsesBundledGBDrawing(t *testing.T) {
	const ukEmoji = "\U0001F1FA\U0001F1F0"
	for _, flag := range []string{ukEmoji, "UK", "uk"} {
		if got := flagCode(flag); got != "GB" {
			t.Errorf("flagCode(%q) = %q, want GB", flag, got)
		}
	}
	if got := flagFor("uk"); got != "🇬🇧" {
		t.Errorf("flagFor(uk) = %q, want GB emoji", got)
	}
	if flagDrawing(flagCode(ukEmoji)) == nil || flagDrawing("UK") == nil || flagData("uk") == "" {
		t.Fatal("UK flag did not resolve to the bundled GB drawing")
	}
	if title, flag, _, ok := humanizeGeosite("geosite:uk"); !ok || title != "United Kingdom Websites" || flagCode(flag) != "GB" {
		t.Fatalf("geosite:uk = %q %q %v", title, flag, ok)
	}
	if title, flag, _, ok := humanizeGeoIP("geoip:uk"); !ok || title != "United Kingdom" || flagCode(flag) != "GB" {
		t.Fatalf("geoip:uk = %q %q %v", title, flag, ok)
	}
}

func TestSelectingServerFromDetailsKeepsRulesSection(t *testing.T) {
	a := newTestApp(ukServers())
	var s server
	for _, candidate := range a.subscriptions.servers {
		if candidate.key == (serverKey{"s1", "c2"}) {
			s = candidate
			break
		}
	}
	if s.cfg == nil {
		t.Fatal("missing test server")
	}
	a.open = sectionRules
	a.ruleQuery = "keep"
	a.openSubscription("s1")
	a.selectServer(s)
	if a.open != sectionRules || a.ruleQuery != "keep" {
		t.Fatalf("selecting from details closed or cleared rules: open=%v query=%q", a.open, a.ruleQuery)
	}
	a.open = sectionServers
	a.query = "keep-server"
	a.selectServer(s)
	if a.open != sectionNone || a.query != "" {
		t.Fatalf("selecting from the server picker did not close it: open=%v query=%q", a.open, a.query)
	}
}

func TestSubscriptionRemovalBlocksBackAndStaleCompletionDoesNotPop(t *testing.T) {
	f := &featureDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.openPage(subscriptionsPath)
	a.openSubscription("s1")
	var pending []func()
	a.async = func(fn func()) { pending = append(pending, fn) }
	a.refreshUI()
	a.subscriptionAction("remove", nil)
	if !a.subscriptionPage.busy || len(pending) == 0 {
		t.Fatalf("remove did not start: busy=%v pending=%d", a.subscriptionPage.busy, len(pending))
	}
	a.goBack()
	if a.path != subscriptionDetailsPath {
		t.Fatalf("Back left details during removal: path=%s", a.path)
	}
	a.resetForOpen()
	a.newRule()
	a.rulePage.name = "fresh"
	a.rulePage.values["port"] = "443"
	a.refreshUI()
	pending[0]()
	if a.path != ruleEditPath || a.rulePage.name != "fresh" || a.rulePage.values["port"] != "443" {
		t.Fatalf("stale removal completion popped the new draft: path=%s name=%q", a.path, a.rulePage.name)
	}
}

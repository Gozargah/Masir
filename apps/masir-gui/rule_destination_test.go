package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestRuleTargetOpensFullyInViewAndLeavesManualScrollingAlone(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	a.newRule()
	tt := tester(a)
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Advance(80 * time.Millisecond)
	tt.Frame()
	if a.rulePage.formScroll.MaxY() <= 0 || abs32(a.rulePage.formScroll.Y()-a.rulePage.formScroll.MaxY()) > 0.5 {
		t.Fatalf("scroll did not follow opening immediately: y=%v max=%v", a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}
	tt.Advance(620 * time.Millisecond)
	tt.Frame()
	body, ok := tt.Find("Destination options")
	if !ok {
		t.Fatal("missing target body")
	}
	viewport, _ := tt.Find("Rule form")
	if body.Y < viewport.Y-1 || body.Y+body.H > viewport.Y+viewport.H+1 {
		t.Fatalf("target body needs manual scrolling: body=%+v viewport=%+v", body, viewport)
	}
	if a.rulePage.reveal {
		t.Fatal("target reveal never settled")
	}
	tt.Scroll(ui.Point{X: 285, Y: viewport.Y + 10}, 0, -1000)
	tt.Advance(500 * time.Millisecond)
	later, _ := tt.Find("Destination options")
	if later.Y <= body.Y+1 {
		t.Fatal("auto reveal prevented scrolling away")
	}
}
func TestRuleTargetUsesGroupedServerRowsWithoutChangingActiveServer(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.newRule()
	before, _ := a.activeKey()
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	s := a.subscriptions.servers[1]
	if _, ok := tt.Find("Target server group " + s.subName); !ok {
		t.Fatal("subscription hierarchy missing")
	}
	if err := tt.Click("Pin " + s.subName + " " + s.cfg.Name); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.rulePage.target != "config:"+s.key.sub+"/"+s.key.cfg {
		t.Fatal("server was not pinned to rule")
	}
	flag, name := a.pinnedServer(s.key.sub + "/" + s.key.cfg)
	if texts := strings.Join(tt.Texts(), " "); !strings.Contains(texts, "Choose destination Target "+flag+" "+ltr(name)) && !strings.Contains(texts, "Choose destination Target "+ltr(name)) {
		t.Fatalf("the target badge doesn't name the pinned server: %q", texts)
	}
	after, _ := a.activeKey()
	if after != before {
		t.Fatal("pinning changed global active server")
	}
	if err := tt.Click("Search servers…"); err != nil {
		t.Fatal(err)
	}
	tt.Type("nothing-matches")
	tt.Frame()
	tt.Frame()
	if !tt.HasText("No matching servers.") {
		t.Fatal("search empty state missing")
	}
	if a.rulePage.target != "config:"+s.key.sub+"/"+s.key.cfg {
		t.Fatal("search lost selected target")
	}
}

func TestPinnedRuleSavesWhatHappensWhenItsServerIsGone(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.newRule()
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	a.rulePage.name = "work"
	a.rulePage.values["port"] = "443"
	a.rulePage.expanded = "destination"
	a.refreshUI()
	tt.Frame()
	tt.Frame()
	const toggle = "Block when the server is gone"
	if _, ok := tt.Find(toggle); ok {
		t.Fatal("the choice is offered for a rule that isn't pinned")
	}
	s := a.subscriptions.servers[0]
	a.rulePage.target = "config:" + s.key.sub + "/" + s.key.cfg
	a.refreshUI()
	tt.Frame()
	tt.Frame()
	if a.rulePage.missing != pb.MissingServer_MISSING_SERVER_BLOCK {
		t.Fatal("a new pinned rule should block by default")
	}
	if err := tt.Click(toggle); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	a.saveRule()
	if f.add == nil || f.add.WhenMissing != pb.MissingServer_MISSING_SERVER_USE_SELECTED {
		t.Fatalf("saved %v", f.add)
	}
}

func TestRuleWithAGoneServerWarns(t *testing.T) {
	r := &pb.RoutingRule{RuleTag: "bank", RuleJson: `{"domain":["domain:bank.example"]}`, Target: "config:gone/x", TargetName: "Berlin", FellBack: true, ResolvedOutboundTag: "block", WhenMissing: pb.MissingServer_MISSING_SERVER_BLOCK}
	f := ukServers()
	f.rules = []*pb.RoutingRule{r}
	a := newTestApp(f)
	a.openRule(r)
	tt := tester(a)
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Blocked") || !tt.HasText(missingServerText(r)) {
		t.Fatalf("no warning in %q", tt.Texts())
	}
	if _, name := a.pinnedServer("gone/x"); name != "Berlin" {
		t.Fatalf("a gone server is called %q", name)
	}
	r.Disabled = true
	if missingServerText(r) != "" {
		t.Fatal("a rule that is off has nothing to warn about")
	}
}

func TestTargetListEdgeDoesNotScrollTheRuleForm(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	tt := tester(a)
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	list, ok := tt.Find("Target servers")
	if !ok {
		t.Fatal("missing server list")
	}
	before := a.rulePage.formScroll.Y()
	if before <= 0 {
		t.Fatal("outer pane did not scroll down for target")
	}
	tt.Scroll(ui.Point{X: list.X + list.W/2, Y: list.Y + list.H/2}, 0, -100)
	tt.Frame()
	if a.rulePage.formScroll.Y() != before {
		t.Fatalf("list edge moved rule form: %v -> %v", before, a.rulePage.formScroll.Y())
	}
}

func TestRuleTargetGroupCollapseAndLatencyActions(t *testing.T) {
	f := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: ukServers()}}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.rulePage.target = "config:s1/c1"
	a.refreshUI()
	tt := newTestUI(func() { a.ruleDestinationServers(paletteFor()) }, panelWidth, 200)
	if err := tt.Click(ltr("MARZBAN")); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.isGroupCollapsed("s1") || tt.HasText(ltr("England")) {
		t.Fatal("clicking the subscription name did not hide its configs")
	}
	if err := tt.Click("Expand marzban"); err != nil {
		t.Fatal(err)
	}
	a.ruleDestinationQuery = "deutschland"
	a.refreshUI()
	tt.Frame()
	if err := tt.Click("Collapse marzban"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(ltr("Deutschland")) || a.isGroupCollapsed("s1") {
		t.Fatal("collapse during search should hide the matches for that search")
	}
	if err := tt.Click("Test all marzban configs"); err != nil {
		t.Fatal(err)
	}
	if len(f.requests) != 1 || f.requests[0].SubscriptionId != "s1" || len(f.requests[0].ConfigIds) != 2 {
		t.Fatalf("group test should include filtered-out configs: %v", f.requests)
	}
	if err := tt.Click("Expand marzban"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Test latency"); err != nil {
		t.Fatal(err)
	}
	if len(f.requests) != 2 || len(f.requests[1].ConfigIds) != 1 || f.requests[1].ConfigIds[0] != "c2" {
		t.Fatalf("badge should retest only its config: %v", f.requests)
	}
	if a.rulePage.target != "config:s1/c1" {
		t.Fatal("testing latency changed the rule target")
	}
}

func TestRuleTargetServerListVisibilityToggleAndHeight(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(40)...)
	a := newTestApp(f)
	a.newRule()
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()

	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()

	list, ok := tt.Find("Target servers")
	if !ok {
		t.Fatal("missing target server list when Proxy is selected")
	}
	if abs32(list.H-maxMainListHeight) > 0.5 {
		t.Fatalf("target server list height = %v, want %v", list.H, maxMainListHeight)
	}
	if _, ok := tt.Find("Search servers…"); !ok {
		t.Fatal("missing server search when Proxy is selected")
	}

	// Clicking a server pins it while keeping Proxy and the list visible; clicking again unpins back to Proxy.
	s := a.subscriptions.servers[1]
	if err := tt.Click("Pin " + s.subName + " " + s.cfg.Name); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if want := "config:" + s.key.sub + "/" + s.key.cfg; a.rulePage.target != want {
		t.Fatalf("target = %q, want %q", a.rulePage.target, want)
	}
	if _, ok := tt.Find("Target servers"); !ok {
		t.Fatal("server list disappeared after pinning a server")
	}
	if err := tt.Click("Unpin " + s.subName + " " + s.cfg.Name); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.rulePage.target != "proxy" {
		t.Fatalf("clicking pinned server did not toggle back to proxy: got %q", a.rulePage.target)
	}

	// Clicking the Proxy segment while pinned also returns to Proxy.
	if err := tt.Click("Pin " + s.subName + " " + s.cfg.Name); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Use Proxy for rule"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.rulePage.target != "proxy" {
		t.Fatalf("clicking Proxy segment while pinned did not reset to proxy: got %q", a.rulePage.target)
	}

	// Selecting Direct or Block hides the server list and search input.
	for _, kind := range []string{"Direct", "Block"} {
		if err := tt.Click(kind); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		tt.Frame()
		if _, ok := tt.Find("Target servers"); ok {
			t.Fatalf("%s left server list visible", kind)
		}
		if _, ok := tt.Find("Search servers…"); ok {
			t.Fatalf("%s left server search visible", kind)
		}
	}

	// Returning to Proxy shows the list and search input again.
	if err := tt.Click("Use Proxy for rule"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Target servers"); !ok {
		t.Fatal("switching back to Proxy did not restore server list")
	}
	if _, ok := tt.Find("Search servers…"); !ok {
		t.Fatal("switching back to Proxy did not restore server search")
	}
}

func TestRuleAccordionsScrollFullHeaderAndContentIntoView(t *testing.T) {
	f := &geoPickerDaemon{fakeDaemon: ukServers()}
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(40)...)
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.motion.instant = false
	a.refreshUI()
	var tt *ui.Tester
	var pendingHeight float32
	a.onHeight = func(h float32) {
		pendingHeight = h
	}
	a.refreshUI()
	syncHeight := func() {
		for pendingHeight > 0 {
			h := pendingHeight
			pendingHeight = 0
			tt.Resize(float32(panelWidth), float32(int(h)))
			tt.Frame()
		}
	}
	a.newRule()
	tt = tester(a)
	tt.Advance(500 * time.Millisecond)
	syncHeight()

	// Opening IP ranges centers both its header and bottom status row in the scroll view.
	if err := tt.Click("IP addresses and ranges"); err != nil {
		t.Fatal(err)
	}
	for range 45 {
		tt.Frame()
		syncHeight()
	}
	viewport, _ := tt.Find("Rule form")
	ipHeader, ok := tt.Find("IP addresses and ranges")
	ipStatus, sok := tt.Find("IP selection status")
	if !ok || !sok {
		t.Fatalf("missing ip accordion bounds: header=%v status=%v", ok, sok)
	}
	if ipHeader.Y < viewport.Y-1 || ipStatus.Y+ipStatus.H > viewport.Y+viewport.H+1 {
		t.Fatalf("ip accordion not fully in view: header=%+v status=%+v viewport=%+v", ipHeader, ipStatus, viewport)
	}
	topGap := ipHeader.Y - viewport.Y
	bottomGap := (viewport.Y + viewport.H) - (ipStatus.Y + ipStatus.H)
	if abs32(topGap-bottomGap) > 2 {
		t.Fatalf("ip accordion not centered in scroll view: topGap=%v bottomGap=%v", topGap, bottomGap)
	}

	// Opening Target with 40 servers from dynamic height (and while another accordion closes) settles with both its header and bottom card edge inside the scroll view.
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: 100}, 0, 300)
	tt.Frame()
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	for range 45 {
		tt.Frame()
		syncHeight()
	}
	viewport, _ = tt.Find("Rule form")
	targetCard, ok := tt.Find("Rule destination")
	if !ok {
		t.Fatal("missing target card")
	}
	if targetCard.Y < viewport.Y-1 || targetCard.Y+targetCard.H > viewport.Y+viewport.H+1 {
		t.Fatalf("target card clipped: card=%+v viewport=%+v (scroll y=%v max=%v)", targetCard, viewport, a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}
	if abs32(a.rulePage.formScroll.Y()-a.rulePage.formScroll.MaxY()) > 0.5 {
		t.Fatalf("target did not scroll to bottom including margin: y=%v max=%v", a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}

	// Also opening Target directly from the collapsed form grows the window and reveals the entire Target card.
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	for range 45 {
		tt.Frame()
		syncHeight()
	}
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	for range 45 {
		tt.Frame()
		syncHeight()
	}
	viewport, _ = tt.Find("Rule form")
	targetCard, ok = tt.Find("Rule destination")
	if !ok {
		t.Fatal("missing target card after reopening from collapsed")
	}
	if targetCard.Y < viewport.Y-1 || targetCard.Y+targetCard.H > viewport.Y+viewport.H+1 {
		t.Fatalf("reopened target card clipped: card=%+v viewport=%+v (scroll y=%v max=%v)", targetCard, viewport, a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}
	if abs32(a.rulePage.formScroll.Y()-a.rulePage.formScroll.MaxY()) > 0.5 {
		t.Fatalf("reopened target did not scroll to bottom including margin: y=%v max=%v", a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}
}

func TestOpeningDirectTargetDoesNotScrollAndBounce(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	a.refreshUI()
	var tt *ui.Tester
	var pendingHeight float32
	a.onHeight = func(h float32) {
		pendingHeight = h
	}
	a.refreshUI()
	syncHeight := func() {
		for pendingHeight > 0 {
			h := pendingHeight
			pendingHeight = 0
			tt.Resize(float32(panelWidth), float32(int(h)))
			tt.Frame()
		}
	}
	a.newRule()
	a.rulePage.target = "direct"
	a.refreshUI()
	tt = tester(a)
	tt.Advance(500 * time.Millisecond)
	syncHeight()

	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	for range 45 {
		tt.Advance(16 * time.Millisecond)
		if a.rulePage.formScroll.Y() != 0 {
			t.Fatalf("opening Direct scrolled during height growth: y=%v max=%v", a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
		}
		syncHeight()
		if a.rulePage.formScroll.Y() != 0 {
			t.Fatalf("opening Direct scrolled after resize: y=%v max=%v", a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
		}
	}
	if a.rulePage.formScroll.MaxY() != 0 {
		t.Fatalf("expanded Direct form should fit without scroll: max=%v", a.rulePage.formScroll.MaxY())
	}
}

func TestWebsitesAccordionOpensAndScrollsInParallel(t *testing.T) {
	f := &geoPickerDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.motion.instant = false
	a.refreshUI()
	var tt *ui.Tester
	var pendingHeight float32
	a.onHeight = func(h float32) {
		pendingHeight = h
	}
	a.refreshUI()
	syncHeight := func() {
		for pendingHeight > 0 {
			h := pendingHeight
			pendingHeight = 0
			tt.Resize(float32(panelWidth), float32(int(h)))
			tt.Frame()
		}
	}
	a.newRule()
	tt = tester(a)
	tt.Advance(500 * time.Millisecond)
	syncHeight()

	if err := tt.Click("Websites and domains"); err != nil {
		t.Fatal(err)
	}
	var scrolledWhileOpening bool
	var midPanelH float32
	for i := range 20 {
		tt.Frame()
		syncHeight()
		if i == 6 {
			// Halfway through the 200ms accordion animation, scroll should already be gliding in parallel.
			if _, ok := tt.Find("Websites and domains options"); !ok {
				t.Fatal("missing Websites options during expansion")
			}
			section, ok := tt.Find("Websites and domains section")
			if !ok {
				t.Fatal("missing Websites clipping section during expansion")
			}
			midPanelH = section.H
			scrolledWhileOpening = a.rulePage.formScroll.Y() > 10
		}
	}
	settledPanel, ok := tt.Find("Websites and domains section")
	if !ok || midPanelH <= 40 || midPanelH >= settledPanel.H || !scrolledWhileOpening {
		t.Fatalf("expected scroll while Websites was still expanding: midH=%v settled=%+v scrolled=%v", midPanelH, settledPanel, scrolledWhileOpening)
	}

	viewport, _ := tt.Find("Rule form")
	webHeader, ok := tt.Find("Websites and domains")
	webStatus, sok := tt.Find("Website selection status")
	if !ok || !sok {
		t.Fatalf("missing websites accordion bounds: header=%v status=%v", ok, sok)
	}
	if webHeader.Y < viewport.Y-1 || webStatus.Y+webStatus.H > viewport.Y+viewport.H+1 {
		t.Fatalf("websites accordion not fully in view: header=%+v status=%+v viewport=%+v", webHeader, webStatus, viewport)
	}
	topGap := webHeader.Y - viewport.Y
	bottomGap := (viewport.Y + viewport.H) - (webStatus.Y + webStatus.H)
	if abs32(topGap-bottomGap) > 2 {
		t.Fatalf("websites accordion not centered in scroll view: topGap=%v bottomGap=%v", topGap, bottomGap)
	}

	// Switching from IP ranges (below) back to Websites while IP is closing also scrolls in parallel to re-center Websites.
	if b, ok := tt.Find("IP addresses and ranges"); ok {
		dy := b.Y - (viewport.Y + viewport.H/2)
		if dy > 0 {
			tt.Scroll(ui.Point{X: viewport.X + 10, Y: viewport.Y + 20}, 0, dy)
			tt.Advance(300 * time.Millisecond)
		}
	}
	if err := tt.Click("IP addresses and ranges"); err != nil {
		t.Fatal(err)
	}
	for range 25 {
		tt.Frame()
		syncHeight()
	}
	beforeSwitchY := a.rulePage.formScroll.Y()
	if b, ok := tt.Find("Websites and domains"); ok {
		if v, ok := tt.Find("Rule form"); ok {
			dy := b.Y - (v.Y + v.H/2)
			if abs32(dy) > 4 {
				tt.Scroll(ui.Point{X: v.X + 10, Y: v.Y + 20}, 0, dy)
				tt.Advance(300 * time.Millisecond)
			}
		}
	}
	if err := tt.Click("Websites and domains"); err != nil {
		t.Fatal(err)
	}
	var movedMidSwitch bool
	for i := range 20 {
		tt.Frame()
		syncHeight()
		if i == 6 {
			if delta := beforeSwitchY - a.rulePage.formScroll.Y(); delta > 10 && a.rulePage.formScroll.Y() > 30 {
				movedMidSwitch = true
			}
		}
	}
	if !movedMidSwitch {
		t.Fatalf("expected parallel scroll when switching IP -> Websites: start=%v end=%v", beforeSwitchY, a.rulePage.formScroll.Y())
	}
	viewport, _ = tt.Find("Rule form")
	webHeader, _ = tt.Find("Websites and domains")
	webStatus, _ = tt.Find("Website selection status")
	topGap = webHeader.Y - viewport.Y
	bottomGap = (viewport.Y + viewport.H) - (webStatus.Y + webStatus.H)
	if abs32(topGap-bottomGap) > 2 {
		t.Fatalf("websites accordion not centered after switch: topGap=%v bottomGap=%v", topGap, bottomGap)
	}
}

func TestSwitchingDirectOrBlockToProxyScrollsFullTargetIntoView(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(40)...)
	a := newTestApp(f)
	a.motion.instant = false
	a.refreshUI()
	var tt *ui.Tester
	var pendingHeight float32
	a.onHeight = func(h float32) {
		pendingHeight = h
	}
	a.refreshUI()
	syncHeight := func() {
		for pendingHeight > 0 {
			h := pendingHeight
			pendingHeight = 0
			tt.Resize(float32(panelWidth), float32(int(h)))
			tt.Frame()
		}
	}
	a.newRule()
	a.rulePage.target = "direct"
	a.refreshUI()
	a.rulePage.expanded = "destination"
	a.refreshUI()
	tt = tester(a)
	tt.Advance(500 * time.Millisecond)
	syncHeight()

	// Scroll to the end when expanded, then switch Direct -> Proxy.
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: 100}, 0, 500)
	tt.Frame()
	if err := tt.Click("Use Proxy for rule"); err != nil {
		t.Fatal(err)
	}
	for range 45 {
		tt.Frame()
		syncHeight()
	}
	viewport, _ := tt.Find("Rule form")
	targetCard, ok := tt.Find("Rule destination")
	if !ok {
		t.Fatal("missing target card after Direct -> Proxy")
	}
	if targetCard.Y < viewport.Y-1 || targetCard.Y+targetCard.H > viewport.Y+viewport.H+1 {
		t.Fatalf("target card clipped after Direct -> Proxy: card=%+v viewport=%+v (y=%v max=%v)", targetCard, viewport, a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}
	if abs32(a.rulePage.formScroll.Y()-a.rulePage.formScroll.MaxY()) > 0.5 {
		t.Fatalf("Direct -> Proxy did not scroll to bottom: y=%v max=%v", a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}

	// Repeat from Block at the end of a pre-scrollable form (+ more conditions).
	if err := tt.Click("Block"); err != nil {
		t.Fatal(err)
	}
	for range 45 {
		tt.Frame()
		syncHeight()
	}
	if err := tt.Click("+ more conditions"); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		tt.Frame()
		syncHeight()
	}
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: 100}, 0, 500)
	tt.Frame()
	if a.rulePage.formScroll.MaxY() <= 0 || abs32(a.rulePage.formScroll.Y()-a.rulePage.formScroll.MaxY()) > 0.5 {
		t.Fatalf("failed to scroll to end on Block: y=%v max=%v", a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}
	if err := tt.Click("Use Proxy for rule"); err != nil {
		t.Fatal(err)
	}
	for range 45 {
		tt.Frame()
		syncHeight()
	}
	viewport, _ = tt.Find("Rule form")
	targetCard, ok = tt.Find("Rule destination")
	if !ok {
		t.Fatal("missing target card after Block -> Proxy")
	}
	if targetCard.Y < viewport.Y-1 || targetCard.Y+targetCard.H > viewport.Y+viewport.H+1 {
		t.Fatalf("target card clipped after Block -> Proxy: card=%+v viewport=%+v (y=%v max=%v)", targetCard, viewport, a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}
	if abs32(a.rulePage.formScroll.Y()-a.rulePage.formScroll.MaxY()) > 0.5 {
		t.Fatalf("Block -> Proxy did not scroll to bottom: y=%v max=%v", a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY())
	}
}

func TestRuleRevealYieldsToSmallManualScrolls(t *testing.T) {
	for _, beforeWrite := range []bool{true, false} {
		name := "during-reveal"
		if beforeWrite {
			name = "before-first-write"
		}
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			a.newRule()
			a.motion.instant = false
			a.refreshUI()
			tt := tester(a)
			tt.Resize(float32(panelWidth), float32(620))
			tt.Advance(500 * time.Millisecond)
			tt.Frame()
			tt.Frame()
			if err := tt.Click("Choose destination"); err != nil {
				t.Fatal(err)
			}
			if beforeWrite {
				// A tab/target change can request another reveal before the
				// frame which would first apply its scroll offset.
				a.rulePage.triggerReveal()
			} else {
				tt.Advance(80 * time.Millisecond)
				tt.Frame()
			}
			if !a.rulePage.reveal {
				t.Fatal("reveal was not active before manual input")
			}
			if a.rulePage.revealApplied == beforeWrite {
				t.Fatalf("wrong reveal phase: applied=%v beforeWrite=%v", a.rulePage.revealApplied, beforeWrite)
			}
			viewport, ok := tt.Find("Rule form")
			if !ok {
				t.Fatal("missing rule form")
			}
			// Form padding lies outside the nested list. Even a fraction of
			// a DIP is an intentional gesture, including at a scroll edge.
			tt.Scroll(ui.Point{X: viewport.X + .5, Y: viewport.Y + 10}, 0, 0.25)
			if a.rulePage.reveal {
				t.Fatal("small manual scroll did not cancel automatic reveal")
			}
		})
	}
}

func TestRuleRevealSettlesAtCommittedScrollLimit(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	// Model a shell which cannot adopt the predicted height: the committed
	// viewport is taller, so it has a smaller scroll range than predicted.
	a.onHeight = func(float32) {}
	a.refreshUI()
	tt := tester(a)
	tt.Resize(float32(panelWidth), float32(900))
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		tt.Advance(20 * time.Millisecond)
	}
	if a.rulePage.formScroll.MaxY() != 0 {
		t.Fatalf("expected the committed viewport to fit the form: %+v", a.rulePage.formScroll)
	}
	if a.rulePage.reveal {
		t.Fatal("reveal kept requesting frames beyond the committed scroll limit")
	}
}

func TestRuleRevealLeavesWheelGlideRunning(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	a.motion.instant = false
	a.refreshUI()
	tt := tester(a)
	tt.Resize(float32(panelWidth), float32(620))
	tt.Advance(500 * time.Millisecond)
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(80 * time.Millisecond)
	if !a.rulePage.reveal || a.rulePage.formScroll.MaxY() <= 1 {
		t.Fatal("expected active reveal with room to scroll")
	}
	viewport, ok := tt.Find("Rule form")
	if !ok {
		t.Fatal("missing form")
	}
	before := a.rulePage.formScroll.Y()
	tt.Wheel(ui.Point{X: viewport.X + .5, Y: viewport.Y + 10}, 0, -0.75, false, 0)
	if a.rulePage.reveal {
		t.Fatal("wheel input did not cancel reveal")
	}
	tt.Advance(40 * time.Millisecond)
	mid := a.rulePage.formScroll.Y()
	tt.Advance(120 * time.Millisecond)
	end := a.rulePage.formScroll.Y()
	if mid >= before || mid <= end || abs32(end-before+0.75) > 0.05 {
		t.Fatalf("wheel glide was interrupted: before=%v mid=%v end=%v", before, mid, end)
	}
}

func TestRuleRevealYieldsToScrollbarDrag(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	a.motion.instant = false
	a.refreshUI()
	tt := tester(a)
	tt.Resize(float32(panelWidth), float32(620))
	tt.Advance(500 * time.Millisecond)
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(80 * time.Millisecond)
	viewport, ok := tt.Find("Rule form")
	if !ok || !a.rulePage.reveal || a.rulePage.formScroll.MaxY() <= 1 {
		t.Fatal("expected active reveal with a scrollable form")
	}
	// The short form's thumb covers the middle of the right-hand track.
	// Hover first so MyGo paints the overlay scrollbar before pressing it.
	x, y := viewport.X+viewport.W-5, viewport.Y+viewport.H/2
	tt.MoveTo(ui.Point{X: x, Y: y})
	tt.Advance(16 * time.Millisecond)
	before := a.rulePage.formScroll.Y()
	tt.Press(ui.Point{X: x, Y: y}, 0)
	if a.rulePage.reveal {
		t.Fatal("pressing the scrollbar did not cancel reveal")
	}
	tt.MoveTo(ui.Point{X: x, Y: y - 12})
	dragged := a.rulePage.formScroll.Y()
	if dragged >= before {
		t.Fatalf("thumb did not drag: before=%v dragged=%v", before, dragged)
	}
	tt.Release(ui.Point{X: x, Y: y - 12})
	tt.Advance(400 * time.Millisecond)
	if abs32(a.rulePage.formScroll.Y()-dragged) > 0.5 {
		t.Fatalf("reveal overwrote the dragged offset: dragged=%v final=%v", dragged, a.rulePage.formScroll.Y())
	}
}

// The target picker's subscription headers are pinned like the application
// picker: the strip starts at the list's top edge and spans it, so no server
// row shows through above the header.
func TestRuleTargetGroupHeadersPinToTheListTop(t *testing.T) {
	f := ukServers()
	for i := 0; i < 20; i++ {
		f.configs["s1"] = append(f.configs["s1"], &pb.SubscriptionConfig{Id: fmt.Sprintf("x%d", i), Name: fmt.Sprintf("Node %02d", i), Protocol: "vless"})
	}
	f.subs[0].ConfigCount = uint32(len(f.configs["s1"]))
	a := newTestApp(f)
	a.newRule()
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	list, ok := tt.Find("Target servers")
	if !ok {
		t.Fatal("missing target servers list")
	}
	tt.Scroll(ui.Point{X: list.X + list.W/2, Y: list.Y + list.H/2}, 0, 120)
	tt.Frame()
	group := a.subscriptions.servers[1].subName
	header, ok := tt.Find("Target server group " + group)
	if !ok {
		t.Fatalf("missing target group %q", group)
	}
	if abs32(header.Y-list.Y) > 0.5 {
		t.Fatalf("group header starts at %.1f, list top is %.1f; the row above shows through", header.Y, list.Y)
	}
	if header.X > list.X+1 || header.X+header.W < list.X+list.W-1 {
		t.Fatalf("group header is %.1f..%.1f, list is %.1f..%.1f", header.X, header.X+header.W, list.X, list.X+list.W)
	}
}

func TestRuleDestinationControlsIgnoredDuringSave(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.newRule()
	a.rulePage.name = "old"
	a.rulePage.values["domain"] = "domain:a.test"
	a.rulePage.expanded = "destination"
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
	if err := tt.Click("Direct"); err == nil {
		// A disabled segment may still be found; it must not change the target.
		tt.Frame()
	}
	if a.rulePage.target != "proxy" {
		t.Fatalf("destination segment changed during save: target=%q", a.rulePage.target)
	}
	s := a.subscriptions.servers[1]
	_ = tt.Click("Pin " + s.subName + " " + s.cfg.Name)
	tt.Frame()
	if a.rulePage.target != "proxy" {
		t.Fatalf("pinned server changed during save: target=%q", a.rulePage.target)
	}
	if err := tt.Click("Pin " + s.subName + " " + s.cfg.Name); err == nil {
		// Rows on stale frames must remain inert as well.
	}
	pending[0]()
	if f.add == nil || f.add.GetTarget() != "proxy" {
		t.Fatalf("save request target = %+v, want proxy snapshot", f.add)
	}
}

func TestRuleMoreConditionsDisabledDuringSave(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.newRule()
	a.rulePage.name = "old"
	a.rulePage.values["domain"] = "domain:a.test"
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
	_ = tt.Click("+ more conditions")
	tt.Frame()
	if a.rulePage.more {
		t.Fatal("+ more conditions toggled during save")
	}
	pending[0]()
}

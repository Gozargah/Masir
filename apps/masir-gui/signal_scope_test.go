package main

import (
	"runtime"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
	"google.golang.org/protobuf/proto"
)

// A traffic sample is shown in the footer and nowhere else. It must repaint
// those labels without rebuilding the rules list or its header.
func TestTrafficSampleDoesNotRebuildTheRulesList(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(50)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Advance(500 * time.Millisecond)
	before := tt.Stats()
	a.down, a.up = 120<<10, 8<<10
	bump(a.uiTraffic)
	tt.Frame()
	after := tt.Stats()
	if made := after.Made - before.Made; made != 0 {
		t.Fatalf("a traffic sample made %d new nodes; it rebuilt more than the footer", made)
	}
	if after.Painted == before.Painted {
		t.Fatal("the traffic labels did not repaint")
	}
}

// A status revision refetches the lists. When the daemon returns the same
// rules, their view stays made instead of being rebuilt row by row.
func TestUnchangedRuleRefetchDoesNotRebuildTheRulesList(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(50)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Advance(500 * time.Millisecond)
	before := tt.Stats()
	a.refreshLists()
	tt.Advance(100 * time.Millisecond)
	after := tt.Stats()
	if made := after.Made - before.Made; made != 0 {
		t.Fatalf("an unchanged rule refetch made %d new nodes", made)
	}
}

// Rebuilding a row destroys the engine's tooltip for its button (the tip is
// keyed by node). A traffic sample must not rebuild the servers list, so the
// latency tooltip stays up.
func TestTrafficSampleKeepsTheLatencyTooltip(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(5)...)
	a := newTestApp(f)
	a.open = sectionServers
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	if err := tt.Hover("Test latency"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(800 * time.Millisecond)
	shown := func() bool {
		for _, s := range tt.Texts() {
			if s == "Click to test latency" {
				return true
			}
		}
		return false
	}
	if !shown() {
		t.Fatal("latency tooltip did not show")
	}
	a.down, a.up = 120<<10, 8<<10
	bump(a.uiTraffic)
	tt.Frame()
	if !shown() {
		t.Fatal("a traffic sample hid the latency tooltip")
	}
}

// macOS uses the touchpad swipe for row actions; the fallback "..." button
// must not be built there.
func TestRuleRowsHaveNoActionButtonOnDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the fallback button belongs to other systems")
	}
	f := ukServers()
	f.rules = manyRules(5)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Advance(500 * time.Millisecond)
	if _, ok := tt.Find("Rule actions"); ok {
		t.Fatal("rule rows show the fallback action button on macOS")
	}
}

// The context menu is an overlay keyed by a rule; a traffic sample must not
// rebuild it or its rule's row.
func TestContextMenuSurvivesTraffic(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(5)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Advance(500 * time.Millisecond)
	a.showMenu(ruleMenu{tag: "r0", x: 20, y: 100})
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	if !tt.HasText("Edit Rule") {
		t.Fatalf("context menu did not open: %v", tt.Texts())
	}
	before := tt.Stats()
	a.down, a.up = 120<<10, 8<<10
	bump(a.uiTraffic)
	tt.Frame()
	if !tt.HasText("Edit Rule") {
		t.Fatal("a traffic sample closed the context menu")
	}
	if made := tt.Stats().Made - before.Made; made != 0 {
		t.Fatalf("a traffic sample rebuilt the menu or its row: %d nodes", made)
	}
}

// The status stream repeats a status that has not changed. It must not wake
// the servers list (or any other view) when there is nothing new.
func TestIdenticalStatusDoesNotRebuildTheServersList(t *testing.T) {
	a := newTestApp(ukServers())
	a.open = sectionServers
	tt := tester(a)
	tt.Advance(500 * time.Millisecond)
	st := proto.Clone(a.status).(*pb.Status)
	before := tt.Stats()
	a.applyStatus(st)
	tt.Frame()
	if made := tt.Stats().Made - before.Made; made != 0 {
		t.Fatalf("an identical status rebuilt %d nodes", made)
	}
}

// The shell's background redraw must not bump the global revision. The
// production post wrapper uses it for every daemon event; merging sync back in
// rebuilds the lists on each traffic sample again.
func TestShellRedrawDoesNotRefreshUI(t *testing.T) {
	a := newTestApp(ukServers())
	s := &shell{a: a}
	before := a.uiRevision.Peek()
	s.redraw()
	if got := a.uiRevision.Peek(); got != before {
		t.Fatalf("redraw bumped uiRevision %d -> %d", before, got)
	}
}

func statusWithTraffic(a *app, n uint64) *pb.Status {
	st := proto.Clone(a.status).(*pb.Status)
	st.OutboundTraffic = []*pb.OutboundTraffic{{Tag: "proxy", UplinkBytes: n, DownlinkBytes: n}}
	return st
}

// The status stream carries traffic counters that change without a revision
// bump. They must not rebuild the server rows or recreate the latency badge.
func TestStatusTrafficDoesNotRebuildServerRows(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(30)...)
	a := newTestApp(f)
	a.open = sectionServers
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	list := a.serversList.list
	a.applyStatus(statusWithTraffic(a, 1))
	tt.Frame()
	if a.serversList.list != list {
		t.Fatal("a status traffic sample rebuilt the server rows")
	}
}

func TestStatusTrafficKeepsTheLatencyTooltip(t *testing.T) {
	a := newTestApp(ukServers())
	a.open = sectionServers
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	if err := tt.Hover("Test latency"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(800 * time.Millisecond)
	shown := func() bool {
		for _, s := range tt.Texts() {
			if s == "Click to test latency" {
				return true
			}
		}
		return false
	}
	if !shown() {
		t.Fatal("latency tooltip did not show")
	}
	a.applyStatus(statusWithTraffic(a, 2))
	tt.Frame()
	if !shown() {
		t.Fatal("a status traffic sample hid the latency tooltip")
	}
}

func TestStartingALatencyProbeWakesTheBadge(t *testing.T) {
	a := newTestApp(ukServers())
	a.async = func(func()) {} // keep the probe pending
	before := a.uiLatency.Peek()
	a.testServers(server{key: serverKey{"s1", "c1"}})
	if !a.testing[serverKey{"s1", "c1"}] {
		t.Fatal("the probe did not start")
	}
	if a.uiLatency.Peek() == before {
		t.Fatal("starting a probe did not wake the latency badges")
	}
}

func TestTestAllLabelFollowsProbeState(t *testing.T) {
	a := newTestApp(ukServers())
	a.open = sectionServers
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	if _, ok := tt.Find("Test Latency (All nodes)"); !ok {
		t.Fatalf("missing test-all label: %v", tt.Texts())
	}
	a.testing[serverKey{"s1", "c1"}] = true
	bump(a.uiLatency)
	tt.Frame()
	if _, ok := tt.Find("Testing latency..."); !ok {
		t.Fatalf("the test-all label did not follow the probe: %v", tt.Texts())
	}
}

func TestUptimeOnlyStatusKeepsTheStatusRevision(t *testing.T) {
	a := newTestApp(ukServers())
	st := proto.Clone(a.status).(*pb.Status)
	before := a.uiStatus.Peek()
	st.UptimeSeconds++
	a.applyStatus(st)
	if a.uiStatus.Peek() != before {
		t.Fatal("an uptime-only status woke every status view")
	}
	if a.status.UptimeSeconds != st.UptimeSeconds {
		t.Fatal("the status was not kept")
	}
}

func TestNoticeWakesOnlyTheNoticeSignal(t *testing.T) {
	a := newTestApp(ukServers())
	rev, notices := a.uiRevision.Peek(), a.uiNotices.Peek()
	a.queueNotice("background notice", "info")
	if a.uiRevision.Peek() != rev {
		t.Fatal("a notice bumped the global revision")
	}
	if a.uiNotices.Peek() == notices {
		t.Fatal("a notice did not wake the notice signal")
	}
}

func TestPostUIBumpsTheRevisionOnce(t *testing.T) {
	a := newTestApp(ukServers())
	rev := a.uiRevision.Peek()
	a.postUI(func() {})
	if got := a.uiRevision.Peek() - rev; got != 1 {
		t.Fatalf("postUI bumped %d revisions, want 1", got)
	}
}

// Each node result bumps uiLatency. The all-nodes button must keep its node
// and tooltip while those results arrive; only its busy state may rebuild it.
func TestLatencyResultDoesNotRemountTheTestAllButton(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(5)...)
	a := newTestApp(f)
	a.open = sectionServers
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	if err := tt.Hover("Test Latency (All nodes)"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(800 * time.Millisecond)
	before := tt.Stats()
	a.latency[serverKey{"s1", "c1"}] = 120
	bump(a.uiLatency)
	tt.Frame()
	after := tt.Stats()
	if made := after.Made - before.Made; made != 0 {
		t.Fatalf("a latency result made %d new nodes; the button was remounted", made)
	}
}

// The session clock ticks once a second. It must repaint the subtitle, not
// rebuild the header and drop the tooltips and switch animation with it.
func TestClockTickDoesNotRebuildTheHeader(t *testing.T) {
	a := newTestApp(ukServers())
	a.status.Settings.Power, a.status.XrayRunning = true, true
	a.refreshUI()
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	before := tt.Stats()
	bump(a.uiClock)
	tt.Frame()
	after := tt.Stats()
	if made := after.Made - before.Made; made > 3 {
		t.Fatalf("a clock tick made %d new nodes; the header was rebuilt", made)
	}
}

// A download progress tick must repaint the bar and percentage, not remount
// the update button and drop its tooltip.
func TestUpdateProgressDoesNotRemountTheUpdateControl(t *testing.T) {
	a := newTestApp(ukServers())
	a.updates.state.phase = updateDownloading
	a.updates.state.parts = 1
	a.updates.state.job = &pb.UpdateJob{BytesDone: 50, BytesTotal: 100}
	a.refreshUI()
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	if !tt.HasText("Downloading") {
		t.Fatalf("update control missing: %v", tt.Texts())
	}
	before := tt.Stats()
	a.updates.state.job.BytesDone = 90
	bump(a.uiUpdates)
	tt.Frame()
	after := tt.Stats()
	if made := after.Made - before.Made; made != 0 {
		t.Fatalf("a progress tick made %d new nodes; the update control was rebuilt", made)
	}
}

// Reading a long rule must survive a background revision and a status tick;
// the details view used to rebuild its ScrollView and jump to the top.
func TestRuleDetailsKeepsItsScrollAcrossRevisions(t *testing.T) {
	a := newTestApp(ukServers())
	a.openRule(a.rules.rules[0])
	tt := tester(a)
	tt.Resize(float32(panelWidth), 320)
	tt.Advance(500 * time.Millisecond)
	top, ok := tt.Find("MATCH WHEN")
	if !ok {
		t.Fatal("missing rule details content")
	}
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: 200}, 0, 150)
	tt.Frame()
	mark, ok := tt.Find("MATCH WHEN")
	if !ok {
		t.Fatal("missing rule details content after scrolling")
	}
	if mark.Y == top.Y {
		t.Fatal("rule details did not scroll")
	}
	a.refreshUI()
	tt.Frame()
	a.refreshStatus()
	tt.Frame()
	after, ok := tt.Find("MATCH WHEN")
	if !ok || after.Y != mark.Y {
		t.Fatalf("details content moved from %.1f to %.1f", mark.Y, after.Y)
	}
}

// A status sample that does not change the subscriptions or the active server
// must not remake the subscriptions page and its card hover/tooltips.
func TestStatusSampleDoesNotRebuildSubscriptions(t *testing.T) {
	a := newTestApp(ukServers())
	a.openPage(subscriptionsPath)
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	before := tt.Stats()
	bump(a.uiStatus)
	tt.Frame()
	after := tt.Stats()
	if made := after.Made - before.Made; made != 0 {
		t.Fatalf("a status sample made %d new nodes on subscriptions", made)
	}
	before = tt.Stats()
	bump(a.uiRevision)
	tt.Frame()
	after = tt.Stats()
	if made := after.Made - before.Made; made != 0 {
		t.Fatalf("a revision made %d new nodes on subscriptions", made)
	}
}

package main

import (
	"context"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
)

// multiSubDaemon creates a fakeDaemon with 3 subscriptions for testing groups.
func multiSubDaemon() *fakeDaemon {
	f := ukServers()
	f.subs = []*pb.Subscription{
		{Id: "s1", Name: "marzban", Configs: []*pb.SubscriptionConfig{
			{Id: "c1", Name: "United Kingdom", Protocol: "vless"},
			{Id: "c2", Name: "England", Protocol: "vless"},
		}},
		{Id: "s2", Name: "Germany VPN", Configs: []*pb.SubscriptionConfig{
			{Id: "c3", Name: "Frankfurt 1", Protocol: "vmess"},
			{Id: "c4", Name: "Frankfurt 2", Protocol: "vmess"},
		}},
		{Id: "s3", Name: "US Fast", Configs: []*pb.SubscriptionConfig{
			{Id: "c5", Name: "New York", Protocol: "shadowsocks"},
			{Id: "c6", Name: "Los Angeles", Protocol: "shadowsocks"},
		}},
	}
	f.configs = map[string][]*pb.SubscriptionConfig{
		"s1": f.subs[0].Configs,
		"s2": f.subs[1].Configs,
		"s3": f.subs[2].Configs,
	}
	return f
}

// Clicking the chevron button or node count collapses and expands its nodes.
func TestGroupHeaderCollapseAndExpand(t *testing.T) {
	f := multiSubDaemon()
	a := newTestApp(f)
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)

	if !tt.HasText("Frankfurt 1") || !tt.HasText("Frankfurt 2") {
		t.Fatal("initially all nodes should be visible")
	}

	// Click chevron to collapse Germany VPN
	if err := tt.Click("Collapse Germany VPN"); err != nil {
		t.Fatalf("could not click collapse chevron: %v", err)
	}
	tt.Advance(time.Second)

	if tt.HasText("Frankfurt 1") || tt.HasText("Frankfurt 2") {
		t.Fatal("Germany VPN nodes should be hidden after collapse")
	}
	if !a.isGroupCollapsed("s2") {
		t.Fatal("s2 should be recorded as collapsed")
	}

	// Click chevron to expand Germany VPN
	if err := tt.Click("Expand Germany VPN"); err != nil {
		t.Fatalf("could not click expand chevron: %v", err)
	}
	tt.Advance(time.Second)

	if !tt.HasText("Frankfurt 1") || !tt.HasText("Frankfurt 2") {
		t.Fatal("Germany VPN nodes should be visible after expand")
	}
	if a.isGroupCollapsed("s2") {
		t.Fatal("s2 should not be recorded as collapsed")
	}

	// Click node count of s1 (first '2 nodes') to toggle collapse
	if err := tt.Click("Toggle marzban servers"); err != nil {
		t.Fatalf("could not click node count: %v", err)
	}
	tt.Advance(time.Second)
	if !a.isGroupCollapsed("s1") {
		t.Fatal("clicking node count should toggle collapse on s1")
	}
}

// When a group containing the active server is folded, the active row stays visible.
func TestActiveServerStaysVisibleWhenGroupFolded(t *testing.T) {
	f := multiSubDaemon()
	// c1 (United Kingdom) is active in s1
	f.status.ActiveSubscriptionId = "s1"
	f.status.ActiveConfigId = "c1"
	a := newTestApp(f)
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)

	if !tt.HasText(ltr("United Kingdom")) || !tt.HasText(ltr("England")) {
		t.Fatal("initially s1 nodes should be visible")
	}

	// Collapse s1
	if err := tt.Click("Collapse marzban"); err != nil {
		t.Fatalf("could not click collapse: %v", err)
	}
	tt.Advance(time.Second)

	// Active server (United Kingdom) must still be visible
	if !tt.HasText(ltr("United Kingdom")) {
		t.Fatal("active server should stay visible when group is folded")
	}
	// Non-active server (England) must be hidden
	if tt.HasText(ltr("England")) {
		t.Fatal("non-active server should be hidden when group is folded")
	}
}

// Search matches inside folded groups and reveals matching rows without discarding folds.
func TestSearchRevealsRowsInFoldedGroupsWithoutDiscardingFolds(t *testing.T) {
	f := multiSubDaemon()
	a := newTestApp(f)
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)

	// Fold s2 (Germany VPN)
	a.toggleGroupCollapse("s2")
	a.refreshUI()
	tt.Frame()
	tt.Advance(time.Second)
	if tt.HasText("Frankfurt 1") {
		t.Fatal("Frankfurt 1 should be hidden while s2 is folded")
	}

	// Search for Frankfurt
	a.query = "frankfurt"
	a.refreshUI()
	tt.Frame()
	tt.Advance(time.Second)

	if !tt.HasText("Frankfurt 1") || !tt.HasText("Frankfurt 2") {
		t.Fatal("matching rows in folded group should be revealed during search")
	}

	// Clear search
	a.query = ""
	a.refreshUI()
	tt.Frame()
	tt.Advance(time.Second)

	if tt.HasText("Frankfurt 1") {
		t.Fatal("clearing search should restore the folded state")
	}
	if !a.isGroupCollapsed("s2") {
		t.Fatal("s2 fold state was discarded")
	}
}

// The toolbar leaves folding to the individual group headers.
func TestServerToolbarHasNoCollapseAllButton(t *testing.T) {
	a := newTestApp(multiSubDaemon())
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	if tt.HasText("Collapse all") || tt.HasText("Expand all") {
		t.Fatal("server toolbar should not offer bulk folding")
	}
}

// Folded state survives subscription refreshes and latency tests.
func TestFoldedStateSurvivesRefreshesAndLatencyTests(t *testing.T) {
	d := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: multiSubDaemon()}}
	a := newTestApp(d.fakeDaemon)
	a.d = d
	a.refreshUI()
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)

	a.toggleGroupCollapse("s3")
	a.refreshUI()
	tt.Frame()
	tt.Advance(time.Second)
	if tt.HasText("New York") {
		t.Fatal("New York should be hidden after folding s3")
	}

	// Latency test
	a.testServers()
	a.refreshUI()
	tt.Frame()
	tt.Advance(time.Second)

	if !a.isGroupCollapsed("s3") || tt.HasText("New York") {
		t.Fatal("latency test reopened folded group")
	}

	// Refresh lists
	a.refreshLists()
	a.refreshUI()
	tt.Frame()
	tt.Advance(time.Second)

	if !a.isGroupCollapsed("s3") || tt.HasText("New York") {
		t.Fatal("list refresh reopened folded group")
	}
}

func TestRefreshActiveLatencyWithoutWindow(t *testing.T) {
	d := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: ukServers()}}
	a := newTestApp(d.fakeDaemon)
	a.d = d
	a.status.Settings.Power = true
	a.refreshUI()
	ctx := context.Background()

	key, ok := a.activeKey()
	if !ok {
		t.Fatal("fixture has no active server")
	}
	a.testing[key] = true
	a.refreshUI()
	a.refreshActiveLatency(ctx)
	if len(d.requests) != 0 {
		t.Fatal("started a second probe for a server already being tested")
	}
	delete(a.testing, key)
	a.refreshUI()

	a.refreshActiveLatency(ctx)
	if len(d.requests) != 1 {
		t.Fatalf("got %d probe requests, want one", len(d.requests))
	}
	req := d.requests[0]
	if req.SubscriptionId != key.sub || len(req.ConfigIds) != 1 || req.ConfigIds[0] != key.cfg {
		t.Fatalf("probe did not target only the active server: %v", req)
	}
	if got := a.latency[key]; got != 42 || a.testing[key] {
		t.Fatalf("active latency = %d ms, testing = %t", got, a.testing[key])
	}

	a.status.Settings.Power = false
	a.refreshActiveLatency(ctx)
	if len(d.requests) != 1 {
		t.Fatal("contacted the server while masir was off")
	}
	a.status.Settings.Power = true

	a.reachable = false
	a.refreshUI()
	a.refreshActiveLatency(ctx)
	if len(d.requests) != 1 {
		t.Fatal("started a probe while the daemon was unreachable")
	}
}

func TestDelayedListsKeepNewerActiveLatency(t *testing.T) {
	d := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: ukServers()}}
	a := newTestApp(d.fakeDaemon)
	a.d = d
	a.status.Settings.Power = true
	a.refreshUI()
	key, ok := a.activeKey()
	if !ok {
		t.Fatal("fixture has no active server")
	}

	var applyLists func()
	a.post = func(fn func()) { applyLists = fn }
	a.refreshUI()
	a.refreshLists() // captures the previous 2048 ms result
	a.post = func(fn func()) { fn() }
	a.refreshUI()
	a.refreshActiveLatency(context.Background())
	applyLists()

	if got := a.latency[key]; got != 42 {
		t.Fatalf("delayed list replaced new latency with %d ms", got)
	}
}

func TestDelayedLatencyResultAfterContentRotation(t *testing.T) {
	f := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: ukServers()}}
	f.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "c1", Name: "🇬🇧 England", Protocol: "vless", ContentId: "v1"},
		{Id: "c2", Name: "🇩🇪 Deutschland", Protocol: "trojan", ContentId: "v1"},
	}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	key := serverKey{"s1", "c1"}
	post := a.post
	var delayed []func()
	a.post = func(fn func()) { delayed = append(delayed, fn) }
	a.probeServers(context.Background(), true, []server{{key: key}})
	a.post = post
	if len(delayed) == 0 {
		t.Fatal("probe did not schedule a result callback")
	}

	f.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "c1", Name: "🇬🇧 England", Protocol: "vless", ContentId: "v2"},
		{Id: "c2", Name: "🇩🇪 Deutschland", Protocol: "trojan", ContentId: "v1"},
	}
	a.refreshLists()
	for _, fn := range delayed {
		fn()
	}
	if ms, ok := a.latency[key]; ok {
		t.Fatalf("delayed probe restored %d ms after content rotation", ms)
	}
	if a.testing[key] {
		t.Fatal("rotated config stayed marked testing")
	}
}

type missedLatencyDaemon struct{ *fakeDaemon }

func (d *missedLatencyDaemon) TestSubscriptionLatency(_ context.Context, _ *pb.TestSubscriptionLatencyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.TestSubscriptionLatencyResponse], error) {
	d.configs["s1"][1].Latency = &pb.LatencyResult{LatencyMs: 42, TestedAtMs: 2}
	return &subscriptionLatencyStream{}, nil
}

func TestProbeRecoversSavedLatencyWhenStreamEndsEarly(t *testing.T) {
	d := &missedLatencyDaemon{fakeDaemon: ukServers()}
	a := newTestApp(d.fakeDaemon)
	a.d = d
	a.refreshUI()
	key := serverKey{"s1", "c2"}
	a.testServers(server{key: key})
	if got := a.latency[key]; got != 42 || a.testing[key] {
		t.Fatalf("recovered latency = %d ms, testing = %t", got, a.testing[key])
	}
}

// A failed refresh keeps the server list quiet: the warning sits beside the
// chevron into the subscription, where the full error is shown, and both
// icons open that subscription.
func TestSubscriptionFailureUsesAWarningIconInsteadOfAListMessage(t *testing.T) {
	a := newTestApp(ukServers())
	a.subscriptions.errors = map[string]string{"s1": "fetch failed: context deadline exceeded"}
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	if tt.HasText("Refresh failed: fetch failed: context deadline exceeded") {
		t.Fatal("the refresh error should not be a row in the server list")
	}
	if _, ok := tt.Find("Last update failed. Open marzban subscription"); !ok {
		t.Fatalf("missing the warning and chevron button; texts: %v", tt.Texts())
	}
	if _, ok := tt.Find("Open marzban subscription"); ok {
		t.Fatal("the failed subscription still has a separate chevron")
	}
	if err := tt.Click("Last update failed. Open marzban subscription"); err != nil {
		t.Fatal(err)
	}
	if a.path != subscriptionDetailsPath || a.subscriptionPage.id != "s1" {
		t.Fatalf("warning opened path=%v subscription=%q", a.path, a.subscriptionPage.id)
	}
}

// The contents of a server group header sit on its vertical center, in every
// list that shares the header: the main picker, the target picker and the
// subscription page.
func TestServerGroupHeaderContentsAreCentered(t *testing.T) {
	a := newTestApp(ukServers())
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	header, ok := tt.Find("Server group marzban")
	if !ok {
		t.Fatal("missing server group header")
	}
	title, ok := tt.Find("Collapse marzban")
	if !ok {
		t.Fatal("missing server group title")
	}
	if got, want := title.Y+title.H/2, header.Y+header.H/2; abs32(got-want) > 0.5 {
		t.Fatalf("header contents centered at %.2f, header center %.2f", got, want)
	}
}

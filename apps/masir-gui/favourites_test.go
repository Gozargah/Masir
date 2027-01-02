package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func favouriteRows(items []serverListItem) []server {
	var out []server
	for _, it := range items {
		if it.inFavourites {
			out = append(out, it.srv)
		}
	}
	return out
}

func findServerGroup(items []serverListItem, id string) *serverGroup {
	for _, it := range items {
		if it.group != nil && it.group.id == id {
			return it.group
		}
	}
	return nil
}

// The selected-server accordion trigger shows an empty star only while hovered; clicking
// it favourites the server without opening the accordion, and the filled star stays.
func TestSelectedServerFavouriteStarShowsOnHover(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	tt := tester(a)
	key, ok := a.activeKey()
	if !ok {
		t.Fatal("fixture has no active server")
	}
	if a.favouriteVisible(key, "server-row") {
		t.Fatal("unstarred star visible before hover")
	}
	r, ok := tt.Find(ltr("United Kingdom"))
	if !ok {
		t.Fatal("missing selected server title")
	}
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Frame()
	if a.hoverKey != "server-row" || !a.favouriteVisible(key, "server-row") {
		t.Fatalf("hover key=%q visible=%v, want server-row/true", a.hoverKey, a.favouriteVisible(key, "server-row"))
	}
	if err := tt.Click("Favourite United Kingdom"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.isFavourite(key) {
		t.Fatal("star click did not favourite the selected server")
	}
	if a.open != sectionNone {
		t.Fatalf("star click opened section %v", a.open)
	}
	if _, ok := tt.Find("Unfavourite United Kingdom"); !ok {
		t.Fatal("filled star lost its Unfavourite label")
	}

	// The filled star remains when the pointer leaves the row.
	tt.MoveTo(ui.Point{X: 1, Y: 1})
	tt.Frame()
	if !a.favouriteVisible(key, "server-row") {
		t.Fatal("favourite star hid after pointer left")
	}
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Frame()
	if err := tt.Click("Unfavourite United Kingdom"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.isFavourite(key) {
		t.Fatal("second star click did not unfavourite the selected server")
	}
}

// Config rows use the same hover-only star; starring one does not select it, and the
// saved list persists across launches.
func TestFavouriteConfigRowHoverAndPersistence(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	settings := filepath.Join(t.TempDir(), "gui-settings.json")
	a.guiSettingsFile = settings
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	key := serverKey{"s1", "c2"}
	if a.favouriteVisible(key, "server:s1/c2") {
		t.Fatal("unstarred row star visible before hover")
	}
	r, ok := tt.Find(ltr("Germany"))
	if !ok {
		t.Fatal("missing config row title")
	}
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Frame()
	if a.hoverKey != "server:s1/c2" || !a.favouriteVisible(key, "server:s1/c2") {
		t.Fatalf("hover key=%q visible=%v, want server:s1/c2/true", a.hoverKey, a.favouriteVisible(key, "server:s1/c2"))
	}
	if err := tt.Click("Favourite Germany"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.isFavourite(key) {
		t.Fatal("star click did not favourite the config")
	}
	if active, _ := a.activeKey(); active == key {
		t.Fatal("star click selected the config")
	}
	if a.open != sectionServers {
		t.Fatalf("star click closed or changed the section: %v", a.open)
	}
	tt.MoveTo(ui.Point{X: 1, Y: 1})
	tt.Frame()
	if !a.favouriteVisible(key, "server:s1/c2") {
		t.Fatal("favourite star hid after pointer left")
	}

	data, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var saved guiSettings
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.FavouriteServers) != 1 || saved.FavouriteServers[0] != "s1/c2" {
		t.Fatalf("saved favourites = %v, want [s1/c2]", saved.FavouriteServers)
	}
	b := newTestApp(f)
	b.guiSettingsFile = settings
	b.loadGUISettings()
	if !b.isFavourite(key) {
		t.Fatal("saved favourite did not load on the next launch")
	}
}

// A Favourites group appears on top of the server list with the subscription group's
// controls and no subscription details button.
func TestFavouritesGroupOnTopAcrossSubscriptions(t *testing.T) {
	f := multiSubDaemon()
	a := newTestApp(f)
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	if tt.HasText(ltr("FAVOURITES")) {
		t.Fatal("Favourites group shown with no favourites")
	}

	k1, k2 := serverKey{"s1", "c2"}, serverKey{"s2", "c4"}
	a.toggleFavourite(k1)
	a.toggleFavourite(k2)
	// Starring does not rebuild the list; the next render shows the group.
	if findServerGroup(a.serverItems, favouritesGroupID) != nil {
		t.Fatal("starring rebuilt the server list before its next render")
	}
	a.toggle(sectionServers)
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	a.toggle(sectionServers)
	a.serversList.ScrollTo(0, style.Start)
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	tt.Frame()

	group := findServerGroup(a.serverItems, favouritesGroupID)
	if group == nil {
		t.Fatal("Favourites group missing after the next list render")
	}
	favs := favouriteRows(a.serverItems)
	if len(favs) != 2 || favs[0].key != k1 || favs[1].key != k2 {
		t.Fatalf("favourite rows = %v, want [%v %v] in subscription order", favs, k1, k2)
	}
	if group.name != "Favourites" {
		t.Fatalf("group name = %q", group.name)
	}
	if !tt.HasText(ltr("FAVOURITES")) {
		t.Fatalf("missing Favourites header: %q", tt.Texts())
	}
	if _, ok := tt.Find("Open Favourites subscription"); ok {
		t.Fatal("Favourites header has a subscription info button")
	}
	if _, ok := tt.Find("Test all Favourites configs"); !ok {
		t.Fatal("Favourites header missing test-all control")
	}

	// The original subscription copies remain underneath.
	for _, id := range []string{"s1", "s2"} {
		if findServerGroup(a.serverItems, id) == nil {
			t.Fatalf("subscription group %s disappeared", id)
		}
	}

	// Collapse the group like a subscription: its rows are hidden, the originals stay.
	if err := tt.Click("Collapse Favourites"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.isGroupCollapsed(favouritesGroupID) {
		t.Fatal("Favourites group did not collapse")
	}
	if rows := favouriteRows(a.serverItems); len(rows) != 0 {
		t.Fatalf("collapsed Favourites kept rows: %v", rows)
	}
	if group := findServerGroup(a.serverItems, "s1"); group == nil || len(group.servers) != 2 {
		t.Fatal("collapsing Favourites removed a subscription's servers")
	}
}

// Test-all in the Favourites group probes every starred config across subscriptions.
func TestFavouritesGroupTestAllTargetsFavourites(t *testing.T) {
	f := &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: multiSubDaemon()}}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.toggleFavourite(serverKey{"s1", "c2"})
	a.toggleFavourite(serverKey{"s2", "c4"})
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	if err := tt.Click("Test all Favourites configs"); err != nil {
		t.Fatal(err)
	}
	if len(f.requests) != 2 {
		t.Fatalf("latency requests = %d, want 2: %v", len(f.requests), f.requests)
	}
	got := map[string][]string{}
	for _, r := range f.requests {
		got[r.SubscriptionId] = r.ConfigIds
	}
	if len(got["s1"]) != 1 || got["s1"][0] != "c2" || len(got["s2"]) != 1 || got["s2"][0] != "c4" {
		t.Fatalf("favourites probe targets = %v", got)
	}
}

// Unstarring inside Favourites leaves the row until the list next renders; closing its
// accordion triggers that render and removes it along with the now-empty group.
func TestUnfavouriteInsideGroupWaitsForNextRender(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	key := serverKey{"s1", "c2"}
	a.toggleFavourite(key)
	a.open = sectionServers
	a.refreshUI()
	tt := tester(a)
	if rows := favouriteRows(a.serverItems); len(rows) != 1 || rows[0].key != key {
		t.Fatalf("favourite rows = %v, want c2", rows)
	}
	if err := tt.Click("Unfavourite Germany"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.isFavourite(key) {
		t.Fatal("star click did not unfavourite the config")
	}
	// Still shown until the next list render.
	if rows := favouriteRows(a.serverItems); len(rows) != 1 || rows[0].key != key {
		t.Fatalf("unfavourited row removed immediately: %v", rows)
	}
	if !tt.HasText(ltr("Germany")) {
		t.Fatal("unfavourited row text disappeared immediately")
	}
	if err := tt.Click("Collapse Favourites"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if findServerGroup(a.serverItems, favouritesGroupID) != nil {
		t.Fatal("empty Favourites group stayed after the next render")
	}
	if rows := favouriteRows(a.serverItems); len(rows) != 0 {
		t.Fatalf("unfavourited row stayed after the next render: %v", rows)
	}
}

// The shared target picker also carries the Favourites group without duplicate-key
// collisions between the starred row and its original group copy.
func TestFavouriteGroupInRuleDestination(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.toggleFavourite(serverKey{"s1", "c2"})
	a.newRule()
	tt := tester(a)
	tt.Resize(float32(panelWidth), 620)
	tt.Frame()
	if err := tt.Click("Choose destination"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Target server group Favourites"); !ok {
		t.Fatalf("missing Favourites group in rule target picker: %q", tt.Texts())
	}
}

// A config updated with a new content-derived ID keeps its star when its remark
// and position still identify the same entry.
func TestFavouriteFollowsUpdatedConfigIDByRemarkAndIndex(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	settings := filepath.Join(t.TempDir(), "gui-settings.json")
	a.guiSettingsFile = settings
	key := serverKey{"s1", "c2"}
	a.toggleFavourite(key)

	f.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "c1", Name: "🇬🇧 England", Protocol: "vless", Address: "uk.example.com", Port: 443},
		{Id: "c9", Name: "🇩🇪 Deutschland", Protocol: "trojan", Address: "de-new.example.com", Port: 443, OutboundJson: `{"protocol":"trojan"}`},
	}
	a.refreshLists()

	updated := serverKey{"s1", "c9"}
	if !a.isFavourite(updated) {
		t.Fatal("favourite was dropped when its config ID changed")
	}
	if a.isFavourite(key) {
		t.Fatal("old favourite ID stayed after remapping")
	}
	data, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var saved guiSettings
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.FavouriteServers) != 1 || saved.FavouriteServers[0] != "s1/c9" {
		t.Fatalf("saved favourites = %v, want [s1/c9]", saved.FavouriteServers)
	}
}

// A favourite can follow a config ID change without an old server snapshot by
// using the remark/occurrence metadata saved with it.
func TestFavouriteMetaRemapsWithoutPreviousServerSnapshot(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	settings := filepath.Join(t.TempDir(), "gui-settings.json")
	a.guiSettingsFile = settings
	key := serverKey{"s1", "c2"}
	a.toggleFavourite(key)

	updated := ukServers()
	updated.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "c1", Name: "🇬🇧 England", Protocol: "vless"},
		{Id: "c9", Name: "🇩🇪 Deutschland", Protocol: "trojan", Address: "de-new.example.com", Port: 443},
	}
	b := newTestApp(updated)
	b.guiSettingsFile = settings
	b.loadGUISettings()
	// Simulate the first list after an offline update: no pre-refresh snapshot.
	b.subscriptions = subscriptionStore{}
	b.refreshLists()

	if !b.isFavourite(serverKey{"s1", "c9"}) {
		t.Fatal("saved favourite metadata did not follow the updated config ID")
	}
	if b.isFavourite(key) {
		t.Fatal("old favourite ID stayed after metadata remap")
	}
}

// A removed duplicate remark is not transferred to a surviving entry.
func TestFavouriteDuplicateRemarkNotRemappedWhenCountChanges(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "p1", Name: "Pool", Protocol: "vless", Address: "a.example.com", Port: 443},
		{Id: "p2", Name: "Pool", Protocol: "vless", Address: "b.example.com", Port: 443},
	}
	a := newTestApp(f)
	key := serverKey{"s1", "p2"}
	a.toggleFavourite(key)

	f.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "p9", Name: "Pool", Protocol: "vless", Address: "c.example.com", Port: 443},
	}
	a.refreshLists()

	if a.isFavourite(key) || a.isFavourite(serverKey{"s1", "p9"}) {
		t.Fatal("removed duplicate remark transferred its favourite to the survivor")
	}
}

// A content rotation under a stable ID clears the old latency badge and invalidates
// a stored connection-check result.
func TestRotatedConfigContentResetsGUICaches(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "c1", Name: "🇬🇧 England", Protocol: "vless", ContentId: "v1", Latency: &pb.LatencyResult{LatencyMs: 2048, TestedAtMs: 1}},
		{Id: "c2", Name: "🇩🇪 Deutschland", Protocol: "trojan", ContentId: "v1"},
	}
	a := newTestApp(f)
	key := serverKey{"s1", "c1"}
	if got := a.latency[key]; got != 2048 {
		t.Fatalf("initial latency = %d, want 2048", got)
	}
	a.connection = connectionState{checked: true, internetOK: true, proxyOK: true, proxyTested: true, identity: a.connectionIdentity()}

	f.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "c1", Name: "🇬🇧 England", Protocol: "vless", ContentId: "v2"},
		{Id: "c2", Name: "🇩🇪 Deutschland", Protocol: "trojan", ContentId: "v1"},
	}
	a.refreshLists()

	if _, ok := a.latency[key]; ok {
		t.Fatalf("rotated config kept old latency %d ms", a.latency[key])
	}
	if a.connection.checked {
		t.Fatal("rotated active config kept its connection-check result")
	}
}

// An older daemon may omit failed-subscription completeness reporting, but a listed
// successful subscription can still remap its changed config ID.
func TestFavouriteRemapsWhenOlderDaemonOmitsCompletenessReport(t *testing.T) {
	f := ukServers()
	f.omitsFailedReport = true
	a := newTestApp(f)
	key := serverKey{"s1", "c2"}
	a.toggleFavourite(key)

	f.configs["s1"] = []*pb.SubscriptionConfig{
		{Id: "c1", Name: "🇬🇧 England", Protocol: "vless"},
		{Id: "c9", Name: "🇩🇪 Deutschland", Protocol: "trojan", Address: "de-new.example.com", Port: 443},
	}
	a.refreshLists()

	if !a.isFavourite(serverKey{"s1", "c9"}) {
		t.Fatal("listed subscription favourite was not remapped without completeness reporting")
	}
}

// Unchanged outbound content takes precedence over a swapped remark when matching
// favourite IDs.
func TestFavouriteReplacementsFollowUnchangedOutboundOverRemarkSwap(t *testing.T) {
	x := &pb.SubscriptionConfig{Id: "x-old", Name: "A", Protocol: "trojan", Address: "x.example.com", Port: 443, OutboundJson: `{"protocol":"trojan","x":1}`}
	y := &pb.SubscriptionConfig{Id: "y-old", Name: "B", Protocol: "trojan", Address: "y.example.com", Port: 443, OutboundJson: `{"protocol":"trojan","y":1}`}
	next := []*pb.SubscriptionConfig{
		{Id: "x-new", Name: "A", Protocol: "trojan", Address: "y.example.com", Port: 443, OutboundJson: y.OutboundJson},
		{Id: "y-new", Name: "B", Protocol: "trojan", Address: "x.example.com", Port: 443, OutboundJson: x.OutboundJson},
	}
	got := favouriteReplacements([]*pb.SubscriptionConfig{x, y}, next)
	if got[x.Id] != "y-new" || got[y.Id] != "x-new" {
		t.Fatalf("swapped remarks changed favourite content identities: %v", got)
	}
}

func TestFavouritesPruneOnConfirmedRefreshAndKeepOnFailure(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	key := serverKey{"s1", "c2"}
	a.toggleFavourite(key)

	// A failed refresh keeps cached favourites even if configs are absent.
	f.subs[0].LastError = "provider unreachable"
	f.configs["s1"] = []*pb.SubscriptionConfig{{Id: "c1", Name: "🇬🇧 England"}}
	a.refreshLists()
	if !a.isFavourite(key) {
		t.Fatal("failed refresh pruned a favourite")
	}

	// A confirmed refresh without that config removes it.
	f.subs[0].LastError = ""
	a.refreshLists()
	if a.isFavourite(key) {
		t.Fatal("confirmed refresh kept a removed config's favourite")
	}

	// Removing a subscription drops its stars.
	other := serverKey{"s2", "c4"}
	f2 := multiSubDaemon()
	b := newTestApp(f2)
	b.toggleFavourite(other)
	b.removeFavouritesForSubscription("s2")
	if b.isFavourite(other) {
		t.Fatal("subscription removal kept its favourite")
	}
}

func TestFavouritesPruneKeepsIncompleteSubscription(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	key := serverKey{"s1", "c2"}
	a.toggleFavourite(key)

	// A subscription file that failed to load is absent from the list but is
	// named as incomplete: its favourite must survive.
	savedSubs := f.subs
	f.subs = nil
	f.failedSubs = []string{"s1"}
	a.refreshLists()
	if !a.isFavourite(key) {
		t.Fatal("incomplete subscription list pruned a favourite")
	}

	// Once the subscription loads again, its star is still there.
	f.subs = savedSubs
	f.failedSubs = nil
	a.refreshLists()
	if !a.isFavourite(key) {
		t.Fatal("reloaded subscription lost its favourite")
	}

	// An older daemon omits unreadable files without reporting their IDs, so
	// absence from its list cannot be treated as a deletion.
	f.subs = nil
	f.omitsFailedReport = true
	a.refreshLists()
	if !a.isFavourite(key) {
		t.Fatal("older daemon without failed-subscription reporting pruned a favourite")
	}
	f.subs = savedSubs
	f.omitsFailedReport = false
	a.refreshLists()
	if !a.isFavourite(key) {
		t.Fatal("reloaded subscription lost its favourite after old-daemon check")
	}

	// Absence from a complete list remains a confirmed removal.
	f.subs = nil
	a.refreshLists()
	if a.isFavourite(key) {
		t.Fatal("confirmed removal kept its favourite")
	}
}

func TestTrayMenuShowsFirstFiveFavouritesGroup(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(10)...)
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	for _, srv := range a.subscriptions.servers {
		a.toggleFavourite(srv.key)
	}
	s := &shell{a: a}
	items := s.trayMenuItems()
	// Open + Disconnected + hidden active server + sep + Favourites title + 5 visible
	// favourites + 7 hidden favourites + sep + Routing heading + Tunnel + Direct + sep +
	// Settings + Copy Proxy + Check + GitHub + Quit + sep + footer.
	if len(items) != 29 {
		t.Fatalf("tray menu has %d items, want 29: %+v", len(items), items)
	}
	if items[0].Label != "Open Masir" || items[1].Label != "Disconnected" || items[2].ID != "tray-active-server" || items[2].IsVisible() || items[3].Type != mygo.MenuItemSeparator {
		t.Fatalf("menu does not start with Open Masir, connect toggle, hidden active server and separator: %+v", items[:4])
	}
	if items[4].Disabled != true || items[4].Icon != nil {
		t.Fatalf("Favourites group title = %+v, want a disabled heading with no star icon", items[4])
	}
	if runtime.GOOS == "darwin" {
		if !items[4].KeepOpen || items[4].Label != "" || items[4].Subtitle != "Favourites" {
			t.Fatalf("Favourites group title = %+v, want the small macOS section heading", items[4])
		}
	} else if items[4].Label != "Favourites" || items[4].KeepOpen {
		t.Fatalf("Favourites group title = %+v, want a native heading", items[4])
	}
	first := items[5]
	if first.Label != "United Kingdom" || first.Subtitle != "marzban · England" {
		t.Fatalf("first favourite = %+v, want subscription and remarks under the location", first)
	}
	if runtime.GOOS == "darwin" {
		if first.Badge != "✓" || first.BadgeAlign != mygo.BadgeAlignRight || !first.KeepOpen {
			t.Fatalf("selected favourite = %+v, want a keep-open row with a right-aligned check", first)
		}
	} else if first.Type != mygo.MenuItemCheckbox || !first.Checked || first.KeepOpen {
		t.Fatalf("selected favourite = %+v, want a checked checkbox with no KeepOpen", first)
	}
	if first.Icon == nil {
		t.Fatal("favourite lost its flag icon")
	}
	if items[6].Label != "Germany" || items[6].Badge != "" || items[6].Checked {
		t.Fatalf("unselected favourite = %+v, want no check mark", items[6])
	}
	if items[7].Label != "Node 0" || items[7].Subtitle != "marzban" {
		t.Fatalf("third favourite = %+v, want fallback subscription line", items[7])
	}
	if items[9].Label != "Node 2" {
		t.Fatalf("fifth favourite = %+v, want Node 2", items[9])
	}
	if items[10].Label != "Node 3" || items[10].IsVisible() || items[16].Label != "Node 9" || items[16].IsVisible() {
		t.Fatalf("hidden favourites = %+v..%+v, want hidden Node 3 through Node 9", items[10], items[16])
	}
	totalFavs, visibleFavs := 0, 0
	for _, it := range items {
		if strings.HasPrefix(it.ID, "favourite:") {
			totalFavs++
			if it.IsVisible() {
				visibleFavs++
			}
		}
	}
	if totalFavs != 12 || visibleFavs != 5 {
		t.Fatalf("favourite items = %d (visible %d), want 12 rows with 5 visible", totalFavs, visibleFavs)
	}
	if items[17].Type != mygo.MenuItemSeparator || !items[18].Disabled || items[19].Label != "Proxy" || items[20].Label != "Direct" {
		t.Fatalf("after favourites = %+v, want separator, routing heading and flat Proxy/Direct", items[17:21])
	}
	if items[21].Type != mygo.MenuItemSeparator {
		t.Fatalf("want separator after routing choices: %+v", items[21])
	}
	if items[22].Label != "Settings" || items[22].Accelerator != "CmdOrCtrl+," {
		t.Fatalf("item 22 = %+v, want Settings with Cmd+,", items[22])
	}
	if items[23].Label != "Copy Proxy Command" || items[24].Label != "Check for Updates" || items[25].Label != "Star Masir on GitHub" || items[26].Role != mygo.RoleQuit {
		t.Fatalf("menu does not end with Settings, Copy Proxy Command, Check for Updates, GitHub, Quit: %+v", items[22:27])
	}
	if items[27].Type != mygo.MenuItemSeparator || !items[28].Disabled || items[28].Click != nil {
		t.Fatalf("menu does not end with separator and disabled status footer: %+v", items[27:])
	}

	// Selecting a favourite updates the open menu in place: the check moves, the footer
	// follows, and the menu itself stays the same object.
	s.trayMenu = s.buildTrayMenu()
	f.status.Settings.Power = true
	f.status.XrayRunning = true
	a.applyStatus(f.status)
	items[7].Click(items[7], nil)
	if !f.called("select s1/x0") {
		t.Fatalf("tray favourite click did not select s1/x0: %v", f.calls)
	}
	nowChecked := func(k serverKey) bool {
		it := s.trayMenu.ItemByID("favourite:" + favouriteID(k))
		if runtime.GOOS == "darwin" {
			return it.Badge == "✓"
		}
		return it.Checked
	}
	if !nowChecked(serverKey{"s1", "x0"}) {
		t.Fatal("newly selected favourite has no check mark")
	}
	if nowChecked(serverKey{"s1", "c1"}) {
		t.Fatal("previously selected favourite kept its check mark")
	}
	if got := trayFooterText(s.trayMenu.ItemByID("tray-status")); got != wantTrayFooter("Connected") {
		t.Fatalf("footer after selecting favourite = %q", got)
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		status := s.trayMenu.ItemByID("tray-status")
		if status.Label != "" || status.Subtitle != "Connected\tProxy · 127.0.0.1:7890\nMasir\tv0.1.0" || status.Badge != "healthy" {
			t.Fatalf("footer after selecting favourite = %+v, want connected two-column footer with healthy dot", status)
		}
	}
}

func TestTrayOpenMenuPromotesHiddenFavourite(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(4)...) // c1, c2, x0..x3: six favourites.
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	for _, srv := range a.subscriptions.servers {
		a.toggleFavourite(srv.key)
	}
	s := &shell{a: a}
	a.onTrayMenuChanged = func() { s.refreshOpenTrayMenu() }
	s.trayMenu = s.buildTrayMenu()
	promoted := s.trayMenu.ItemByID("favourite:" + favouriteID(serverKey{"s1", "x3"}))
	if promoted == nil || promoted.IsVisible() {
		t.Fatalf("sixth favourite row = %+v, want hidden initially", promoted)
	}
	// Removing one of the first five promotes the hidden sixth row while
	// the menu is still open.
	a.toggleFavourite(serverKey{"s1", "c2"})
	if !promoted.IsVisible() {
		t.Fatal("sixth favourite row stayed hidden after a removal promoted it")
	}
}

// The right-click menu of a server does what its star does: it names the change it will
// make, saves it, selects nothing, and leaves the list where it is until its next render.
func TestServerMenuTogglesFavourite(t *testing.T) {
	a := newTestApp(ukServers())
	settings := filepath.Join(t.TempDir(), "gui-settings.json")
	a.guiSettingsFile = settings
	a.open = sectionServers
	a.refreshUI()
	key := serverKey{"s1", "c2"}
	active, _ := a.activeKey()

	saved := func() []string {
		t.Helper()
		data, err := os.ReadFile(settings)
		if err != nil {
			t.Fatal(err)
		}
		var s guiSettings
		if err := json.Unmarshal(data, &s); err != nil {
			t.Fatal(err)
		}
		return s.FavouriteServers
	}

	tt := openServerMenu(t, a, "🇩🇪 Deutschland")
	if tt.HasText("Remove from Favourites") {
		t.Fatal("menu offers to remove a server that is no favourite")
	}
	if err := tt.Click("Add to Favourites"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !a.isFavourite(key) || a.menu.open {
		t.Fatalf("favourite = %v, menu open = %v", a.isFavourite(key), a.menu.open)
	}
	if got := saved(); len(got) != 1 || got[0] != "s1/c2" {
		t.Fatalf("saved favourites = %v, want [s1/c2]", got)
	}
	if now, _ := a.activeKey(); now != active {
		t.Fatal("the menu selected the server")
	}
	if len(favouriteRows(a.serverItems)) != 0 {
		t.Fatal("the list moved under the pointer")
	}

	a.refreshUI()
	tt = openServerMenu(t, a, "🇩🇪 Deutschland") // its row in Favourites, which is first
	if tt.HasText("Add to Favourites") {
		t.Fatal("menu offers to add a favourite again")
	}
	if err := tt.Click("Remove from Favourites"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.isFavourite(key) || len(saved()) != 0 {
		t.Fatal("the menu did not remove the favourite")
	}
	if len(favouriteRows(a.serverItems)) != 1 {
		t.Fatal("the row left the list before its next render")
	}
}

// A menu opened at the panel's end stays inside it, so its last item can be used.
func TestMenusStayInsideThePanel(t *testing.T) {
	check := func(t *testing.T, a *app, tt *ui.Tester, m ruleMenu, last string) {
		t.Helper()
		m.y = a.restHeight()
		a.showMenu(m)
		tt.Advance(time.Second)
		r, ok := tt.Find(last)
		if !ok {
			t.Fatalf("missing %q", last)
		}
		// Below it are the menu's own padding and border, then the gap to the edge.
		if end, want := r.Y+r.H+tw(1)+1, a.restHeight()-4; end < want-0.5 || end > want+0.5 {
			t.Errorf("menu ends at %v, want %v", end, want)
		}
	}
	for row, last := range map[string]string{"Use 🇩🇪 Deutschland": "Copy Share Link", "Use Home VPS": "Delete"} {
		t.Run(last, func(t *testing.T) {
			a := newTestApp(ukServers())
			tt := tester(a)
			localServersSnapshot(a, tt, row)
			check(t, a, tt, a.menu, last)
		})
	}
	t.Run("rule", func(t *testing.T) {
		a := newTestApp(ukServers())
		a.open = sectionRules
		a.refreshUI()
		tt := tester(a)
		tt.Advance(time.Second)
		check(t, a, tt, ruleMenu{tag: a.rules.rules[0].RuleTag}, "Remove Rule")
	})
}

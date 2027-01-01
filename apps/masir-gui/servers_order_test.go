package main

import (
	"cmp"
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// serverOrderDaemon keeps an order of servers, as the daemon does since MoveConfigs.
type serverOrderDaemon struct {
	*fakeDaemon
	refuse       error
	refuseRemove error
	refuseReset  error
	moves        []string // "sub:ids>before"
	provider     map[string][]*pb.SubscriptionConfig
}

func (d *serverOrderDaemon) ListSubscriptions(ctx context.Context, r *pb.ListSubscriptionsRequest, o ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	res, err := d.fakeDaemon.ListSubscriptions(ctx, r, o...)
	res.SupportsMovingConfigs, res.SupportsMovingSubscriptions, res.SupportsLocalConfigs = true, true, true
	for i, sub := range res.Subscriptions {
		_, moved := d.provider[sub.Id]
		res.Subscriptions[i] = &pb.Subscription{Id: sub.Id, Name: sub.Name, Url: sub.Url, Local: sub.Local, ConfigCount: uint32(len(sub.Configs)), Configs: sub.Configs, CustomConfigOrder: moved && !sub.Local}
	}
	return res, err
}

func (d *serverOrderDaemon) MoveConfigs(_ context.Context, r *pb.MoveConfigsRequest, _ ...grpc.CallOption) (*pb.MoveConfigsResponse, error) {
	d.moves = append(d.moves, r.SubscriptionId+":"+strings.Join(r.ConfigIds, ",")+">"+r.BeforeConfigId)
	if d.refuse != nil {
		return nil, d.refuse
	}
	was := d.configs[r.SubscriptionId]
	for _, id := range append(slices.Clone(r.ConfigIds), r.BeforeConfigId) {
		if id != "" && !slices.Contains(configIDs(was), id) {
			return nil, status.Errorf(codes.NotFound, "move servers: %q: not found", id)
		}
	}
	if _, moved := d.provider[r.SubscriptionId]; !moved {
		d.provider[r.SubscriptionId] = was
	}
	d.configs[r.SubscriptionId] = arrange(was, orderMove{r.ConfigIds, r.BeforeConfigId}.apply(configIDs(was)), (*pb.SubscriptionConfig).GetId)
	return &pb.MoveConfigsResponse{}, nil
}

func (d *serverOrderDaemon) RemoveLocalConfig(_ context.Context, r *pb.RemoveLocalConfigRequest, _ ...grpc.CallOption) (*pb.RemoveLocalConfigResponse, error) {
	if d.refuseRemove != nil {
		return nil, d.refuseRemove
	}
	d.configs["my"] = slices.DeleteFunc(slices.Clone(d.configs["my"]), func(c *pb.SubscriptionConfig) bool { return c.Id == r.ConfigId })
	return &pb.RemoveLocalConfigResponse{}, nil
}

func (d *serverOrderDaemon) ResetConfigOrder(_ context.Context, r *pb.ResetConfigOrderRequest, _ ...grpc.CallOption) (*pb.ResetConfigOrderResponse, error) {
	d.moves = append(d.moves, r.SubscriptionId+":reset")
	if err := cmp.Or(d.refuseReset, d.refuse); err != nil {
		return nil, err
	}
	d.configs[r.SubscriptionId] = d.provider[r.SubscriptionId]
	delete(d.provider, r.SubscriptionId)
	return &pb.ResetConfigOrderResponse{}, nil
}

// orderedServers shows the servers of two providers and of My Servers. b2 is in use, and a2
// and b1 are favourites.
func orderedServers(t *testing.T) (*app, *serverOrderDaemon, *ui.Tester) {
	t.Helper()
	f := ukServers()
	f.subs, f.configs = nil, map[string][]*pb.SubscriptionConfig{}
	for _, g := range []struct{ id, name, servers string }{{"a", "Alpha", "a1 a2 a3 a4"}, {"my", "My Servers", "m1 m2"}, {"b", "Beta", "b1 b2 b3"}} {
		f.subs = append(f.subs, &pb.Subscription{Id: g.id, Name: g.name, Url: "https://" + g.id + ".example/sub", Local: g.id == "my"})
		for _, id := range strings.Fields(g.servers) {
			f.configs[g.id] = append(f.configs[g.id], &pb.SubscriptionConfig{Id: id, Name: "Node " + id, Protocol: "vless"})
		}
	}
	f.status.ActiveSubscriptionId, f.status.ActiveConfigId = "b", "b2"
	d := &serverOrderDaemon{fakeDaemon: f, provider: map[string][]*pb.SubscriptionConfig{}}
	a := newTestApp(f)
	a.d = d
	a.refreshLists()
	a.toggleFavourite(serverKey{"a", "a2"})
	a.toggleFavourite(serverKey{"b", "b1"})
	a.open = sectionServers
	a.refreshUI()
	return a, d, tester(a)
}

func shownServers(a *app) string {
	var ids []string
	for _, srv := range a.subscriptions.servers {
		ids = append(ids, srv.key.cfg)
	}
	return strings.Join(ids, " ")
}

// rowName is what a row of the server list shows: a server's ID, "favourite " and the ID for
// the same server in Favourites, or a group's name.
func rowName(it serverListItem) string {
	switch {
	case it.group != nil:
		return it.group.name
	case it.inFavourites:
		return "favourite " + it.srv.key.cfg
	}
	return it.srv.key.cfg
}

// serverRows are the rows of the server list on screen.
func serverRows(a *app, tt *ui.Tester) map[string]ui.Rect {
	out := map[string]ui.Rect{}
	size := len(a.serverItems)
	if a.showsFastest() {
		size++ // the list ends with the fastest-server area, which is no server
	}
	for _, el := range tt.AccessAll() {
		if i := el.PosInSet - 1; el.SetSize == size && i >= 0 && i < len(a.serverItems) && el.Bounds.H > 0 {
			out[rowName(a.serverItems[i])] = el.Bounds
		}
	}
	return out
}

// dragServer scrolls to two rows of the server list, and drops one before the other or
// after it.
func dragServer(t *testing.T, a *app, tt *ui.Tester, row, to string, after bool) {
	t.Helper()
	find := func(name string) int {
		return slices.IndexFunc(a.serverItems, func(it serverListItem) bool { return rowName(it) == name })
	}
	// The row above them is under the header pinned there.
	a.serversList.ScrollTo(max(min(find(row), find(to))-1, 0), s.Start)
	tt.Advance(time.Second)
	rows := serverRows(a, tt)
	from, ok := rows[row]
	target, there := rows[to]
	if !ok || !there {
		t.Fatalf("%q and %q don't show together: %v", row, to, rows)
	}
	at := ui.Point{X: from.X + 60, Y: target.Y + 3}
	if after {
		at.Y = target.Y + target.H - 3
	}
	tt.Drag(ui.Point{X: from.X + 60, Y: from.Center().Y}, at)
	tt.Advance(time.Second)
}

// The tester's drops land where the pointer is, in a header or another group, and the row
// stays in its own.
func TestDraggingAServerWithinItsGroup(t *testing.T) {
	a, d, tt := orderedServers(t)
	const before = "a1 a2 a3 a4 m1 m2 b1 b2 b3"
	if shownServers(a) != before {
		t.Fatalf("servers = %s", shownServers(a))
	}
	active, _ := a.activeKey()
	for _, tc := range []struct {
		row, to string
		after   bool
		move    string
		want    string
	}{
		{"a4", "a2", false, "a:a4>a2", "a1 a4 a2 a3 m1 m2 b1 b2 b3"},
		{"a1", "a3", true, "a:a1>", "a4 a2 a3 a1 m1 m2 b1 b2 b3"},
		{"m2", "m1", false, "my:m2>m1", "a4 a2 a3 a1 m2 m1 b1 b2 b3"},
		{"b3", "Beta", true, "b:b3>b1", "a4 a2 a3 a1 m2 m1 b3 b1 b2"},
		{"a3", "Alpha", false, "a:a3>a4", "a3 a4 a2 a1 m2 m1 b3 b1 b2"},
		// Dropped in another group, it goes as far as its own does.
		{"b1", "a1", false, "b:b1>b3", "a3 a4 a2 a1 m2 m1 b1 b3 b2"},
		{"a3", "m1", true, "a:a3>", "a4 a2 a1 a3 m2 m1 b1 b3 b2"},
		{"a2", "favourite b1", false, "a:a2>a4", "a2 a4 a1 a3 m2 m1 b1 b3 b2"},
		{"m1", "b1", true, "", "a2 a4 a1 a3 m2 m1 b1 b3 b2"},
	} {
		d.moves = nil
		dragServer(t, a, tt, tc.row, tc.to, tc.after)
		if got := strings.Join(d.moves, " "); got != tc.move || shownServers(a) != tc.want {
			t.Fatalf("%s to %s: moves %q, servers %s; want %q, %s", tc.row, tc.to, got, shownServers(a), tc.move, tc.want)
		}
	}
	rows := serverRows(a, tt)
	if !(rows["m2"].Y < rows["m1"].Y && rows["m1"].Y < rows["Beta"].Y && rows["Beta"].Y < rows["b1"].Y && rows["b1"].Y < rows["b3"].Y) {
		t.Fatalf("the list doesn't show the order: %v", rows)
	}
	if now, _ := a.activeKey(); now != active || d.called("select b/b2") || len(a.notices) != 0 || a.menu.open {
		t.Fatalf("selection %v, calls %q, notices %q", now, d.calls, a.notices)
	}
	if len(a.favourites) != 2 || !a.isFavourite(serverKey{"a", "a2"}) || !a.isFavourite(serverKey{"b", "b1"}) {
		t.Fatalf("favourites = %v", a.favourites)
	}
	// What a rule can be pinned to is listed in the same order.
	items, _, _ := a.ruleDestModel.update(a, "", serverKey{}, false, &a.ruleServerFolds)
	var pins []string
	for _, it := range items {
		if it.group == nil && !it.inFavourites {
			pins = append(pins, it.srv.key.cfg)
		}
	}
	if strings.Join(pins, " ") != shownServers(a) {
		t.Fatalf("a rule's destinations are %q", pins)
	}
}

func shownFavourites(a *app) string {
	var ids []string
	for _, s := range a.favouriteServers() {
		ids = append(ids, s.key.cfg)
	}
	return strings.Join(ids, " ")
}

// Favourites, in the list and in the tray's menu, follow their subscriptions' order until
// one of them is moved.
func TestFavouritesFollowTheServers(t *testing.T) {
	a, d, tt := orderedServers(t)
	a.toggleFavourite(serverKey{"a", "a3"})
	a.serverRowsRev++ // a favourite added in the list joins the group at its next change
	a.refreshUI()
	tt.Advance(time.Second)
	dragServer(t, a, tt, "favourite b1", "a2", true) // where it is, as far as its group goes
	dragServer(t, a, tt, "My Servers", "a1", false)
	if len(d.moves) != 0 || len(a.favouriteOrder) != 0 || shownFavourites(a) != "a2 a3 b1" {
		t.Fatalf("moves %q, favourites %s, order %q", d.moves, shownFavourites(a), a.favouriteOrder)
	}
	tray := a.trayMenuState()
	dragServer(t, a, tt, "a3", "a1", false)
	a.serversList.ScrollTo(0, s.Start)
	tt.Advance(time.Second)
	rows := serverRows(a, tt)
	if shownFavourites(a) != "a3 a2 b1" || rows["favourite a3"].Y >= rows["favourite a2"].Y || a.trayMenuState() == tray {
		t.Fatalf("favourites %s, rows %v", shownFavourites(a), rows)
	}
}

// A favourite is dragged among the favourites, whatever their subscriptions. The order is
// the app's own: it is kept with the stars, and the subscriptions keep theirs.
func TestDraggingAFavourite(t *testing.T) {
	a, d, tt := orderedServers(t)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.toggleFavourite(serverKey{"a", "a3"})
	a.serverRowsRev++
	a.refreshUI()
	tt.Advance(time.Second)
	servers, active := shownServers(a), a.status.ActiveConfigId
	for _, tc := range []struct {
		row, to string
		after   bool
		want    string
	}{
		{"favourite b1", "favourite a2", false, "b1 a2 a3"},
		{"favourite a2", "favourite a3", true, "b1 a3 a2"},
		{"favourite b1", "a2", true, "a3 a2 b1"}, // as far as its group goes
		{"favourite b1", "Favourites", false, "b1 a3 a2"},
		{"favourite a3", "favourite a3", true, "b1 a3 a2"},
	} {
		tray := a.trayMenuState()
		was := shownFavourites(a)
		dragServer(t, a, tt, tc.row, tc.to, tc.after)
		if shownFavourites(a) != tc.want || (a.trayMenuState() == tray) != (was == tc.want) {
			t.Fatalf("%s to %s: favourites %s, want %s", tc.row, tc.to, shownFavourites(a), tc.want)
		}
	}
	a.serversList.ScrollTo(0, s.Start)
	tt.Advance(time.Second)
	rows := serverRows(a, tt)
	if !(rows["favourite b1"].Y < rows["favourite a3"].Y && rows["favourite a3"].Y < rows["favourite a2"].Y && rows["favourite a2"].Y < rows["Alpha"].Y) {
		t.Fatalf("the list doesn't show the order: %v", rows)
	}
	if len(d.moves) != 0 || shownServers(a) != servers || a.status.ActiveConfigId != active || len(a.notices) != 0 {
		t.Fatalf("moves %q, servers %s, notices %q", d.moves, shownServers(a), a.notices)
	}
	// Their subscription's order no longer matters.
	dragServer(t, a, tt, "a2", "a1", false)
	if strings.Join(d.moves, " ") != "a:a2>a1" || shownFavourites(a) != "b1 a3 a2" {
		t.Fatalf("moves %q, favourites %s", d.moves, shownFavourites(a))
	}
	// Starred later, a server goes last; one unstarred by mistake is back at its place.
	a.toggleFavourite(serverKey{"a", "a1"})
	a.toggleFavourite(serverKey{"a", "a3"})
	if shownFavourites(a) != "b1 a2 a1" {
		t.Fatalf("favourites %s", shownFavourites(a))
	}
	a.toggleFavourite(serverKey{"a", "a3"})
	a.toggleFavourite(serverKey{"a", "a2"})
	if shownFavourites(a) != "b1 a3 a1" {
		t.Fatalf("favourites %s", shownFavourites(a))
	}
	next := newTestApp(d.fakeDaemon)
	next.guiSettingsFile = a.guiSettingsFile
	next.loadGUISettings()
	if shownFavourites(next) != "b1 a3 a1" || slices.Contains(next.favouriteOrder, "a/a2") {
		t.Fatalf("the next launch shows %s, order %q", shownFavourites(next), next.favouriteOrder)
	}
	// A server that comes back from its provider with another ID keeps its place, and one
	// whose subscription can't be read has it again after.
	d.configs["a"] = slices.Clone(d.configs["a"])
	for i, c := range d.configs["a"] {
		if c.Id == "a3" {
			d.configs["a"][i] = &pb.SubscriptionConfig{Id: "a9", Name: c.Name, Protocol: c.Protocol}
		}
	}
	a.refreshLists()
	if shownFavourites(a) != "b1 a9 a1" {
		t.Fatalf("after the refresh: %s", shownFavourites(a))
	}
	subs := d.subs
	d.subs, d.failedSubs = d.subs[:2], []string{"b"}
	a.refreshLists()
	a.moveFavourite(a.favouriteServers(), 1, 0)
	if shownFavourites(a) != "a1 a9" {
		t.Fatalf("without Beta: %s", shownFavourites(a))
	}
	d.subs, d.failedSubs = subs, nil
	a.refreshLists()
	if shownFavourites(a) != "b1 a1 a9" {
		t.Fatalf("with Beta again: %s", shownFavourites(a))
	}
}

// Favourites need nothing of the daemon to be moved.
func TestFavouritesAreDraggedWithAnOlderDaemon(t *testing.T) {
	a, d, tt := orderedServers(t)
	a.d = d.fakeDaemon
	a.refreshLists()
	tt.Advance(time.Second)
	if a.movableServers {
		t.Fatal("the daemon moves servers")
	}
	dragServer(t, a, tt, "favourite b1", "favourite a2", false)
	dragServer(t, a, tt, "a4", "a3", false)
	if shownFavourites(a) != "b1 a2" || len(d.moves) != 0 || !strings.Contains(shownServers(a), "a3 a4") {
		t.Fatalf("favourites %s, servers %s, moves %q", shownFavourites(a), shownServers(a), d.moves)
	}
}

func TestServersAreNotDraggedWhenNotAllAreListed(t *testing.T) {
	a, d, tt := orderedServers(t)
	a.query = "node"
	a.refreshUI()
	tt.Advance(time.Second)
	dragServer(t, a, tt, "a3", "a1", false)
	if len(d.moves) != 0 {
		t.Fatalf("under a search: %q", d.moves)
	}
	a.query = ""
	a.toggleGroupCollapse("b") // the server in use stays in sight
	a.refreshUI()
	tt.Advance(time.Second)
	dragServer(t, a, tt, "b2", "m1", false)
	if len(d.moves) != 0 {
		t.Fatalf("in a folded group: %q", d.moves)
	}
	dragServer(t, a, tt, "a3", "a1", false)
	if strings.Join(d.moves, " ") != "a:a3>a1" {
		t.Fatalf("beside a folded group: %q", d.moves)
	}
}

func TestAServerRowStillOpensItsMenuAndSelects(t *testing.T) {
	a, d, tt := orderedServers(t)
	at := serverRows(a, tt)["a3"].Center()
	tt.RightClickAt(at)
	tt.Advance(time.Second)
	if !a.menu.open || a.menu.configKey != (serverKey{"a", "a3"}) || abs32(a.menu.x-at.X) > 1 || abs32(a.menu.y-at.Y) > 1 {
		t.Fatalf("menu = %+v, pressed at %v", a.menu, at)
	}
	for _, text := range tt.Texts() {
		if strings.Contains(text, "Move") {
			t.Fatalf("the menu moves servers: %q", text)
		}
	}
	a.closeMenu()
	tt.Advance(time.Second)
	tt.RightClickAt(serverRows(a, tt)["Alpha"].Center())
	if a.menu.open {
		t.Fatal("a header opened a menu")
	}
	tt.ClickAt(at)
	if !d.called("select a/a3") {
		t.Fatalf("a click didn't select: %q", d.calls)
	}
}

func TestServerMoveShowsBeforeTheDaemonAnswers(t *testing.T) {
	a, d, tt := orderedServers(t)
	release := held(a)
	dragServer(t, a, tt, "a4", "a1", false)
	dragServer(t, a, tt, "a3", "a4", false)
	dragServer(t, a, tt, "b3", "b1", false)
	const want = "a3 a4 a1 a2 m1 m2 b3 b1 b2"
	if shownServers(a) != want || len(d.moves) != 0 {
		t.Fatalf("servers = %s, sent %q", shownServers(a), d.moves)
	}
	// A list the daemon gave before it had the moves doesn't undo them on screen, and what
	// it has new is shown.
	a.async = func(fn func()) { fn() }
	d.configs["a"] = append(slices.Clone(d.configs["a"]), &pb.SubscriptionConfig{Id: "a5", Name: "Node a5"})
	a.refreshLists()
	if shownServers(a) != "a3 a4 a1 a2 a5 m1 m2 b3 b1 b2" {
		t.Fatalf("a refresh showed %s", shownServers(a))
	}
	release()
	if want := []string{"a:a4>a1", "a:a3>a4", "b:b3>b1"}; !reflect.DeepEqual(d.moves, want) {
		t.Fatalf("moves = %q, want %q", d.moves, want)
	}
	a.refreshLists()
	if shownServers(a) != "a3 a4 a1 a2 a5 m1 m2 b3 b1 b2" || len(a.serverOrders) != 0 {
		t.Fatalf("settled on %s, still waiting for %v", shownServers(a), a.serverOrders)
	}
}

func TestRefusedServerMoveGoesBackAndReloads(t *testing.T) {
	a, d, tt := orderedServers(t)
	release := held(a)
	dragServer(t, a, tt, "a4", "a2", false)
	if shownServers(a) != "a1 a4 a2 a3 m1 m2 b1 b2 b3" {
		t.Fatalf("before the daemon answered: %s", shownServers(a))
	}
	d.refuse = status.Error(codes.NotFound, `move servers of "Alpha": "a2" to move before: not found`)
	d.configs["a"] = slices.Delete(slices.Clone(d.configs["a"]), 1, 2) // a refresh dropped a2
	release()
	if shownServers(a) != "a1 a3 a4 m1 m2 b1 b2 b3" || !reflect.DeepEqual(a.notices, []string{"Couldn't move the server. The list has changed. Try again."}) {
		t.Fatalf("servers = %s, notices %q", shownServers(a), a.notices)
	}
	// The subscription itself may be the one that is gone.
	a.notices = nil
	release = held(a)
	tt.Advance(time.Second)
	dragServer(t, a, tt, "a4", "a1", false)
	d.subs = d.subs[1:]
	a.async = func(fn func()) { fn() }
	a.refreshLists()
	release()
	if shownServers(a) != "m1 m2 b1 b2 b3" || len(a.notices) != 1 {
		t.Fatalf("servers = %s, notices %q", shownServers(a), a.notices)
	}
}

func TestOlderDaemonListsServersWithoutMoves(t *testing.T) {
	a, d, tt := orderedServers(t)
	d.refuse = status.Error(codes.Unimplemented, "unknown method MoveConfigs")
	a.d = d.fakeDaemon // what it lists from now on
	send := a.serverOrder("a").send
	a.serverOrder("a").send = func(ctx context.Context, m orderMove) error {
		a.d = d
		defer func() { a.d = d.fakeDaemon }()
		return send(ctx, m)
	}
	dragServer(t, a, tt, "a4", "a1", false)
	if a.movableServers || len(d.moves) != 1 || len(a.notices) != 0 {
		t.Fatalf("movable %v, moves %q, notices %q", a.movableServers, d.moves, a.notices)
	}
	// It lists My Servers first, as it always did.
	if shownServers(a) != "m1 m2 a1 a2 a3 a4 b1 b2 b3" || len(a.serverItems) != 9+2+4 {
		t.Fatalf("servers = %s, %d rows", shownServers(a), len(a.serverItems))
	}
	dragServer(t, a, tt, "a4", "a1", false)
	if len(d.moves) != 1 {
		t.Fatalf("moves = %q", d.moves)
	}
}

// The page of a subscription lists its servers too, and has the way back to the provider's
// order while there is another.
func TestSubscriptionPageReordersAndResets(t *testing.T) {
	a, d, tt := orderedServers(t)
	d.subs[0].Skipped = nil
	const reset = "Reset to the provider's order"
	a.openSubscription("a")
	tt.Frame()
	tt.Advance(time.Second)
	if _, ok := tt.Find(reset); ok {
		t.Fatal("a reset is offered with nothing to reset")
	}
	dragOnto(t, tt, "Use Node a4", "Use Node a1", false)
	if strings.Join(d.moves, " ") != "a:a4>a1" || shownServers(a) != "a4 a1 a2 a3 m1 m2 b1 b2 b3" || a.path != subscriptionDetailsPath {
		t.Fatalf("moves %q, servers %s, page %s", d.moves, shownServers(a), a.path)
	}
	if rectOf(t, tt, "Use Node a4").Y >= rectOf(t, tt, "Use Node a1").Y {
		t.Fatal("the page doesn't show the order")
	}
	if button, last := rectOf(t, tt, reset), rectOf(t, tt, "Use Node a3"); button.Y < last.Y+last.H {
		t.Fatalf("the reset is at %v, not after the last server at %v", button, last)
	}
	d.refuse = status.Error(codes.Unavailable, "gone")
	click(t, tt, reset)
	if a.subscriptionPage.err == "" || a.subscriptionPage.busy || shownServers(a) != "a4 a1 a2 a3 m1 m2 b1 b2 b3" {
		t.Fatalf("a failed reset: %q, servers %s", a.subscriptionPage.err, shownServers(a))
	}
	d.refuse = nil
	click(t, tt, reset)
	if shownServers(a) != "a1 a2 a3 a4 m1 m2 b1 b2 b3" || a.subscriptionPage.err != "" || a.path != subscriptionDetailsPath {
		t.Fatalf("servers = %s, error %q", shownServers(a), a.subscriptionPage.err)
	}
	if _, ok := tt.Find(reset); ok {
		t.Fatal("a reset is still offered")
	}
	if !tt.HasText("Order reset") {
		t.Fatalf("nothing says it was reset: %q", a.notices)
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	tt.Advance(1300 * time.Millisecond)
	if tt.HasText("Order reset") || len(a.notices) != 0 {
		t.Fatalf("the confirmation stays: %q", a.notices)
	}
}

// A provider that doesn't answer keeps a refresh going for a minute and more. The order can be
// reset meanwhile: a click that did nothing looked like a broken button.
func TestResetDuringARefresh(t *testing.T) {
	a, d, tt := orderedServers(t)
	a.openSubscription("a")
	tt.Frame()
	a.moveOrder(a.serverOrder("a"), orderMove{[]string{"a4"}, "a1"})
	tt.Frame()
	async := a.async
	var refresh func()
	a.async = func(fn func()) { refresh = fn }
	a.refreshSubscription("a")
	a.async = async
	tt.Frame()
	click(t, tt, "Reset to the provider's order")
	if want := []string{"a:a4>a1", "a:reset"}; !slices.Equal(d.moves, want) || !a.subscriptionRefreshing["a"] {
		t.Fatalf("sent %q, want %q; refreshing %v", d.moves, want, a.subscriptionRefreshing)
	}
	if want := "a1 a2 a3 a4 m1 m2 b1 b2 b3"; shownServers(a) != want || a.subscriptionPage.busy || refresh == nil {
		t.Fatalf("servers = %s, want %s", shownServers(a), want)
	}
}

// A reset that fails during a refresh stays on the page, whatever the refresh then says.
func TestAResetErrorOutlivesARefresh(t *testing.T) {
	for _, answer := range []error{nil, errFake} {
		a, d, tt := orderedServers(t)
		a.openSubscription("a")
		tt.Frame()
		a.moveOrder(a.serverOrder("a"), orderMove{[]string{"a4"}, "a1"})
		a.subscriptionPage.refreshFailed, a.subscriptionPage.err = true, "An older refresh failed."
		a.subscriptionRefreshing = map[string]bool{"a": true}
		d.refuse, d.refuseReset = errFake, errFake
		a.subscriptionAction("reset-order", nil)
		said := a.subscriptionPage.err
		if said == "" || a.subscriptionPage.refreshFailed {
			t.Fatalf("the page says %q, as a failed refresh: %v", said, a.subscriptionPage.refreshFailed)
		}
		if hint := a.refreshAnswered("a", answer); a.subscriptionPage.err != said || (hint != "") != (answer != nil) {
			t.Fatalf("after a refresh (%v) the page says %q, not %q; left to tell: %q", answer, a.subscriptionPage.err, said, hint)
		}
	}
}

// The reset ends the list, as the fastest server's button does on the main page: a long list
// starts with its servers, and shows all of it when scrolled down.
func TestResetEndsALongList(t *testing.T) {
	a := newTestApp(ukServers())
	s := a.subscriptions.subscriptions[0]
	s.Configs = append(s.Configs, manyConfigs(20)...)
	s.CustomConfigOrder = true
	a.openSubscription("s1")
	tt := newTestUI(a.view, panelWidth, 560)
	tt.Frame()
	tt.Advance(time.Second)
	if _, ok := tt.Find("Reset to the provider's order"); ok {
		t.Fatal("the reset is there before the end of the list")
	}
	a.subscriptionNodes.ScrollToEnd()
	tt.Advance(time.Second)
	list, line := rectOf(t, tt, "Subscription servers"), rectOf(t, tt, "You arranged these servers yourself")
	if button := rectOf(t, tt, "Reset to the provider's order"); button.Y < list.Y || line.Y < button.Y+button.H || line.Y+line.H > list.Y+list.H {
		t.Fatalf("button %v and line %v aren't inside the list %v", button, line, list)
	}
}

// A drag made while a reset is on its way waits for its answer: the daemon would else be free
// to make the move first, and then undo it.
func TestAServerMoveWaitsForAReset(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		refused    error
	}{
		{"reset", "a1 a3 a2 a4 m1 m2 b1 b2 b3", nil},
		{"refused", "a2 a4 a1 a3 m1 m2 b1 b2 b3", status.Error(codes.Unavailable, "gone")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, d, _ := orderedServers(t)
			a.openSubscription("a")
			a.moveOrder(a.serverOrder("a"), orderMove{[]string{"a4"}, "a1"})
			d.refuseReset = tc.refused
			var queue []func()
			a.async = func(fn func()) { queue = append(queue, fn) }
			a.subscriptionAction("reset-order", nil)
			// A list that comes meanwhile doesn't end the wait.
			a.async = func(fn func()) { fn() }
			a.refreshLists()
			a.async = func(fn func()) { queue = append(queue, fn) }
			a.moveOrder(a.serverOrder("a"), orderMove{[]string{"a2"}, "a4"})
			if shownServers(a) != "a2 a4 a1 a3 m1 m2 b1 b2 b3" {
				t.Fatalf("before the daemon answered: %s", shownServers(a))
			}
			// Calls on their way at once reach the daemon in any order; this is the worst one.
			for len(queue) > 0 {
				last := len(queue) - 1
				fn := queue[last]
				queue = queue[:last]
				fn()
			}
			if want := []string{"a:a4>a1", "a:reset", "a:a2>a4"}; !slices.Equal(d.moves, want) {
				t.Fatalf("sent %q, want %q", d.moves, want)
			}
			if shownServers(a) != tc.want || len(a.serverOrders) != 0 {
				t.Fatalf("servers = %s, want %s; still waiting for %v", shownServers(a), tc.want, a.serverOrders)
			}
		})
	}
}

// A reset asked for while servers move comes after the move on its way, takes the place of
// those that wait, and goes before the ones made after it.
func TestAResetWaitsForAServerMove(t *testing.T) {
	for _, gone := range []bool{false, true} {
		a, d, tt := orderedServers(t)
		a.openSubscription("a")
		tt.Frame()
		tt.Advance(time.Second)
		dragOnto(t, tt, "Use Node a4", "Use Node a1", false)
		release := held(a)
		dragOnto(t, tt, "Use Node a3", "Use Node a4", false)
		dragOnto(t, tt, "Use Node a2", "Use Node a3", false)
		click(t, tt, "Reset to the provider's order")
		if !a.subscriptionPage.busy || len(d.moves) != 1 {
			t.Fatalf("the reset was ignored, or didn't wait: sent %q", d.moves)
		}
		a.moveOrder(a.serverOrder("a"), orderMove{[]string{"a2"}, "a1"})
		want := "a2 a1 a3 a4 m1 m2 b1 b2 b3"
		if gone { // the move on its way is refused, which no longer matters
			for _, servers := range []map[string][]*pb.SubscriptionConfig{d.configs, d.provider} {
				servers["a"] = slices.DeleteFunc(slices.Clone(servers["a"]), func(c *pb.SubscriptionConfig) bool { return c.Id == "a3" })
			}
			want = "a2 a1 a4 m1 m2 b1 b2 b3"
		}
		release()
		if want := []string{"a:a4>a1", "a:a3>a4", "a:reset", "a:a2>a1"}; !slices.Equal(d.moves, want) {
			t.Fatalf("sent %q, want %q", d.moves, want)
		}
		if shownServers(a) != want || a.subscriptionPage.busy || !slices.Equal(a.notices, []string{"Order reset"}) || len(a.serverOrders) != 0 {
			t.Fatalf("servers = %s, want %s; notices %q, still waiting for %v", shownServers(a), want, a.notices, a.serverOrders)
		}
	}
}

// Thousands of servers make the rows on screen and no more, a drag builds nothing, and the
// drop leaves the list where it was scrolled to.
func TestManyServersStayCheapToDrag(t *testing.T) {
	const n = 5000
	a, d, tt := orderedServers(t)
	d.configs["a"] = manyConfigs(n)
	a.refreshLists()
	a.serversList.ScrollTo(2000, s.Start)
	tt.Advance(time.Second)
	first, last := a.serversList.Visible()
	if first < 1900 || last-first > 24 {
		t.Fatalf("rows %d to %d are made", first, last)
	}
	id := func(row int) string { return a.serverItems[row].srv.key.cfg[1:] }
	list, rows := a.serversList.list, serverRows(a, tt)
	for rows["x"+id(first)].H < 30 { // made above the ones in sight, or cut by the edge
		first++
	}
	from, to := "x"+id(first+4), "x"+id(first+2)
	tt.Press(rows[from].Center(), 0)
	for i := range 20 {
		tt.MoveTo(ui.Point{X: rows[from].Center().X, Y: rows[from].Center().Y - float32(i)})
		tt.Frame()
	}
	drop := ui.Point{X: rows[from].Center().X, Y: rows[to].Y + 2}
	tt.MoveTo(drop)
	if a.serversList.list != list {
		t.Fatal("the drag built the list anew")
	}
	tt.Release(drop)
	tt.Advance(time.Second)
	if want := []string{"a:" + from + ">" + to}; !reflect.DeepEqual(d.moves, want) || len(a.subscriptions.servers) != n+5 {
		t.Fatalf("moves = %q, want %q", d.moves, want)
	}
	if now := serverRows(a, tt); abs32(now[from].Y-rows[to].Y) > 1 {
		t.Fatalf("the list was scrolled: %s is at %v, not %v", from, now[from], rows[to])
	}
}

// A server of the person's own can be deleted while moves that name it wait for the daemon,
// as a rule can. Its row stays until the daemon has answered, so a move may also begin then.
func TestDeletingAServerThatMovesName(t *testing.T) {
	for _, tc := range []struct {
		name       string
		movesFirst bool
		refused    error
		order      string
		moves      []string
	}{
		{"moved, then deleted", true, nil, "m4 m3 m1", []string{"my:m4>m2", "my:m4>m3", "my:m1>"}},
		{"deleted, then moved", false, nil, "m4 m3 m1", []string{"my:m4>m2", "my:m4>m3", "my:m1>"}},
		{"moved, then refused", true, errFake, "m4 m3 m1 m2", []string{"my:m4>m2", "my:m2>", "my:m1>m2"}},
		{"refused, moved meanwhile", false, errFake, "m4 m3 m1 m2", []string{"my:m4>m2", "my:m2>", "my:m1>m2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, d, _ := orderedServers(t)
			for _, id := range []string{"m3", "m4"} {
				d.configs["my"] = append(d.configs["my"], &pb.SubscriptionConfig{Id: id, Name: "Node " + id, Protocol: "vless"})
			}
			a.refreshLists()
			d.refuseRemove = tc.refused
			release := func() {}
			move := func() {
				release = held(a)
				a.moveOrder(a.serverOrder("my"), orderMove{[]string{"m4"}, "m2"})
				a.moveOrder(a.serverOrder("my"), orderMove{[]string{"m2"}, ""})
				a.moveOrder(a.serverOrder("my"), orderMove{[]string{"m1"}, "m2"})
			}
			if tc.movesFirst {
				move()
			}
			var remove, answer func()
			async := a.async
			a.async = func(fn func()) { remove = fn }
			a.deleteServer(serverKey{"my", "m2"})
			a.async = async
			if !tc.movesFirst {
				a.refreshLists() // read before the daemon removes it
				move()
			}
			// The daemon removes it before it gets the first move, and says so after.
			post := a.post
			a.post = func(fn func()) { answer = fn }
			remove()
			a.post = post
			release()
			if len(a.notices) != 0 {
				t.Fatalf("before the answer: %q", a.notices)
			}
			answer()
			release()
			a.async = func(fn func()) { fn() }
			a.refreshLists()
			if want := "a1 a2 a3 a4 " + tc.order + " b1 b2 b3"; !reflect.DeepEqual(d.moves, tc.moves) || shownServers(a) != want || strings.Join(configIDs(d.configs["my"]), " ") != tc.order {
				t.Fatalf("moves %q, shown %s, the daemon has %q", d.moves, shownServers(a), configIDs(d.configs["my"]))
			}
			if (len(a.notices) != 0) != (tc.refused != nil) || len(a.serverOrders) != 0 {
				t.Fatalf("notices %q, still waiting for %v", a.notices, a.serverOrders)
			}
		})
	}
}

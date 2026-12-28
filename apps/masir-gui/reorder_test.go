package main

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// orderDaemon keeps the order of subscriptions, as the daemon does since MoveSubscriptions.
type orderDaemon struct {
	*fakeDaemon
	refuse error
	moves  []string // "ids>before"
}

func (d *orderDaemon) ListSubscriptions(ctx context.Context, r *pb.ListSubscriptionsRequest, o ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	res, err := d.fakeDaemon.ListSubscriptions(ctx, r, o...)
	res.SupportsMovingSubscriptions, res.SupportsLocalConfigs = true, true
	return res, err
}

func (d *orderDaemon) MoveSubscriptions(_ context.Context, r *pb.MoveSubscriptionsRequest, _ ...grpc.CallOption) (*pb.MoveSubscriptionsResponse, error) {
	d.moves = append(d.moves, strings.Join(r.Ids, ",")+">"+r.BeforeId)
	if d.refuse != nil {
		return nil, d.refuse
	}
	order := orderMove{r.Ids, r.BeforeId}.apply(subscriptionIDs(d.subs))
	d.subs = arrange(d.subs, order, (*pb.Subscription).GetId)
	return &pb.MoveSubscriptionsResponse{}, nil
}

// orderedApp has the subscriptions Alpha, Beta, My Servers and Gamma, in that order.
func orderedApp(t *testing.T) (*app, *orderDaemon) {
	t.Helper()
	f := ukServers()
	f.subs, f.configs = nil, map[string][]*pb.SubscriptionConfig{}
	for _, name := range []string{"Alpha", "Beta", "My Servers", "Gamma"} {
		id := strings.ToLower(strings.Fields(name)[0])
		f.subs = append(f.subs, &pb.Subscription{Id: id, Name: name, Url: "https://" + id + ".example/sub", ConfigCount: 1, Local: id == "my"})
		f.configs[id] = []*pb.SubscriptionConfig{{Id: "c", Name: name + " server", Protocol: "vless"}}
	}
	f.status.ActiveSubscriptionId, f.status.ActiveConfigId = "beta", "c"
	d := &orderDaemon{fakeDaemon: f}
	a := newTestApp(f)
	a.d = d
	a.refreshLists()
	a.refreshUI()
	return a, d
}

func shownOrder(a *app) string {
	return strings.Join(subscriptionIDs(a.subscriptions.subscriptions), " ")
}

func groupOrder(a *app) string {
	var ids []string
	for _, g := range orderedGroups(a.subscriptions.servers) {
		ids = append(ids, g.id)
	}
	return strings.Join(ids, " ")
}

func rectOf(t *testing.T, tt *ui.Tester, label string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(label)
	if !ok {
		t.Fatalf("%q isn't shown: %q", label, tt.Texts())
	}
	return r
}

func click(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
}

func openSubscriptions(a *app) *ui.Tester {
	tt := tester(a)
	a.openPage(subscriptionsPath)
	tt.Frame()
	tt.Advance(time.Second)
	return tt
}

func TestStepMove(t *testing.T) {
	order := []string{"a", "b", "c", "d"}
	for _, tc := range []struct {
		id   string
		step moveStep
		want string // empty: the item does nothing
	}{
		{"a", moveTop, ""}, {"a", moveUp, ""}, {"a", moveDown, "b a c d"}, {"a", moveBottom, "b c d a"},
		{"b", moveTop, "b a c d"}, {"b", moveUp, "b a c d"}, {"c", moveUp, "a c b d"}, {"c", moveTop, "c a b d"},
		{"c", moveDown, "a b d c"}, {"c", moveBottom, "a b d c"},
		{"d", moveDown, ""}, {"d", moveBottom, ""}, {"d", moveUp, "a b d c"}, {"gone", moveTop, ""},
	} {
		m, ok := stepMove(order, tc.id, tc.step)
		if ok != (tc.want != "") {
			t.Errorf("%s step %d: ok = %v", tc.id, tc.step, ok)
		} else if got := strings.Join(m.apply(order), " "); ok && got != tc.want {
			t.Errorf("%s step %d = %s, want %s", tc.id, tc.step, got, tc.want)
		}
	}
	if _, ok := stepMove([]string{"only"}, "only", moveBottom); ok {
		t.Error("a single item can move")
	}
}

func TestDragMove(t *testing.T) {
	order := []string{"a", "b", "c", "d"}
	for _, tc := range []struct {
		rows []int
		to   int
		want string
	}{
		{[]int{0}, 2, "b a c d"}, {[]int{3}, 0, "d a b c"}, {[]int{0}, 4, "b c d a"},
		{[]int{0, 2}, 4, "b d a c"}, {[]int{0, 2}, 2, "b a c d"},
		{[]int{1}, 1, ""}, {[]int{1}, 2, ""}, {[]int{0, 1}, 1, ""}, {[]int{9}, 0, ""}, {nil, 2, ""},
	} {
		m, ok := dragMove(order, tc.rows, tc.to)
		if ok != (tc.want != "") {
			t.Errorf("%v to %d: ok = %v (%v)", tc.rows, tc.to, ok, m)
		} else if got := strings.Join(m.apply(order), " "); ok && got != tc.want {
			t.Errorf("%v to %d = %s, want %s", tc.rows, tc.to, got, tc.want)
		}
	}
	gone := orderMove{ids: []string{"a"}, before: "gone"}
	if got := gone.apply(order); !slices.Equal(got, order) {
		t.Errorf("a move next to an item that is gone = %v", got)
	}
}

func TestDraggingASubscriptionReordersEverything(t *testing.T) {
	a, d := orderedApp(t)
	if !a.isFavourite(serverKey{"gamma", "c"}) {
		a.toggleFavourite(serverKey{"gamma", "c"})
	}
	active, _ := a.activeKey()
	stars := len(a.favouriteServers())
	tt := openSubscriptions(a)
	from, to := rectOf(t, tt, "Open Gamma"), rectOf(t, tt, "Open Alpha")
	tt.Drag(from.Center(), ui.Point{X: to.X + to.W/2, Y: to.Y + 3})
	tt.Advance(time.Second)

	const want = "gamma alpha beta my"
	if shownOrder(a) != want || groupOrder(a) != want {
		t.Fatalf("subscriptions %s, server groups %s; want %s", shownOrder(a), groupOrder(a), want)
	}
	if !reflect.DeepEqual(d.moves, []string{"gamma>alpha"}) {
		t.Fatalf("moves = %q", d.moves)
	}
	if a.path != subscriptionsPath {
		t.Fatalf("the drag opened %s", a.path)
	}
	if rectOf(t, tt, "Open Gamma").Y >= rectOf(t, tt, "Open Alpha").Y {
		t.Fatal("the page doesn't show the new order")
	}
	if now, _ := a.activeKey(); now != active || len(a.favouriteServers()) != stars || !a.isFavourite(serverKey{"gamma", "c"}) {
		t.Fatal("the move changed the selection or a favourite")
	}
	if d.called("select beta/c") || len(a.notices) != 0 {
		t.Fatalf("calls %q, notices %+v", d.calls, a.notices)
	}
	a.toggle(sectionServers)
	a.mainServerModel.update(a, "", active, true, &a.mainServerFolds)
	var groups []string
	for _, it := range a.mainServerModel.items {
		if it.group != nil {
			groups = append(groups, it.group.name)
		}
	}
	if !reflect.DeepEqual(groups, []string{"Favourites", "Gamma", "Alpha", "Beta", "My Servers"}) {
		t.Fatalf("server groups = %q", groups)
	}
}

func TestSubscriptionMenuMovesWithoutADrag(t *testing.T) {
	a, d := orderedApp(t)
	tt := openSubscriptions(a)
	if err := tt.RightClick("Open Beta"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.menu.sub != "beta" || a.path != subscriptionsPath {
		t.Fatalf("menu = %+v on %s", a.menu, a.path)
	}
	click(t, tt, "Move Up")
	if shownOrder(a) != "beta alpha my gamma" || a.menu.open {
		t.Fatalf("order = %s, menu open %v", shownOrder(a), a.menu.open)
	}

	// Beta is first now, so the items that would do nothing are disabled.
	click(t, tt, "Move Beta")
	click(t, tt, "Move to Top")
	if len(d.moves) != 1 || !a.menu.open {
		t.Fatalf("a disabled item did something: %q, open %v", d.moves, a.menu.open)
	}
	click(t, tt, "Move to Bottom")
	if shownOrder(a) != "alpha my gamma beta" {
		t.Fatalf("order = %s", shownOrder(a))
	}
	click(t, tt, "Move My Servers")
	click(t, tt, "Move Down")
	if shownOrder(a) != "alpha gamma my beta" || groupOrder(a) != "alpha gamma my beta" {
		t.Fatalf("My Servers didn't move: %s", shownOrder(a))
	}
	if want := []string{"beta>alpha", "beta>", "my>beta"}; !reflect.DeepEqual(d.moves, want) {
		t.Fatalf("moves = %q, want %q", d.moves, want)
	}
}

func TestSubscriptionMenuWorksFromTheKeyboard(t *testing.T) {
	a, d := orderedApp(t)
	tt := openSubscriptions(a)
	if err := tt.Focus("Move Alpha"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Shift, ui.KeyF10)
	tt.Advance(time.Second)
	if !a.menu.open || a.menu.sub != "alpha" || !tt.Focused("Move Down") {
		t.Fatalf("open %v; the first item that does something has no focus", a.menu.open)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	if a.menu.open || a.path != subscriptionsPath {
		t.Fatalf("Escape left the menu open=%v on %s", a.menu.open, a.path)
	}
	if err := tt.Focus("Move Alpha"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Advance(time.Second)
	tt.Key(0, ui.KeyEnter)
	tt.Advance(time.Second)
	if !reflect.DeepEqual(d.moves, []string{"alpha>my"}) {
		t.Fatalf("moves = %q", d.moves)
	}
}

func TestMoveShowsBeforeTheDaemonAnswers(t *testing.T) {
	a, d := orderedApp(t)
	release := held(a)
	a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"gamma"}, "alpha"})
	a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"beta"}, "gamma"})
	const want = "beta gamma alpha my"
	if shownOrder(a) != want || len(d.moves) != 0 {
		t.Fatalf("order = %s, sent %q", shownOrder(a), d.moves)
	}
	// A list the daemon gave before it had the moves doesn't undo them on screen.
	a.async = func(fn func()) { fn() }
	a.refreshLists()
	if shownOrder(a) != want || groupOrder(a) != want {
		t.Fatalf("a refresh showed %s", shownOrder(a))
	}
	release()
	if want := []string{"gamma>alpha", "beta>gamma"}; !reflect.DeepEqual(d.moves, want) {
		t.Fatalf("moves = %q, want %q", d.moves, want)
	}
	if shownOrder(a) != want || len(a.subscriptionOrder.pending) != 0 || strings.Join(subscriptionIDs(d.subs), " ") != want {
		t.Fatalf("settled on %s, pending %v", shownOrder(a), a.subscriptionOrder.pending)
	}
}

func TestRefusedMoveGoesBackAndReloads(t *testing.T) {
	a, d := orderedApp(t)
	release := held(a)
	a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"gamma"}, "beta"})
	a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"gamma"}, "alpha"})
	// Another client removed Beta meanwhile.
	d.refuse = status.Error(codes.NotFound, `move subscriptions: "beta" to move before: not found`)
	d.subs = slices.Delete(d.subs, 1, 2)
	release()
	if len(d.moves) != 1 {
		t.Fatalf("a move made on the refused order was sent: %q", d.moves)
	}
	if shownOrder(a) != "alpha my gamma" || groupOrder(a) != "alpha my gamma" {
		t.Fatalf("order = %s, groups %s", shownOrder(a), groupOrder(a))
	}
	if len(a.notices) != 1 || a.notices[0] != "Couldn't move the subscription. The list has changed. Try again." {
		t.Fatalf("notices = %+v", a.notices)
	}
}

// An app that finds itself beside an older daemon lists everything and offers no move.
func TestOlderDaemonListsWithoutMoves(t *testing.T) {
	a, d := orderedApp(t)
	tt := openSubscriptions(a)
	d.refuse = status.Error(codes.Unimplemented, "unknown method MoveSubscriptions")
	a.d = d.fakeDaemon // what it lists from now on
	send := a.subscriptionOrder.send
	a.subscriptionOrder.send = func(ctx context.Context, m orderMove) error {
		a.d = d
		defer func() { a.d = d.fakeDaemon }()
		return send(ctx, m)
	}
	click(t, tt, "Move Beta")
	click(t, tt, "Move to Top")
	if a.movableSubs || len(a.notices) != 0 {
		t.Fatalf("movable %v, notices %+v", a.movableSubs, a.notices)
	}
	if shownOrder(a) != "my alpha beta gamma" { // My Servers on top, as before
		t.Fatalf("order = %s", shownOrder(a))
	}
	for _, name := range []string{"Open Alpha", "Open Beta", "Open Gamma"} {
		rectOf(t, tt, name)
	}
	if _, ok := tt.Find("Move Beta"); ok {
		t.Fatal("a move is still offered")
	}
	if err := tt.RightClick("Open Beta"); err != nil {
		t.Fatal(err)
	}
	if a.menu.open {
		t.Fatal("the menu still opens")
	}
	from, to := rectOf(t, tt, "Open Gamma"), rectOf(t, tt, "Open Alpha")
	tt.Drag(from.Center(), ui.Point{X: to.X + to.W/2, Y: to.Y + 3})
	if len(d.moves) != 1 {
		t.Fatalf("moves = %q", d.moves)
	}
}

func TestMyServersCardOpensItsServers(t *testing.T) {
	a, _ := orderedApp(t)
	tt := openSubscriptions(a)
	click(t, tt, "Open My Servers")
	if a.path != mainPath || a.open != sectionServers || !tt.HasText("My Servers server") {
		t.Fatalf("path %s, open %v, texts %q", a.path, a.open, tt.Texts())
	}
}

// The move button is as easy to hit as the refresh button beside it, and the menu fits its
// longest item.
func TestMoveMenuLayout(t *testing.T) {
	a, _ := orderedApp(t)
	tt := openSubscriptions(a)
	move, refresh := rectOf(t, tt, "Move Alpha"), rectOf(t, tt, "Refresh Alpha")
	if move.W != refresh.W || move.H != refresh.H || move.Center().Y != refresh.Center().Y || move.X+move.W > refresh.X {
		t.Fatalf("move %+v, refresh %+v", move, refresh)
	}
	click(t, tt, "Move Gamma")
	if tt.Focused("Move to Top") {
		t.Fatal("a mouse click left a focus ring in the menu")
	}
	first, last := rectOf(t, tt, "Move to Top"), rectOf(t, tt, "Move to Bottom")
	if first.H != menuRowHeight || last.H != menuRowHeight || first.X < 0 || last.X+last.W > panelWidth || last.Y+last.H > a.restHeight() {
		t.Fatalf("first %+v, last %+v in a panel of %v", first, last, a.restHeight())
	}
}

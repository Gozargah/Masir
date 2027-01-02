package main

import (
	"context"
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

// orderDaemon keeps the order of subscriptions, as the daemon does since MoveSubscriptions.
type orderDaemon struct {
	*fakeDaemon
	refuse       error
	refuseRemove error
	moves        []string // "ids>before"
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
	for _, id := range append(slices.Clone(r.Ids), r.BeforeId) {
		if id != "" && !slices.Contains(subscriptionIDs(d.subs), id) {
			return nil, status.Errorf(codes.NotFound, "move subscriptions: %q: not found", id)
		}
	}
	order := orderMove{r.Ids, r.BeforeId}.apply(subscriptionIDs(d.subs))
	d.subs = arrange(d.subs, order, (*pb.Subscription).GetId)
	return &pb.MoveSubscriptionsResponse{}, nil
}

func (d *orderDaemon) RemoveSubscription(_ context.Context, r *pb.RemoveSubscriptionRequest, _ ...grpc.CallOption) (*pb.RemoveSubscriptionResponse, error) {
	if d.refuseRemove != nil {
		return nil, d.refuseRemove
	}
	d.subs = slices.DeleteFunc(slices.Clone(d.subs), func(s *pb.Subscription) bool { return s.Id == r.Id })
	return &pb.RemoveSubscriptionResponse{}, nil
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

// dragOnto drags the row label over the row to, and drops it before that row or after it.
func dragOnto(t *testing.T, tt *ui.Tester, label, to string, after bool) {
	t.Helper()
	target := rectOf(t, tt, to)
	at := ui.Point{X: target.X + target.W/2, Y: target.Y + 3}
	if after {
		at.Y = target.Y + target.H - 3
	}
	tt.Drag(rectOf(t, tt, label).Center(), at)
	tt.Advance(time.Second)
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
	dragOnto(t, tt, "Open Gamma", "Open Alpha", false)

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

// My Servers has a place among the subscriptions, and a row dropped where it was stays.
func TestDraggingMyServersAndDroppingInPlace(t *testing.T) {
	a, d := orderedApp(t)
	tt := openSubscriptions(a)
	dragOnto(t, tt, "Open My Servers", "Open Gamma", true)
	if shownOrder(a) != "alpha beta gamma my" || groupOrder(a) != "alpha beta gamma my" {
		t.Fatalf("order = %s, groups %s", shownOrder(a), groupOrder(a))
	}
	dragOnto(t, tt, "Open Beta", "Open Alpha", true)
	dragOnto(t, tt, "Open Beta", "Open Gamma", false)
	if want := []string{"my>"}; !reflect.DeepEqual(d.moves, want) {
		t.Fatalf("moves = %q, want %q", d.moves, want)
	}
	if err := tt.RightClick("Open Beta"); err != nil {
		t.Fatal(err)
	}
	if a.menu.open || len(tt.Menu()) != 0 {
		t.Fatal("a subscription has a menu to move it with")
	}
}

// The daemon says where My Servers is: first, until somebody moves it. The app adds nothing
// to that, except for a daemon that keeps no order.
func TestMyServersIsWhereTheDaemonPutsIt(t *testing.T) {
	a, d := orderedApp(t)
	a.toggleFavourite(serverKey{"gamma", "c"})
	groups := func() string {
		active, _ := a.activeKey()
		a.mainServerModel.update(a, "", active, true, &a.mainServerFolds)
		var titles []string
		for _, it := range a.mainServerModel.items {
			if it.group != nil {
				titles = append(titles, it.group.name)
			}
		}
		return strings.Join(titles, ", ")
	}
	d.subs = []*pb.Subscription{d.subs[2], d.subs[0], d.subs[1], d.subs[3]}
	a.refreshLists()
	if got := groups(); got != "Favourites, My Servers, Alpha, Beta, Gamma" {
		t.Fatalf("never moved: %s", got)
	}
	dragOnto(t, openSubscriptions(a), "Open My Servers", "Open Alpha", true)
	a.refreshLists()
	a.goBack()
	if got := groups(); got != "Favourites, Alpha, My Servers, Beta, Gamma" {
		t.Fatalf("moved: %s", got)
	}
}

// The rows of a list built anew under a drag are not the ones the drag knows.
func TestDragEndsWithTheListItBeganIn(t *testing.T) {
	a, d := orderedApp(t)
	tt := openSubscriptions(a)
	to := rectOf(t, tt, "Open Alpha")
	drop := ui.Point{X: to.X + to.W/2, Y: to.Y + 3}
	tt.Press(rectOf(t, tt, "Open Gamma").Center(), 0)
	tt.MoveTo(drop)
	tt.Frame()
	d.subs = d.subs[1:] // Alpha is removed by another client
	a.refreshLists()
	tt.Frame()
	tt.Release(drop)
	tt.Advance(time.Second)
	if len(d.moves) != 0 || shownOrder(a) != "beta my gamma" {
		t.Fatalf("moves = %q, order %s", d.moves, shownOrder(a))
	}
	dragOnto(t, tt, "Open Gamma", "Open Beta", false)
	if shownOrder(a) != "gamma beta my" {
		t.Fatalf("the next drag gave %s", shownOrder(a))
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

// A list read before the daemon had a move can come after it confirmed that move, while the
// next one is on its way.
func TestAnOldListDoesntUndoAConfirmedMove(t *testing.T) {
	a, d := orderedApp(t)
	var calls, late []func()
	a.async = func(fn func()) { calls = append(calls, fn) }
	a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"gamma"}, "alpha"})
	a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"my"}, ""})

	queue, post := a.async, a.post
	a.async, a.post = func(fn func()) { fn() }, func(fn func()) { late = append(late, fn) }
	a.refreshLists()
	a.async, a.post = queue, post

	calls[0]() // the first move
	for _, fn := range late {
		fn()
	}
	const want = "gamma alpha beta my"
	if len(d.moves) != 1 || shownOrder(a) != want || groupOrder(a) != want {
		t.Fatalf("after %q the order is %s, groups %s", d.moves, shownOrder(a), groupOrder(a))
	}
	for i := 1; i < len(calls); i++ {
		calls[i]()
	}
	if len(d.moves) != 2 || shownOrder(a) != want || strings.Join(subscriptionIDs(d.subs), " ") != want {
		t.Fatalf("settled on %s after %q", shownOrder(a), d.moves)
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
	dragOnto(t, tt, "Open Beta", "Open Alpha", false)
	if a.movableSubs || len(a.notices) != 0 {
		t.Fatalf("movable %v, notices %+v", a.movableSubs, a.notices)
	}
	if shownOrder(a) != "my alpha beta gamma" { // My Servers on top, as before
		t.Fatalf("order = %s", shownOrder(a))
	}
	for _, name := range []string{"Open Alpha", "Open Beta", "Open Gamma"} {
		rectOf(t, tt, name)
	}
	dragOnto(t, tt, "Open Gamma", "Open Alpha", false)
	if len(d.moves) != 1 {
		t.Fatalf("moves = %q", d.moves)
	}
}

// My Servers alone is still a list of the page, with no provider to refresh. An older daemon
// has no place for it there.
func TestMyServersIsShownWithoutOtherSubscriptions(t *testing.T) {
	const empty = "No subscriptions yet. Add a subscription to import servers."
	a, d := orderedApp(t)
	d.subs = d.subs[2:3]
	a.refreshLists()
	tt := openSubscriptions(a)
	rectOf(t, tt, "Open My Servers")
	if _, refresh := tt.Find("Refresh all subscriptions"); refresh || tt.HasText(empty) {
		t.Fatalf("refresh %v, texts %q", refresh, tt.Texts())
	}
	a.d = d.fakeDaemon
	a.refreshLists()
	tt.Advance(time.Second)
	if _, card := tt.Find("Open My Servers"); card || !tt.HasText(empty) {
		t.Fatalf("beside an older daemon: card %v, texts %q", card, tt.Texts())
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

// MyGo gives a list the ID of one that is gone: built anew twice under a drag, the list
// takes the drop, with rows of the first.
func TestDropIsTakenOnlyByTheListTheDragBeganIn(t *testing.T) {
	built := ui.NewSignal(0)
	var drops []int
	var st listState
	tt := newTestUI(func() {
		ui.Dynamic(func() {
			n := built.Get()
			st.Lifted = liftedRow(paletteFor(), 0)
			st.Reorder = func([]int, int) { drops = append(drops, n) }
			indexedList(&st, 4, func(i int) { ui.Textf("Row %d", i).Style(s.Height(30)) }).Style(s.Height(200))
		})
	}, 200, 300)
	tt.Frame()
	for n := 1; n < 12; n++ {
		from, to := rectOf(t, tt, "Row 3").Center(), rectOf(t, tt, "Row 0").Center()
		to.Y -= 10
		tt.Press(from, 0)
		tt.MoveTo(to)
		tt.Frame()
		for i := range n { // some number of times gives the ID again
			built.Set(n*100 + i)
			tt.Frame()
		}
		tt.Release(to)
		tt.Frame()
	}
	if len(drops) != 0 {
		t.Fatalf("a list took a drag that began in another: %v", drops)
	}
	tt.Drag(rectOf(t, tt, "Row 3").Center(), rectOf(t, tt, "Row 0").Center())
	if len(drops) != 1 {
		t.Fatalf("drops = %v", drops)
	}
}

// A subscription can be removed while moves that name it wait for the daemon, as a rule can.
func TestRemovingASubscriptionThatMovesName(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused error
		order   string
		moves   []string
	}{
		{"removed", nil, "gamma my alpha", []string{"gamma>beta", "gamma>my", "alpha>"}},
		{"refused", errFake, "gamma my alpha beta", []string{"gamma>beta", "beta>", "alpha>beta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, d := orderedApp(t)
			d.refuseRemove = tc.refused
			a.openSubscription("beta")
			var remove, answer func()
			a.async = func(fn func()) { remove = fn }
			a.subscriptionAction("remove", nil)
			release := held(a)
			a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"gamma"}, "beta"})
			a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"beta"}, ""})
			a.moveOrder(&a.subscriptionOrder, orderMove{[]string{"alpha"}, "beta"})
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
			if !reflect.DeepEqual(d.moves, tc.moves) || shownOrder(a) != tc.order || strings.Join(subscriptionIDs(d.subs), " ") != tc.order {
				t.Fatalf("moves %q, shown %s, the daemon has %q", d.moves, shownOrder(a), subscriptionIDs(d.subs))
			}
			if len(a.notices) != 0 || (a.subscriptionPage.err != "") != (tc.refused != nil) || a.subscriptionOrder.sending {
				t.Fatalf("notices %q, on the page %q", a.notices, a.subscriptionPage.err)
			}
		})
	}
}

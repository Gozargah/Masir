package main

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// moveSubsDaemon records the moves it is asked for. Its list is in an order that is
// neither by name nor by ID.
type moveSubsDaemon struct {
	jsonCommandDaemon
	refuse error
	moves  []string // "ids>before"
	onMove func()   // what another client does just before the move
	gone   error    // what listing says after a move
}

func (d *moveSubsDaemon) ListSubscriptions(ctx context.Context, r *pb.ListSubscriptionsRequest, o ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	if d.gone != nil && len(d.moves) > 0 {
		return nil, d.gone
	}
	return d.jsonCommandDaemon.ListSubscriptions(ctx, r, o...)
}

// movedBefore is list with the item id before the one named, or last, as the daemon moves it.
func movedBefore[T any](list []T, itemID func(T) string, id, before string) []T {
	i := slices.IndexFunc(list, func(v T) bool { return itemID(v) == id })
	out := slices.Delete(slices.Clone(list), i, i+1)
	at := slices.IndexFunc(out, func(v T) bool { return itemID(v) == before })
	if at < 0 {
		at = len(out)
	}
	return slices.Insert(out, at, list[i])
}

func newMoveSubsDaemon(t *testing.T) *moveSubsDaemon {
	t.Helper()
	d := &moveSubsDaemon{}
	d.subs = []*pb.Subscription{
		{Id: "id1", Name: "Work", ConfigCount: 1, Configs: []*pb.SubscriptionConfig{{Id: "c1", Name: "Office"}}},
		{Id: "id2", Name: "My Servers", Local: true},
		{Id: "id3", Name: "Alpha"},
		{Id: "id4", Name: "Sweden"},
	}
	t.Setenv("CI", "true")
	t.Setenv("TERM", "dumb")
	old := cachedClient
	cachedClient = d
	t.Cleanup(func() { cachedClient = old })
	return d
}

func (d *moveSubsDaemon) MoveSubscriptions(_ context.Context, r *pb.MoveSubscriptionsRequest, _ ...grpc.CallOption) (*pb.MoveSubscriptionsResponse, error) {
	d.moves = append(d.moves, strings.Join(r.Ids, ",")+">"+r.BeforeId)
	if d.refuse != nil {
		return nil, d.refuse
	}
	if d.onMove != nil {
		d.onMove()
	}
	d.subs = movedBefore(d.subs, (*pb.Subscription).GetId, r.Ids[0], r.BeforeId)
	return &pb.MoveSubscriptionsResponse{}, nil
}

func TestSubMove(t *testing.T) {
	for _, tc := range []struct{ args, move, says string }{
		{"Work last", "id1>", `"Work" is now #4 of 4`},
		{"Work bottom", "id1>", "#4 of 4"},
		{"sweden first", "id4>id1", `"Sweden" is now #1 of 4`},
		{"id4 top", "id4>id1", "#1 of 4"},
		{"Alpha up", "id3>id2", "#2 of 4"},
		{"Alpha down", "id3>", "#4 of 4"},
		{"Work down", "id1>id3", "#2 of 4"},
		{"Sweden before id2", "id4>id2", "#2 of 4"},
		{"Work BEFORE Sweden", "id1>id4", "#3 of 4"},
		// Already there: the daemon is asked for the place it has.
		{"Work first", "id1>id2", "#1 of 4"},
		{"Work up", "id1>id2", "#1 of 4"},
		{"Sweden down", "id4>", "#4 of 4"},
		{"Sweden last", "id4>", "#4 of 4"},
	} {
		d := newMoveSubsDaemon(t)
		out, err := captureCommandOutput(t, func() error {
			return executeCLI(context.Background(), append([]string{"sub", "move"}, strings.Fields(tc.args)...))
		})
		if err != nil || !reflect.DeepEqual(d.moves, []string{tc.move}) || !strings.Contains(out, tc.says) {
			t.Errorf("sub move %s: moves %q, %v, output %q", tc.args, d.moves, err, out)
		}
	}
}

// The place it reports is the one it has, whatever another client did since it listed them.
func TestSubMoveWhileTheListChanges(t *testing.T) {
	d := newMoveSubsDaemon(t)
	d.onMove = func() { d.subs = append([]*pb.Subscription{{Id: "id5", Name: "New"}}, d.subs...) }
	move := func() (string, error) {
		return captureCommandOutput(t, func() error { return cmdSubMove(args{pos: []string{"Sweden", "before", "Alpha"}}) })
	}
	if out, err := move(); err != nil || !strings.Contains(out, `"Sweden" is now #4 of 5.`) {
		t.Errorf("one was added meanwhile: %v, output %q", err, out)
	}
	d = newMoveSubsDaemon(t)
	d.gone = status.Error(codes.Unavailable, "gone")
	if out, err := move(); err != nil || !strings.Contains(out, `Moved subscription "Sweden".`) {
		t.Errorf("the list can't be read after the move: %v, output %q", err, out)
	}
}

func TestSubMoveRefusesWhatItCantDo(t *testing.T) {
	for _, tc := range []struct {
		args []string
		says string
	}{
		{[]string{"nope", "first"}, `no subscription named "nope"`},
		{[]string{"Work", "before", "nope"}, `no subscription named "nope"`},
		{[]string{"Work", "before"}, "masir sub move " + quoteArg("Work") + " before <other>"},
		{[]string{"Work", "before", "work"}, "can't go before itself"},
		{[]string{"Work", "2"}, "first, last, up, down, or before <other>"},
		{[]string{"Work", "first", "Alpha"}, "takes no other subscription"},
	} {
		d := newMoveSubsDaemon(t)
		err := cmdSubMove(args{pos: tc.args})
		if err == nil || !strings.Contains(err.Error(), tc.says) || len(d.moves) != 0 {
			t.Errorf("%q: %v, moves %q; want %q", tc.args, err, d.moves, tc.says)
		}
	}
}

func TestSubMoveSaysWhyTheDaemonRefused(t *testing.T) {
	d := newMoveSubsDaemon(t)
	d.refuse = status.Error(codes.NotFound, `move subscriptions: "id4" to move before: not found`)
	if err := cmdSubMove(args{pos: []string{"Work", "before", "Sweden"}}); err == nil || !strings.Contains(err.Error(), "changed meanwhile") {
		t.Errorf("a neighbour removed meanwhile: %v", err)
	}
	d.refuse = status.Error(codes.Unimplemented, "unknown method MoveSubscriptions")
	err := cmdSubMove(args{pos: []string{"Work", "last"}})
	if err == nil {
		t.Fatal("an older daemon can't move, and nothing says so")
	}
	if headline, _ := describe(err); !strings.Contains(headline, "older than this masir") {
		t.Errorf("an older daemon: %q", headline)
	}
}

func TestSubListsKeepTheDaemonsOrder(t *testing.T) {
	newMoveSubsDaemon(t)
	for _, load := range []func() ([]subNodes, error){loadSubs, loadNodes} {
		all, err := load()
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, s := range all {
			names = append(names, s.sub.Name)
		}
		if want := []string{"Work", "My Servers", "Alpha", "Sweden"}; !slices.Equal(names, want) {
			t.Fatalf("order = %q, want %q", names, want)
		}
	}
}

func TestSubMoveCompletion(t *testing.T) {
	d := newMoveSubsDaemon(t)
	choices := func(typed string, args ...string) string {
		var out []string
		for _, c := range subMoveChoices(d.subs, args, typed) {
			value, _, _ := strings.Cut(c, "\t")
			out = append(out, value)
		}
		return strings.Join(out, ",")
	}
	if got := choices(""); got != "Work,My Servers,Alpha,Sweden" {
		t.Errorf("names = %s", got)
	}
	if got := choices("id3"); got != "Work,My Servers,Alpha,id3,Sweden" {
		t.Errorf("typing an ID = %s", got)
	}
	if got := choices("", "work", "before"); got != "My Servers,Alpha,Sweden" {
		t.Errorf("neighbours = %s", got)
	}
	places, _ := completeSubMove(nil, []string{"Work"}, "")
	if len(places) != 5 || !strings.HasPrefix(places[4], "before\t") {
		t.Errorf("places = %q", places)
	}
	if more, _ := completeSubMove(nil, []string{"Work", "first"}, ""); more != nil {
		t.Errorf("after first = %q", more)
	}
}

package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// moveServersDaemon records the moves it is asked for. Its lists are in an order that is
// neither by name nor by ID, and Work's is not the provider's.
type moveServersDaemon struct {
	jsonCommandDaemon
	refuse error
	moves  []string // "sub:ids>before", or "sub:reset"
	onMove func()   // what another client does just before the move
}

func newMoveServersDaemon(t *testing.T) *moveServersDaemon {
	t.Helper()
	servers := func(ids ...string) []*pb.SubscriptionConfig {
		var out []*pb.SubscriptionConfig
		for _, id := range ids {
			id, name, _ := strings.Cut(id, ":")
			out = append(out, &pb.SubscriptionConfig{Id: id, Name: name, Protocol: "vless"})
		}
		return out
	}
	d := &moveServersDaemon{}
	d.subs = []*pb.Subscription{
		{Id: "s1", Name: "Work", CustomConfigOrder: true, Configs: servers("c3:Tokyo", "c1:London", "c4:Paris", "c2:Amsterdam")},
		{Id: "s2", Name: "My Servers", Local: true, Configs: servers("m1:Home", "m2:Attic")},
		{Id: "s3", Name: "Alpha", Configs: servers("a1:Oslo", "a2:London")},
	}
	for _, s := range d.subs {
		s.ConfigCount = uint32(len(s.Configs))
	}
	t.Setenv("CI", "true")
	t.Setenv("TERM", "dumb")
	old := cachedClient
	cachedClient = d
	t.Cleanup(func() { cachedClient = old })
	return d
}

func (d *moveServersDaemon) MoveConfigs(_ context.Context, r *pb.MoveConfigsRequest, _ ...grpc.CallOption) (*pb.MoveConfigsResponse, error) {
	d.moves = append(d.moves, r.SubscriptionId+":"+strings.Join(r.ConfigIds, ",")+">"+r.BeforeConfigId)
	if d.refuse != nil {
		return nil, d.refuse
	}
	if d.onMove != nil {
		d.onMove()
	}
	for _, s := range d.subs {
		if s.Id == r.SubscriptionId {
			s.Configs = movedBefore(s.Configs, (*pb.SubscriptionConfig).GetId, r.ConfigIds[0], r.BeforeConfigId)
		}
	}
	return &pb.MoveConfigsResponse{}, nil
}

func (d *moveServersDaemon) GetActiveConfig(context.Context, *pb.GetActiveConfigRequest, ...grpc.CallOption) (*pb.GetActiveConfigResponse, error) {
	return &pb.GetActiveConfigResponse{}, nil
}

func (d *moveServersDaemon) ResetConfigOrder(_ context.Context, r *pb.ResetConfigOrderRequest, _ ...grpc.CallOption) (*pb.ResetConfigOrderResponse, error) {
	d.moves = append(d.moves, r.SubscriptionId+":reset")
	return &pb.ResetConfigOrderResponse{}, d.refuse
}

func TestServerMove(t *testing.T) {
	for _, tc := range []struct{ args, move, says string }{
		{"Tokyo last", "s1:c3>", `"Tokyo" is now #4 of 4 in "Work"`},
		{"c2 first", "s1:c2>c3", `"Amsterdam" is now #1 of 4`},
		{"paris up", "s1:c4>c1", "#2 of 4"},
		{"Tokyo down", "s1:c3>c4", "#2 of 4"},
		{"Amsterdam before c1", "s1:c2>c1", "#2 of 4"},
		{"Tokyo BEFORE amst", "s1:c3>c2", "#3 of 4"},
		{"s3/a2 top", "s3:a2>a1", `#1 of 2 in "Alpha"`},
		{"Attic first", "s2:m2>m1", `#1 of 2 in "My Servers"`},
		// Two are called London; the one meant is the one beside the server that moves.
		{"Paris before London", "s1:c4>c1", "#2 of 4"},
		{"Oslo before London", "s3:a1>a2", "#1 of 2"},
		// Already there: the daemon is asked for the place it has.
		{"Tokyo up", "s1:c3>c1", "#1 of 4"},
		{"Amsterdam down", "s1:c2>", "#4 of 4"},
	} {
		d := newMoveServersDaemon(t)
		out, err := captureCommandOutput(t, func() error {
			return executeCLI(context.Background(), append([]string{"server", "move"}, strings.Fields(tc.args)...))
		})
		if err != nil || !reflect.DeepEqual(d.moves, []string{tc.move}) || !strings.Contains(out, tc.says) {
			t.Errorf("server move %s: moves %q, %v, output %q", tc.args, d.moves, err, out)
		}
	}
}

// The place it reports is the one it has, whatever another client did since it listed them.
func TestServerMoveWhileTheListChanges(t *testing.T) {
	d := newMoveServersDaemon(t)
	d.onMove = func() {
		d.subs[0].Configs = append([]*pb.SubscriptionConfig{{Id: "c5", Name: "Oslo"}}, d.subs[0].Configs...)
	}
	out, err := captureCommandOutput(t, func() error { return cmdServerMove(args{pos: []string{"Paris", "before", "London"}}) })
	if err != nil || !strings.Contains(out, `"Paris" is now #3 of 5 in "Work".`) {
		t.Errorf("%v, output %q", err, out)
	}
}

func TestServerMoveRefusesWhatItCantDo(t *testing.T) {
	for _, tc := range []struct {
		args []string
		says string
	}{
		{[]string{"nope", "first"}, `No server has the id or name "nope"`},
		{[]string{"London", "first"}, `2 servers match "London"`},
		{[]string{"Tokyo", "before", "nope"}, `No server has the id or name "nope"`},
		{[]string{"Tokyo", "before", "Oslo"}, `"Oslo" isn't in "Work"`},
		{[]string{"Tokyo", "before", "a1"}, `"a1" isn't in "Work"`},
		{[]string{"Tokyo", "before"}, "masir server move " + quoteArg("Tokyo") + " before <other>"},
		{[]string{"Tokyo", "before", "tokyo"}, "can't go before itself"},
		{[]string{"Tokyo", "2"}, "first, last, up, down, or before <other>"},
		{[]string{"Tokyo", "first", "Paris"}, "takes no other server"},
	} {
		d := newMoveServersDaemon(t)
		err := cmdServerMove(args{pos: tc.args})
		if err == nil || !strings.Contains(err.Error(), tc.says) || len(d.moves) != 0 {
			t.Errorf("%q: %v, moves %q; want %q", tc.args, err, d.moves, tc.says)
		}
	}
}

func TestServerOrderSaysWhyTheDaemonRefused(t *testing.T) {
	d := newMoveServersDaemon(t)
	d.refuse = status.Error(codes.NotFound, `move servers: "c4" to move before: not found`)
	if err := cmdServerMove(args{pos: []string{"Tokyo", "before", "Paris"}}); err == nil || !strings.Contains(err.Error(), "changed meanwhile") {
		t.Errorf("a neighbour removed meanwhile: %v", err)
	}
	d.refuse = status.Error(codes.Unimplemented, "unknown method MoveConfigs")
	err := cmdServerMove(args{pos: []string{"Tokyo", "last"}})
	if err == nil {
		t.Fatal("an older daemon can't move, and nothing says so")
	}
	if headline, _ := describe(err); !strings.Contains(headline, "older than this masir") {
		t.Errorf("an older daemon: %q", headline)
	}
}

func TestSubResetOrder(t *testing.T) {
	for _, tc := range []struct{ name, says, fails, move string }{
		{"work", `"Work" are in the provider's order again`, "", "s1:reset"},
		{"Alpha", `"Alpha" are in the provider's order.`, "", ""},
		{"My Servers", "", "has no provider", ""},
		{"nope", "", `no subscription named "nope"`, ""},
	} {
		d := newMoveServersDaemon(t)
		out, err := captureCommandOutput(t, func() error { return cmdSubResetOrder(args{pos: []string{tc.name}}) })
		if (err != nil) != (tc.fails != "") || err != nil && !strings.Contains(err.Error(), tc.fails) || !strings.Contains(out, tc.says) || strings.Join(d.moves, " ") != tc.move {
			t.Errorf("%s: %v, output %q, sent %q", tc.name, err, out, d.moves)
		}
	}
	d := newMoveServersDaemon(t)
	d.refuse = status.Error(codes.Unavailable, "gone")
	if err := cmdSubResetOrder(args{pos: []string{"Work"}}); err == nil {
		t.Error("a failed reset says nothing")
	}
}

func TestServerListsKeepTheDaemonsOrder(t *testing.T) {
	newMoveServersDaemon(t)
	for _, argv := range [][]string{{"server", "list"}, {"sub", "list", "--nodes"}, {"server", "list", "--json"}} {
		out, err := captureCommandOutput(t, func() error { return executeCLI(context.Background(), argv) })
		at := -1
		for _, name := range []string{"Tokyo", "London", "Paris", "Amsterdam", "Home", "Attic", "Oslo"} {
			next := strings.Index(out, name)
			if err != nil || next <= at {
				t.Fatalf("%q: %v, %q isn't where the daemon has it:\n%s", argv, err, name, out)
			}
			at = next
		}
	}
}

// Completion asks a daemon that runs, not the client a test sets, so only what it makes of
// the answer is called here.
func TestServerMoveCompletion(t *testing.T) {
	d := newMoveServersDaemon(t)
	if got := strings.Join(serverMoveNeighbours(d.subs, "tokyo"), ","); got != "c1\tLondon,c4\tParis,c2\tAmsterdam" {
		t.Errorf("neighbours = %q", got)
	}
	if got := serverMoveNeighbours(d.subs, "London"); got != nil {
		t.Errorf("neighbours of one of two = %q", got)
	}
	if places, _ := completeServerMove(nil, []string{"Tokyo"}, ""); !reflect.DeepEqual(places, movePlaces) {
		t.Errorf("places = %q", places)
	}
	if more, _ := completeServerMove(nil, []string{"Tokyo", "first"}, ""); more != nil {
		t.Errorf("after first = %q", more)
	}
	if got := reorderedSubs(d.subs); len(got) != 1 || !strings.HasPrefix(got[0], "Work\t") {
		t.Errorf("subscriptions to reset = %q", got)
	}
}

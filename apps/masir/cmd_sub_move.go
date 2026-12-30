package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// cmdSubMove changes the order subscriptions are listed in. It never reconnects: nothing
// that runs follows that order.
func cmdSubMove(a args) error {
	all, err := loadSubs()
	if err != nil {
		return err
	}
	s, ok := findSub(all, a.arg(0))
	if !ok {
		return fail("no subscription named %q", a.arg(0))
	}
	before, err := subPlace(all, s, strings.ToLower(a.arg(1)), a.arg(2))
	if err != nil {
		return err
	}
	_, err = call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.MoveSubscriptionsResponse, error) {
		return c.MoveSubscriptions(ctx, &pb.MoveSubscriptionsRequest{Ids: []string{s.sub.Id}, BeforeId: before})
	})
	if status.Code(err) == codes.NotFound {
		return advised("The subscriptions changed meanwhile, so nothing was moved.", "See them as they are now:", "masir sub list")
	}
	if err != nil {
		return err
	}
	// Where it is now, by the list the move was made on.
	order := slices.DeleteFunc(slices.Clone(all), func(o subNodes) bool { return o.sub.Id == s.sub.Id })
	at := slices.IndexFunc(order, func(o subNodes) bool { return o.sub.Id == before })
	if at < 0 {
		at = len(order)
	}
	ui.Success(ui.Visual(fmt.Sprintf("Subscription %q is now #%d of %d.", s.sub.Name, at+1, len(all))))
	return nil
}

// subPlace returns the ID of the subscription s goes before, or "" for the end.
func subPlace(all []subNodes, s subNodes, where, other string) (string, error) {
	if other != "" && where != "before" {
		return "", fail("%q takes no other subscription; did you mean \"before\"?", where)
	}
	if where == "before" {
		if other == "" {
			return "", fail("name the subscription to go before: masir sub move %s before <other>", quoteArg(s.sub.Name))
		}
		o, ok := findSub(all, other)
		if !ok {
			return "", fail("no subscription named %q", other)
		}
		if o.sub.Id == s.sub.Id {
			return "", fail("a subscription can't go before itself")
		}
		return o.sub.Id, nil
	}
	ids := make([]string, len(all))
	for i, o := range all {
		ids[i] = o.sub.Id
	}
	return namedPlace(ids, s.sub.Id, where)
}

// namedPlace returns the one of ids that id goes before for the place where, or "" for the
// end.
func namedPlace(ids []string, id, where string) (string, error) {
	at := slices.Index(ids, id)
	next := at // the one it is to go before, by its place now
	switch where {
	case "first", "top":
		next = 0
	case "last", "bottom":
		next = len(ids)
	case "up":
		next = max(at-1, 0)
	case "down":
		next = at + 2
	default:
		return "", fail("a place is first, last, up, down, or before <other>")
	}
	if next == at {
		next++ // it is first already, and stays before the one after it
	}
	if next >= len(ids) {
		return "", nil
	}
	return ids[next], nil
}

package main

import (
	"context"
	"slices"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The order of the servers in a subscription is the daemon's. The server list and the page
// of a subscription change it by dragging a row among its own subscription's, and every
// other list of servers follows it. Favourites do until one is dragged among them, which
// gives them an order of their own (moveFavourite).

// serverOrder is the order of the servers of a subscription. It is kept only while a move, a
// reset or a removal is on its way: without one, the order is what the daemon listed.
func (a *app) serverOrder(sub string) *orderedList {
	if o := a.serverOrders[sub]; o != nil {
		return o
	}
	o := &orderedList{
		failed: "Couldn't move the server",
		send: func(ctx context.Context, m orderMove) error {
			_, err := a.d.MoveConfigs(ctx, &pb.MoveConfigsRequest{SubscriptionId: sub, ConfigIds: m.ids, BeforeConfigId: m.before})
			return err
		},
		show:        func(order []string) { a.showServerOrder(sub, order) },
		reload:      a.refreshLists,
		unsupported: func() { a.movableServers = false; bump(a.uiSubs) },
	}
	o.fetched(configIDs(a.subscriptionByID(sub).GetConfigs()))
	if a.serverOrders == nil {
		a.serverOrders = map[string]*orderedList{}
	}
	a.serverOrders[sub] = o
	return o
}

func (a *app) showServerOrder(sub string, order []string) {
	d := &a.subscriptions
	d.subscriptions, d.servers = withServerOrder(d.subscriptions, d.servers, sub, order)
	a.subsRev++
	a.serverRowsRev++
	bump(a.uiSubs)
	a.syncTrayMenu()
}

// fetchedServerOrders puts the servers the daemon listed in the order to show, with the
// moves it hasn't confirmed.
func (a *app) fetchedServerOrders(subs []*pb.Subscription, servers []server) ([]*pb.Subscription, []server) {
	for id, o := range a.serverOrders {
		if !o.sending && len(o.leaving) == 0 {
			delete(a.serverOrders, id)
			continue
		}
		i := slices.IndexFunc(subs, func(s *pb.Subscription) bool { return s.Id == id })
		if i < 0 {
			continue // removed meanwhile: the daemon refuses the move
		}
		if listed := configIDs(subs[i].Configs); !slices.Equal(o.fetched(listed), listed) {
			subs, servers = withServerOrder(subs, servers, id, o.order())
		}
	}
	return subs, servers
}

// withServerOrder returns subs and servers, which come by subscription, with the servers of
// sub in order. The slices and the subscription are new, as views tell by them what changed.
func withServerOrder(subs []*pb.Subscription, servers []server, sub string, order []string) ([]*pb.Subscription, []server) {
	i := slices.IndexFunc(subs, func(s *pb.Subscription) bool { return s.Id == sub })
	if i < 0 {
		return subs, servers
	}
	// Everything but the list is shared: a subscription may have thousands of servers.
	arranged := &pb.Subscription{}
	subs[i].ProtoReflect().Range(func(field protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		arranged.ProtoReflect().Set(field, v)
		return true
	})
	arranged.Configs = arrange(arranged.Configs, order, (*pb.SubscriptionConfig).GetId)
	subs = slices.Clone(subs)
	subs[i] = arranged

	first := slices.IndexFunc(servers, func(s server) bool { return s.key.sub == sub })
	if first >= 0 {
		end := first
		for end < len(servers) && servers[end].key.sub == sub {
			end++
		}
		servers = slices.Clone(servers)
		copy(servers[first:], arrange(servers[first:end], order, serverConfig))
	}
	return subs, servers
}

func serverConfig(s server) string { return s.key.cfg }

func configIDs(configs []*pb.SubscriptionConfig) []string {
	ids := make([]string, len(configs))
	for i, c := range configs {
		ids[i] = c.Id
	}
	return ids
}

// reorderServers lets the rows of the server list, which shows items, be dragged among
// those of their group. Not in a folded group or under a search, which don't show every
// server a drop could go between. Only Favourites need no daemon that moves servers.
func (a *app) reorderServers(p palette, items []serverListItem) {
	st := &a.serversList
	st.Reorder, st.Group, st.Lifted = nil, nil, liftedRow(p, tw(2))
	if a.query != "" {
		return
	}
	movable := a.movableServers
	st.Group = func(i int) (int, int) {
		if i < 0 || i >= len(items) || items[i].in == nil || !movable && !items[i].inFavourites {
			return 0, 0
		}
		first := i - items[i].place
		return first, first + len(items[i].in.servers)
	}
	st.Reorder = func(rows []int, to int) {
		g, first := items[rows[0]].in, rows[0]-items[rows[0]].place
		if items[rows[0]].inFavourites {
			a.moveFavourite(g.servers, rows[0]-first, to-first)
			return
		}
		ids := make([]string, len(g.servers))
		for i, s := range g.servers {
			ids[i] = s.key.cfg
		}
		a.dragOrder(a.serverOrder(g.id), ids, []int{rows[0] - first}, to-first)
	}
}

// reorderSubscriptionServers is reorderServers for the page of the subscription s, whose
// list shows its servers and then notes on the import.
func (a *app) reorderSubscriptionServers(p palette, s *pb.Subscription) {
	st := &a.subscriptionNodes
	st.Reorder, st.Group, st.Lifted = nil, nil, liftedRow(p, tw(2))
	if !a.movableServers {
		return
	}
	st.Group = func(i int) (int, int) {
		if i >= len(s.Configs) {
			return 0, 0
		}
		return 0, len(s.Configs)
	}
	st.Reorder = func(rows []int, to int) { a.dragOrder(a.serverOrder(s.Id), configIDs(s.Configs), rows, to) }
}

// serverRowMenu is a list's Menu for rows that are servers, by the server each shows.
func (a *app) serverRowMenu(at func(row int) (serverKey, *pb.SubscriptionConfig)) func(int, ui.Point) {
	return func(row int, p ui.Point) {
		if key, cfg := at(row); cfg != nil {
			a.showMenu(ruleMenu{configKey: key, config: cfg, x: p.X, y: p.Y})
		}
	}
}

func serverItemMenu(items []serverListItem) func(int) (serverKey, *pb.SubscriptionConfig) {
	return func(i int) (serverKey, *pb.SubscriptionConfig) {
		if i >= len(items) || items[i].group != nil {
			return serverKey{}, nil
		}
		return items[i].srv.key, items[i].srv.cfg
	}
}

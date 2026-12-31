package main

import (
	"context"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// The order of the subscriptions is the daemon's: the Subscriptions page changes it, and
// the server groups follow it.

func (a *app) initSubscriptionOrder() {
	a.subscriptionOrder = orderedList{
		failed: "Couldn't move the subscription",
		send: func(ctx context.Context, m orderMove) error {
			_, err := a.d.MoveSubscriptions(ctx, &pb.MoveSubscriptionsRequest{Ids: m.ids, BeforeId: m.before})
			return err
		},
		show:        a.showSubscriptionOrder,
		reload:      a.refreshLists,
		unsupported: func() { a.movableSubs = false; bump(a.uiSubs) },
	}
}

func (a *app) showSubscriptionOrder(order []string) {
	d := &a.subscriptions
	d.subscriptions = arrange(d.subscriptions, order, (*pb.Subscription).GetId)
	d.servers = arrange(d.servers, order, serverSubscription)
	a.subsRev++
	a.serverRowsRev++
	bump(a.uiSubs)
	a.syncTrayMenu()
}

func serverSubscription(s server) string { return s.key.sub }

func subscriptionIDs(subs []*pb.Subscription) []string {
	ids := make([]string, len(subs))
	for i, s := range subs {
		ids[i] = s.Id
	}
	return ids
}

// canMoveSubscriptions reports whether there is an order to change and a daemon to keep it.
func (a *app) canMoveSubscriptions() bool {
	return a.movableSubs && len(a.subscriptions.subscriptions) > 1
}

// reorderSubscriptions lets the rows of the page, which shows listed, be dragged.
func (a *app) reorderSubscriptions(p palette, listed []*pb.Subscription) {
	a.subscriptionList.Reorder, a.subscriptionList.Lifted = nil, liftedRow(p, cardRadius)
	if a.canMoveSubscriptions() {
		ids := subscriptionIDs(listed)
		a.subscriptionList.Reorder = func(rows []int, to int) { a.dragOrder(&a.subscriptionOrder, ids, rows, to) }
	}
}

// localSubscriptionCard is My Servers among the subscriptions: it has a place in the order,
// but no provider to refresh or edit. It opens the servers themselves.
func (a *app) localSubscriptionCard(p palette, s *pb.Subscription) {
	cardBox(p, func() {
		b := ui.ButtonBase().Key(s.Id).Label("Open "+subscriptionName(s)).Style(style.Width(style.Fill), style.MinWidth(0), style.Cursor(style.CursorPointer)).Style(style.Padding(8, 10))
		b.Style(style.Hover(style.Background(p.cardHover)))
		b.Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(tw(1))).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(5)).Children(func() {
						label(subscriptionName(s), sizeBody, 18, 600, p.text).Style(style.SingleLine(true), style.MinWidth(0), style.Shrink(1))
						a.subscriptionActiveBadge(p, s.Id)
					})
					ui.Icon(iconChevronRight).Style(style.FontSize(13), style.TextColor(p.tertiary))
				})
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
					label("Servers you added", sizeCaption, 14, 400, p.muted).Style(style.SingleLine(true), style.Grow(1), style.Basis(0), style.MinWidth(0))
					label(nodeCount(s.ConfigCount), sizeCaption, 14, 400, p.muted)
				})
			})
		})
		b.OnClick(func() {
			defer a.refreshUI()
			a.query, a.open = "", sectionServers
			a.showLocalServers(s.Id)
			for a.path != mainPath && a.router.CanGoBack() {
				a.goBack()
			}
		})
	})
}

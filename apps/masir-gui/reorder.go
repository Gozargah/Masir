package main

import (
	"context"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/egoist/mygo/ui"
)

// What a list the person can reorder needs, whatever it holds: a move as the daemon takes
// it, the drag and the menu that make one, and the list showing it before the daemon has
// answered. A list is known here by the IDs of its items, in order.

// orderMove puts ids, as a block, before the item before, or last when it is empty. The
// daemon takes a neighbour and not a position, which may be another item's by then.
type orderMove struct {
	ids    []string
	before string
}

// apply returns order with the move made, or as it is when an item it names is gone.
func (m orderMove) apply(order []string) []string {
	rest := slices.DeleteFunc(slices.Clone(order), func(id string) bool { return slices.Contains(m.ids, id) })
	at := len(rest)
	if m.before != "" {
		at = slices.Index(rest, m.before)
	}
	if at < 0 || len(rest)+len(m.ids) != len(order) {
		return order
	}
	return slices.Insert(rest, at, m.ids...)
}

// dragMove is the move a list's Reorder reports: its rows dropped before the row to. It is
// false when that leaves the order as it is.
func dragMove(order []string, rows []int, to int) (orderMove, bool) {
	var m orderMove
	for _, i := range rows {
		if i < 0 || i >= len(order) {
			return orderMove{}, false
		}
		m.ids = append(m.ids, order[i])
	}
	// Dropped before one of the rows that move, they go before the next that stays.
	for to < len(order) && slices.Contains(rows, to) {
		to++
	}
	if to < len(order) {
		m.before = order[to]
	}
	return m, len(m.ids) > 0 && !slices.Equal(m.apply(order), order)
}

type moveStep int

const (
	moveTop moveStep = iota
	moveUp
	moveDown
	moveBottom
	moveSteps
)

// stepMove is the move of a menu item for id. It is false when it would do nothing.
func stepMove(order []string, id string, step moveStep) (orderMove, bool) {
	i, last := slices.Index(order, id), len(order)-1
	if i < 0 || i == 0 && step <= moveUp || i == last && step >= moveDown {
		return orderMove{}, false
	}
	m := orderMove{ids: []string{id}}
	switch {
	case step == moveTop:
		m.before = order[0]
	case step == moveUp:
		m.before = order[i-1]
	case step == moveDown && i+2 <= last:
		m.before = order[i+2]
	}
	return m, true
}

// arrange returns items in order, by the ID each has in it. Those it doesn't name stay
// last, and those with the same ID, as the servers of a group, keep their order.
func arrange[T any](items []T, order []string, id func(T) string) []T {
	at := make(map[string]int, len(order))
	for i, id := range order {
		at[id] = i
	}
	place := func(v T) int {
		if i, ok := at[id(v)]; ok {
			return i
		}
		return len(order)
	}
	out := slices.Clone(items)
	slices.SortStableFunc(out, func(x, y T) int { return place(x) - place(y) })
	return out
}

// orderedList is the order of one list: the daemon's, and the moves made here that it
// hasn't confirmed, which show at once. Moves are sent one at a time, so the daemon makes
// them in the order the person did. Everything here runs on the main thread.
type orderedList struct {
	failed string                                 // the title when a move is refused
	send   func(context.Context, orderMove) error // the RPC; runs off the main thread
	show   func(order []string)                   // puts the list on screen in this order
	reload func()                                 // fetches the list again
	// unsupported is called when the daemon doesn't know the RPC, to stop offering it.
	unsupported func()

	daemon  []string
	pending []orderMove
	sending bool
}

// fetched takes the order the daemon listed and returns the one to show: with the moves it
// hasn't confirmed, which the list may have been read before.
func (o *orderedList) fetched(order []string) []string {
	o.daemon = order
	return o.order()
}

// order is the order shown.
func (o *orderedList) order() []string {
	order := o.daemon
	for _, m := range o.pending {
		order = m.apply(order)
	}
	return order
}

// drag is what a listState's Reorder calls.
func (a *app) dragOrder(o *orderedList, rows []int, to int) {
	if m, ok := dragMove(o.order(), rows, to); ok {
		a.moveOrder(o, m)
	}
}

// moveOrder shows the move and sends it. If the daemon refuses, the list goes back.
func (a *app) moveOrder(o *orderedList, m orderMove) {
	o.pending = append(o.pending, m)
	o.show(o.order())
	if !o.sending {
		a.sendMove(o)
	}
}

func (a *app) sendMove(o *orderedList) {
	o.sending = true
	m := o.pending[0]
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		err := o.send(ctx, m)
		a.post(func() {
			o.sending = false
			if err != nil {
				// The later moves were made on an order that never was.
				o.pending = nil
				o.show(o.order())
				switch status.Code(err) {
				case codes.Unimplemented:
					o.unsupported()
				case codes.NotFound:
					recordFailure(o.failed, err.Error())
					a.actionError(o.failed, "The list has changed. Try again.")
				default:
					a.fail(o.failed, err)
				}
				o.reload()
				return
			}
			o.daemon = m.apply(o.daemon)
			o.pending = o.pending[1:]
			if len(o.pending) > 0 {
				a.sendMove(o)
				return
			}
			// A list read before the move may still be on its way; this one replaces it.
			o.reload()
		})
	})
}

const moveMenuRows = int(moveSteps)

// moveMenuItems are the menu's items that move id in o, so that a drag is never needed.
// Those that would do nothing are disabled. focus puts the keyboard on the first that isn't.
func (a *app) moveMenuItems(p palette, o *orderedList, id string, focus bool) {
	ui.DynamicOn(func() [moveSteps]bool {
		a.uiMenu.Get()
		a.uiSubs.Get()
		a.uiRules.Get()
		var can [moveSteps]bool
		for step := range moveSteps {
			_, can[step] = stepMove(o.order(), id, step)
		}
		return can
	}, func(can [moveSteps]bool) {
		for step, it := range [moveSteps]struct {
			key, text string
			icon      *ui.SVG
		}{
			{"move-top", "Move to Top", iconMoveTop},
			{"move-up", "Move Up", iconMoveUp},
			{"move-down", "Move Down", iconMoveDown},
			{"move-bottom", "Move to Bottom", iconMoveBottom},
		} {
			if !can[step] {
				a.disabledMenuItem(p, it.key, it.text, it.icon)
				continue
			}
			item := a.menuItem(p, it.key, it.text, it.icon, false)
			if focus {
				item.AutoFocus()
				focus = false
			}
			item.OnClick(func() {
				a.closeMenu()
				if m, ok := stepMove(o.order(), id, moveStep(step)); ok {
					a.moveOrder(o, m)
				}
			})
		}
	})
}

package main

import (
	"context"
	"reflect"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// What a list the person can reorder needs, whatever it holds: a move as the daemon takes
// it, the drag that makes one, and the list showing it before the daemon has answered. A
// list is known here by the IDs of its items, in order. Dragging is the only way to move a
// row in the app; the command line has the moves by name.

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
	sending bool            // a move or a reset is on its way
	reset   func()          // the reset to send when that is answered, before the pending moves
	leaving map[string]bool // items being removed, until the daemon answers
	held    bool            // the next move waits for one of those answers; sending stays true
}

// fetched takes the order the daemon listed and returns the one to show: with the moves it
// hasn't confirmed, which the list may have been read before.
func (o *orderedList) fetched(order []string) []string {
	for id := range o.leaving {
		if !slices.Contains(order, id) {
			o.forget(id) // while the order still has its place
		}
	}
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

// added keeps the order with an item added to the list that shows before it is fetched
// again: it is first, unless a fetch brought it already. Without this, a move shown meanwhile
// would put what it doesn't know last.
func (o *orderedList) added(id string) {
	if !slices.Contains(o.daemon, id) {
		o.daemon = slices.Concat([]string{id}, o.daemon)
	}
}

// renamed keeps the order with an item that has another name now, in the moves on their way
// too.
func (o *orderedList) renamed(was, now string) {
	rename := func(ids []string) []string {
		ids = slices.Clone(ids)
		for i, id := range ids {
			if id == was {
				ids[i] = now
			}
		}
		return ids
	}
	o.daemon = rename(o.daemon)
	for i, m := range o.pending {
		m.ids = rename(m.ids)
		if m.before == was {
			m.before = now
		}
		o.pending[i] = m
	}
}

// removing says that the daemon is asked to remove an item, and a.removalAnswered that it
// answered. The moves that name the item stay as they were made until it is known to be
// gone: the daemon may refuse, and by then it may have made some of them.
func (o *orderedList) removing(id string) {
	if o.leaving == nil {
		o.leaving = map[string]bool{}
	}
	o.leaving[id] = true
}

// forget takes an item that is gone out of the order, and out of the moves the daemon hasn't
// confirmed, which it would refuse: what was to go before the item goes before the one after.
func (o *orderedList) forget(id string) {
	order := o.daemon
	for i, m := range o.pending {
		order = m.apply(order)
		if at := slices.Index(order, id); at >= 0 && m.before == id {
			m.before = ""
			if at+1 < len(order) {
				m.before = order[at+1]
			}
		}
		m.ids = slices.DeleteFunc(slices.Clone(m.ids), func(moved string) bool { return moved == id })
		o.pending[i] = m
	}
	o.daemon = slices.DeleteFunc(slices.Clone(o.daemon), func(listed string) bool { return listed == id })
}

// waitsFor reports whether m names an item that is being removed.
func (o *orderedList) waitsFor(m orderMove) bool {
	return o.leaving[m.before] || slices.ContainsFunc(m.ids, func(id string) bool { return o.leaving[id] })
}

// removalAnswered ends removing: the item is gone, or it stays. A move held for the answer
// is sent again.
func (a *app) removalAnswered(o *orderedList, id string, gone bool) {
	delete(o.leaving, id)
	if gone {
		o.forget(id)
	}
	if o.held {
		o.held = false
		a.sendMove(o)
	}
}

// dragOrder is what a listState's Reorder calls: rows of the list, which shows the items
// listed, were dropped before the row to. listed may lack items of the order, as one that is
// being removed, so rows are not places in the order.
func (a *app) dragOrder(o *orderedList, listed []string, rows []int, to int) {
	if m, ok := dragMove(listed, rows, to); ok {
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

// resetOrder runs reset, an RPC that undoes the moves made so far, off the main thread once
// the one on its way is answered. Those not sent yet are dropped, and later ones wait until
// reset has called sendMove.
func (a *app) resetOrder(o *orderedList, reset func()) {
	o.pending, o.reset = nil, reset
	if !o.sending {
		a.sendMove(o)
	}
}

func (a *app) sendMove(o *orderedList) {
	if reset := o.reset; reset != nil {
		o.reset, o.sending = nil, true
		a.async(reset)
		return
	}
	for len(o.pending) > 0 && len(o.pending[0].ids) == 0 {
		o.pending = o.pending[1:] // what it moved is gone
	}
	o.sending = len(o.pending) > 0
	if !o.sending {
		return
	}
	m := o.pending[0]
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		err := o.send(ctx, m)
		a.post(func() {
			if o.reset != nil {
				a.sendMove(o) // it undoes this move, whatever came of it
				return
			}
			if status.Code(err) == codes.NotFound {
				if !reflect.DeepEqual(o.pending[0], m) {
					// An item it names was removed or renamed here meanwhile, and the daemon had
					// that first. The move now says what it should.
					a.sendMove(o)
					return
				}
				if o.waitsFor(m) {
					o.held = true // the item is probably gone; the answer to its removal tells
					return
				}
			}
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
			o.daemon = o.pending[0].apply(o.daemon) // with what was removed or renamed since
			o.pending = o.pending[1:]
			// A list read before the move may still be on its way; this one replaces it.
			o.reload()
			if len(o.pending) > 0 {
				a.sendMove(o)
			}
		})
	})
}

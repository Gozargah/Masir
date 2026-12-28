package main

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// listState keeps a pending scroll request until its virtualized list mounts.
// Keys identify domain rows rather than their current position in the list.
type listState struct {
	scroll *ui.ScrollState
	Key    func(int) any
	Header func(int) bool
	Label  func(int) string
	// Reorder makes the rows draggable: rows were dropped before the row to, or last when
	// it is the number of rows. See dragOrder.
	Reorder func(rows []int, to int)
	// Menu opens a row's context menu at a point of the window, for the keyboard when keys
	// is set. Unlike an OnPointer inside the row, it leaves a press there free to drag it.
	Menu      func(row int, at ui.Point, keys bool)
	list      *ui.ListElement[int, any]
	resume    *ui.ScrollState
	resumeRow int
	pending   bool
	row       int
	align     s.Alignment
}

func indexedList(st *listState, count int, row func(int)) ui.Element {
	items := make([]int, count)
	for i := range items {
		items[i] = i
	}
	list := ui.List(items, func(i int) any {
		if st.Key != nil {
			return st.Key(i)
		}
		return i
	}, func(i int, r ui.ListRow) {
		row(i)
		if st.Menu == nil {
			return
		}
		// MyGo finds the row that was asked for its menu, and shows none of its own as the
		// menu it builds is left empty: the app draws the menu.
		el, menu := r.Element(), st.Menu
		var press *ui.Point
		el.OnMenuPress(func(at ui.Point) { press = &at })
		el.ContextMenu(func(*ui.Menu) {
			if press != nil {
				menu(i, *press, false)
				press = nil
				return
			}
			b := el.Bounds()
			menu(i, ui.Point{X: b.X + tw(2), Y: b.Y + b.H/2}, true)
		})
	})
	if st.Reorder != nil {
		list.Reorder(st.Reorder)
	}
	st.list = list
	if st.scroll == nil || st.pending {
		st.scroll = ui.NewScrollState()
	}
	list.TrackScroll(st.scroll)

	list.OnScroll(func(ev ui.ScrollEvent) bool {
		if ev.DY == 0 {
			return false
		}
		list.ScrollBy(ev.DY)
		return true
	})
	if st.Header != nil {
		list.Header(st.Header)
	}
	if st.Label != nil {
		list.RowLabel(st.Label)
	}
	if st.pending {
		list.ScrollTo(st.row, st.align)
		st.pending = false
	}
	ui.Watch(st.scroll.Y, func(float32, float32) {
		if st.list == list && list.Bounds().H > 0 {
			st.pending = false
		}
	})
	return list.Element
}
func (st *listState) ScrollTo(i int, align s.Alignment) {
	st.row, st.align = i, align
	st.pending = true
	if st.list != nil && st.list.Valid() {
		st.list.ScrollTo(i, align)
		return
	}
}
func (st *listState) Visible() (int, int) {
	if st.list != nil && st.list.Valid() {
		return st.list.Visible()
	}
	return -1, -1
}

func (st *listState) ScrollToEnd() {
	if st.list != nil && st.list.Valid() {
		st.list.ScrollToEnd()
	} else {
		st.ScrollTo(1<<30, s.End)
	}
}

// Keep MyGo's row and fractional offset across accordion remounts. Aligning
// the first visible row to Start again can reveal the preceding row.
func (st *listState) rememberPosition(first int) {
	st.resume, st.resumeRow = st.scroll, first
}

func (st *listState) restorePosition(target int) {
	if st.resume != nil && target == st.resumeRow {
		st.scroll, st.pending = st.resume, false
	} else if target > 0 || st.resume != nil {
		st.ScrollTo(target, s.Start)
	}
	st.resume = nil
}

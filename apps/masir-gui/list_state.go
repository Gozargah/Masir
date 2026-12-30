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
	// Group limits Reorder: a row may go only among the rows from first up to end, which
	// it is one of. One alone in its group, or in none (0, 0), as a header, can't be
	// dragged. Without it the rows are one group.
	Group func(row int) (first, end int)
	// Lifted goes with Reorder: how a row looks while it is dragged. It passes over
	// the others, so it needs an opaque background.
	Lifted s.Attr
	// Menu opens a row's context menu at a point of the window. Unlike an OnPointer inside
	// the row, it leaves a press there free to drag it.
	Menu      func(row int, at ui.Point)
	list      *ui.ListElement[int, any]
	resume    *ui.ScrollState
	resumeRow int
	pending   bool
	row       int
	align     s.Alignment
}

// liftedRow is a list row's look while it is dragged.
func liftedRow(p palette, radius float32) s.Attr {
	return s.Of(s.Background(p.popup), s.Radius(radius), s.Shadow(
		s.BoxShadow{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, 0.16)}, s.BoxShadow{Y: 6, Blur: 16, Color: s.RGBA(0, 0, 0, 0.24)}))
}

func indexedList(st *listState, count int, row func(int)) ui.Element {
	items := make([]int, count)
	for i := range items {
		items[i] = i
	}
	reorder, lifted, menu, group := st.Reorder, st.Lifted, st.Menu, st.Group
	if group == nil {
		group = func(int) (int, int) { return 0, count }
	}
	// The list may be built anew under a drag, with other rows at its indexes. A drop is
	// taken only by the list its drag began in.
	dragged := false
	list := ui.List(items, func(i int) any {
		if st.Key != nil {
			return st.Key(i)
		}
		return i
	}, func(i int, r ui.ListRow) {
		row(i)
		if reorder != nil {
			if first, end := group(i); end-first < 2 {
				r.Element().DragFrom(func() any { return nil }) // in place of the list's
			} else {
				up := ui.NewSignal(false)
				r.Element().OnDragging(func(on bool) {
					dragged = dragged || on
					up.Set(on)
				}).Style(s.When(up, lifted))
			}
		}
		if menu != nil {
			// MyGo finds the row pressed, and shows no menu of its own as the one it builds
			// stays empty: the app draws the menu.
			r.Element().OnMenuPress(func(at ui.Point) { menu(i, at) }).ContextMenu(func(*ui.Menu) {})
		}
	})
	if reorder != nil {
		list.Reorder(func(rows []int, to int) {
			if dragged {
				dragged = false
				first, end := group(rows[0])
				reorder(rows, min(max(to, first), end))
			}
		})
		if st.Group != nil {
			keepInGroup(list, group)
		}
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

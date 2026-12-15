package main

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// listState keeps a pending scroll request until its virtualized list mounts.
// Keys identify domain rows rather than their current position in the list.
type listState struct {
	scroll    *ui.ScrollState
	Key       func(int) any
	Header    func(int) bool
	Label     func(int) string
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
	}, func(i int, _ ui.ListRow) { row(i) })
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

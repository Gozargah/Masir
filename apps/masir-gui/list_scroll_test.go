package main

import (
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestNestedListContainsScrollingAtBothEdges(t *testing.T) {
	parent := ui.NewScrollState()
	parent.ScrollTo(0, 60)
	var items listState
	tt := newTestUI(func() {
		ui.ScrollView().Label("Outer pane").TrackScroll(parent).Style(s.Height(180)).Children(func() {
			ui.Box().Style(s.Height(100), s.NoShrink(true))
			containListScroll(indexedList(&items, 20, func(i int) { ui.Textf("Item %d", i).Style(s.Height(24), s.NoShrink(true)) })).Label("Inner list").Style(s.Height(80), s.NoShrink(true))
			ui.Box().Style(s.Height(300), s.NoShrink(true))
		})
	}, 260, 200)
	tt.Frame()
	tt.Frame()
	list, ok := tt.Find("Inner list")
	if !ok {
		t.Fatal("missing inner list")
	}
	before := parent.Y()
	tt.Scroll(ui.Point{X: 50, Y: list.Y + 20}, 0, -60)
	tt.Frame()
	if parent.Y() != before {
		t.Fatalf("upward edge scroll escaped the list: parent %v -> %v", before, parent.Y())
	}
	tt.Scroll(ui.Point{X: 50, Y: list.Y + 20}, 0, 60)
	tt.Frame()
	first, _ := items.Visible()
	if first == 0 {
		t.Fatal("containment disabled normal list scrolling")
	}
	tt.Scroll(ui.Point{X: 50, Y: list.Y + 20}, 0, 5000)
	tt.Frame()
	before = parent.Y()
	tt.Scroll(ui.Point{X: 50, Y: list.Y + 20}, 0, 60)
	tt.Frame()
	if parent.Y() != before {
		t.Fatalf("downward edge scroll escaped the list: parent %v -> %v", before, parent.Y())
	}
}

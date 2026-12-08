package main

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Opening the menu is a menu signal, not a page refresh: the list stays made.
func TestOpeningTheMenuDoesNotRebuildTheList(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(20)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	list := a.rulesList.list
	a.showMenu(ruleMenu{tag: "r0", x: 20, y: 100})
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	if a.rulesList.list != list {
		t.Fatal("opening the menu rebuilt the rules list")
	}
	if _, ok := tt.Find("Edit Rule"); !ok {
		t.Fatalf("missing menu: %v", tt.Texts())
	}
}

// A refresh does not replay the menu's enter animation or move its items.
func TestRefreshKeepsTheMenuPose(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(20)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	a.showMenu(ruleMenu{tag: "r0", x: 20, y: 100})
	tt.Advance(300 * time.Millisecond)
	before, ok := tt.Find("Edit Rule")
	if !ok {
		t.Fatal("missing menu")
	}
	a.refreshUI()
	tt.Frame()
	after, ok := tt.Find("Edit Rule")
	if !ok {
		t.Fatal("the menu closed on a refresh")
	}
	if abs32(before.X-after.X) > 0.5 || abs32(before.Y-after.Y) > 0.5 {
		t.Fatalf("the menu moved on a refresh: %v -> %v", before, after)
	}
}

func TestScrollClosesTheMenu(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(20)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	a.showMenu(ruleMenu{tag: "r0", x: 20, y: 100})
	tt.Advance(300 * time.Millisecond)
	a.rulesList.ScrollTo(2, s.Start)
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	if a.menu.open {
		t.Fatal("scrolling did not close the menu")
	}
	if _, ok := tt.Find("Edit Rule"); ok {
		t.Fatal("the closed menu is still drawn")
	}
}

// The row under the menu takes the active surface without a list rebuild.
func TestMenuRowTakesTheActiveBackground(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(20)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	row, ok := tt.Find("cat1")
	if !ok {
		t.Fatal("missing rule row")
	}
	p := ui.Point{X: 20, Y: row.Y + row.H/2}
	sample := func() [3]int {
		r, g, b, _ := tt.Image().At(int(p.X), int(p.Y)).RGBA()
		return [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
	}
	before := sample()
	a.showMenu(ruleMenu{tag: "r1", x: 20, y: 100})
	tt.Advance(300 * time.Millisecond)
	active := sample()
	if active == before {
		t.Fatal("the menu's row did not take the active surface")
	}
	a.closeMenu()
	tt.Advance(300 * time.Millisecond)
	after := sample()
	for i := range before {
		if d := after[i] - before[i]; d < -2 || d > 2 {
			t.Fatalf("the row did not return to its base surface: %v -> %v", before, after)
		}
	}
}

// Closing the panel and opening it again starts with no menu or hover left
// over from the previous window.
func TestResetForOpenClosesTheMenuAndHover(t *testing.T) {
	f := ukServers()
	f.rules = manyRules(5)
	a := newTestApp(f)
	a.open = sectionRules
	tt := tester(a)
	tt.Advance(500 * time.Millisecond)
	a.showMenu(ruleMenu{tag: "r0", x: 20, y: 100})
	a.hoverKey = "rule:r0"
	a.resetForOpen()
	if a.menu.open || a.hoverKey != "" {
		t.Fatalf("reset left menu=%v hover=%q", a.menu.open, a.hoverKey)
	}
	tt = tester(a)
	tt.Advance(300 * time.Millisecond)
	if _, ok := tt.Find("Edit Rule"); ok {
		t.Fatal("a new panel shows the old context menu")
	}
}

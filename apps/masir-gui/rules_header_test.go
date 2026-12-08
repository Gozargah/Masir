package main

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The frame loop stops at rest, so the first frame after an idle pause used
// to step by the whole pause (clamped to 50 ms) and the accordion opened most
// of the way at once. It must start from rest like a freshly built view did.
func TestRulesAccordionStartsAtRestAfterIdle(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(2 * time.Second) // the loop is stopped and lastMotion is stale
	if err := tt.Click("RULES"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(0) // the first 16 ms frame after the click
	if x := a.motion.rules.x; x > 0.30 {
		t.Fatalf("first frame jumped to %.3f: the accordion skipped its opening", x)
	}
	tt.Advance(600 * time.Millisecond)
	if !a.motion.listsSettled() {
		t.Fatal("accordion did not settle")
	}
}

// The trigger is built once so its hover colour animation is not restarted by
// the daemon's status revisions. The colour must stay put across a refresh.
func TestRulesHeaderHoverDoesNotPulseOnRefresh(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(time.Second)
	label, ok := tt.Find("RULES")
	if !ok {
		t.Fatal("missing rules trigger")
	}
	// A point in the row's padding, left of the chevron and the label.
	p := ui.Point{X: label.X - 6, Y: label.Y + label.H/2}
	tt.MoveTo(p)
	tt.Advance(400 * time.Millisecond) // finish the hover fade
	sample := func() [3]int {
		img := tt.Image()
		r, g, b, _ := img.At(int(p.X), int(p.Y)).RGBA()
		return [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
	}
	before := sample()
	for i := 0; i < 3; i++ {
		a.refreshUI()
		tt.Advance(100 * time.Millisecond)
	}
	after := sample()
	for i := range before {
		if d := after[i] - before[i]; d < -2 || d > 2 {
			t.Fatalf("hover colour changed on refresh: %v -> %v", before, after)
		}
	}
}

// A rule row rebuilt by a filter, a menu or a list refresh must keep its
// hover colour: the hover is app state, not an animation owned by the row.
func TestRuleRowHoverSurvivesARebuild(t *testing.T) {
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
	p := ui.Point{X: 16, Y: row.Y + row.H/2}
	tt.MoveTo(p)
	tt.Advance(400 * time.Millisecond)
	sample := func() [3]int {
		r, g, b, _ := tt.Image().At(int(p.X), int(p.Y)).RGBA()
		return [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
	}
	before := sample()
	for i := 0; i < 3; i++ {
		a.refreshUI()
		tt.Advance(100 * time.Millisecond)
	}
	after := sample()
	for i := range before {
		if d := after[i] - before[i]; d < -2 || d > 2 {
			t.Fatalf("rule row hover changed on rebuild: %v -> %v", before, after)
		}
	}
}

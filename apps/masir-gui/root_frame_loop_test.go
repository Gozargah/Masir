package main

import (
	"testing"
	"time"
)

// A rebuilt root makes a new frame loop; the old component's cleanup must not
// clear it, or springs and page heights stop following the frames.
func TestRootRebuildKeepsTheFrameLoop(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(a.view, panelWidth, 600)
	tt.SetDark(true)
	tt.Frame()
	if a.frameLoop == nil {
		t.Fatal("the frame loop was cleared by the rebuilt root")
	}
}

// The rule editor's footer is part of the page's height from the first
// frames; it must not appear only after the next daemon revision.
func TestRuleEditorFooterIsInsideThePanelFromTheStart(t *testing.T) {
	a := newTestApp(ukServers())
	if !pageTransitionInstalled(a) {
		t.Skip("needs -tags mygo_patched against .mygo-patched; run the patched suite")
	}
	a.motion.instant = false
	a.frameSize = true
	var pending float32
	a.onHeight = func(h float32) { pending = h }
	tt := newTestUI(a.view, panelWidth, 600)
	tt.SetDark(true)
	sync := func() {
		for pending > 0 {
			h := pending
			pending = 0
			tt.Resize(float32(panelWidth), h)
			tt.Frame()
		}
	}
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	sync()
	a.newRule()
	// The footer must be inside the panel on the very frames the page slides
	// in, not only once the height has finished growing.
	for i := 0; i < 20; i++ {
		tt.Advance(16 * time.Millisecond)
		sync()
		winH := float32(tt.Image().Bounds().Dy())
		save, ok := tt.Find("Save rule")
		if !ok {
			t.Fatalf("missing footer buttons on frame %d", i)
		}
		if save.Y+save.H > winH+1 {
			t.Fatalf("footer at %v is outside the panel %.0f high on frame %d", save, winH, i)
		}
	}
}

// A measured page opens at its measured height, not at the page table's
// maximum followed by a pop back down. The window height never passes the
// page and never comes back.
func TestWindowHeightNeverOvershootsAMeasuredPage(t *testing.T) {
	a := newTestApp(ukServers())
	a.frameSize = true
	a.motion.instant = false
	a.refreshUI()
	var heights []float32
	a.onHeight = func(h float32) { heights = append(heights, h) }
	a.refreshUI()
	tt := newTestUI(a.view, panelWidth, 900)
	tt.Frame()
	mainHeight := a.restHeight()
	heights = nil

	a.newRule()
	for i := 0; i < 40; i++ {
		tt.Advance(8 * time.Millisecond)
	}
	tt.Advance(time.Second)

	page := a.restHeight()
	if page <= mainHeight || page > pageOf(ruleEditPath).height {
		t.Fatalf("page rest height %v, main %v", page, mainHeight)
	}
	prev := mainHeight
	for i, h := range heights {
		if h < prev-1 {
			t.Fatalf("the window went back at step %d: %v after %v", i, h, prev)
		}
		if h > page+1 {
			t.Fatalf("the window passed the page at step %d: %v > %v", i, h, page)
		}
		prev = h
	}
	if abs32(prev-page) > 2 {
		t.Fatalf("the window ended at %v, want %v", prev, page)
	}
}

// Opening a filter must not resize the window or move the form scroll after
// the reveal has settled: the scroll is calculated once, at the start.
func TestOpeningAFilterDoesNotResyncAfterTheReveal(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	a.frameSize = true
	var pending float32
	a.onHeight = func(h float32) { pending = h }
	tt := newTestUI(a.view, panelWidth, 600)
	tt.SetDark(true)
	sync := func() {
		for pending > 0 {
			h := pending
			pending = 0
			tt.Resize(float32(panelWidth), h)
			tt.Frame()
		}
	}
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	sync()
	a.newRule()
	tt.Advance(time.Second)
	sync()
	if err := tt.Click("Applications"); err != nil {
		t.Fatal(err)
	}
	var ys []float32
	for i := 0; i < 60; i++ {
		tt.Advance(16 * time.Millisecond)
		sync()
		ys = append(ys, a.rulePage.formScroll.Y())
		if !a.rulePage.reveal && pending == 0 && i > 10 {
			break
		}
	}
	prev := float32(-1)
	for i, y := range ys {
		if prev > 0 && y < prev-0.5 {
			t.Fatalf("the reveal scroll went back at frame %d: %.1f -> %.1f (%v)", i, prev, y, ys)
		}
		prev = y
	}
	settled := a.rulePage.formScroll.Y()
	a.onHeight = func(h float32) {
		pending = h
	}
	for i := 0; i < 40; i++ {
		tt.Advance(16 * time.Millisecond)
		sync()
	}
	if y := a.rulePage.formScroll.Y(); abs32(y-settled) > 0.5 {
		t.Fatalf("the form scrolled again after the reveal: %.1f -> %.1f", settled, y)
	}
	if pending != 0 {
		t.Fatalf("the window resized after the reveal: %.1f", pending)
	}
}

// The first filter on a rule editor grows the page and reveals the filter.
// The scroll target must be chosen once and not drift while the panel opens,
// or the form scrolls, goes back, and lands a second time.
func TestOpeningTheFirstFilterMovesTheScrollOnce(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	a.frameSize = true
	var pending float32
	a.onHeight = func(h float32) { pending = h }
	tt := newTestUI(a.view, panelWidth, 600)
	tt.SetDark(true)
	sync := func() {
		for pending > 0 {
			h := pending
			pending = 0
			tt.Resize(float32(panelWidth), h)
			tt.Frame()
		}
	}
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	sync()
	a.newRule()
	tt.Advance(time.Second)
	sync()
	if closed := a.rulePage.editHeight; closed <= 0 {
		t.Fatalf("the editor measured %v", closed)
	}

	if err := tt.Click("Websites"); err != nil {
		t.Fatal(err)
	}
	var ys, targets []float32
	for i := 0; i < 80; i++ {
		tt.Advance(16 * time.Millisecond)
		sync()
		ys = append(ys, a.rulePage.formScroll.Y())
		if a.rulePage.revealHasTarget {
			targets = append(targets, a.rulePage.revealTargetY)
		}
		if !a.rulePage.reveal && pending == 0 && i > 10 {
			break
		}
	}
	prev := float32(-1)
	for i, y := range ys {
		if prev > 0 && y < prev-0.5 {
			t.Fatalf("the reveal scroll went back at frame %d: %.1f -> %.1f (%v)", i, prev, y, ys)
		}
		prev = y
	}
	if len(targets) > 2 {
		lo, hi := targets[0], targets[0]
		for _, y := range targets[1:] {
			lo, hi = min(lo, y), max(hi, y)
		}
		if hi-lo > 2 {
			t.Fatalf("the reveal target drifted %.1f..%.1f while the panel opened", lo, hi)
		}
	}
	if a.rulePage.editHeight <= a.rulePage.formScroll.MaxY() {
		t.Fatalf("the editor did not grow for the opened filter: height %v, scroll max %v", a.rulePage.editHeight, a.rulePage.formScroll.MaxY())
	}
}

// Closing the filter must give the editor its old height back. The page has
// been sized for the reveal; clearing the filter is what restores the page.
func TestClosingAFilterGivesTheEditorItsHeightBack(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	a.frameSize = true
	var pending float32
	a.onHeight = func(h float32) { pending = h }
	tt := newTestUI(a.view, panelWidth, 600)
	tt.SetDark(true)
	sync := func() {
		for pending > 0 {
			h := pending
			pending = 0
			tt.Resize(float32(panelWidth), h)
			tt.Frame()
		}
	}
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	sync()
	a.newRule()
	tt.Advance(time.Second)
	sync()
	closed := a.rulePage.editHeight
	if closed <= 0 {
		t.Fatalf("the editor measured %v", closed)
	}
	step := func(frames int) {
		for i := 0; i < frames; i++ {
			tt.Advance(16 * time.Millisecond)
			sync()
			if !a.rulePage.reveal && pending == 0 && i > 10 {
				return
			}
		}
	}
	if err := tt.Click("Websites"); err != nil {
		t.Fatal(err)
	}
	step(80)
	if h := a.rulePage.editHeight; h <= closed+20 {
		t.Fatalf("the editor stayed at %v with the filter open, closed height %v", h, closed)
	}
	if err := tt.Click("Websites"); err != nil {
		t.Fatal(err)
	}
	step(80)
	if h := a.rulePage.editHeight; abs32(h-closed) > 1 {
		t.Fatalf("closing the filter left the editor at %v, want %v", h, closed)
	}
	if pending != 0 {
		t.Fatalf("the window still asks to resize to %.1f", pending)
	}
}

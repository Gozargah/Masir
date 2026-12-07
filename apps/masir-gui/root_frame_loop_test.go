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

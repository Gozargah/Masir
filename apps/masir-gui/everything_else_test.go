package main

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// openElse opens the rules and the choices under them, if they aren't. It finds the row by its
// whole name: with Direct, the header says "Everything else" as well.
func openElse(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if !tt.HasText("Add rule") {
		click(t, tt, "RULES")
	}
	if _, ok := tt.AccessByRole(ui.RoleRadio, "Proxy"); ok {
		return
	}
	for _, name := range []string{"Everything else: Proxy", "Everything else: Direct"} {
		if n, ok := tt.AccessByRole(ui.RoleButton, name); ok {
			tt.ClickAt(ui.Point{X: n.Bounds.X + n.Bounds.W/2, Y: n.Bounds.Y + n.Bounds.H/2})
			tt.Advance(time.Second)
			return
		}
	}
	t.Fatalf("no row for everything else: %q", tt.Texts())
}

// pickElse picks where everything else goes.
func pickElse(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	openElse(t, tt)
	n, _ := tt.AccessByRole(ui.RoleRadio, name)
	tt.ClickAt(ui.Point{X: n.Bounds.X + n.Bounds.W/2, Y: n.Bounds.Y + n.Bounds.H/2})
	tt.Advance(time.Second)
}

// elsePicked reports whether the row, which its choices closed again, names the destination.
func elsePicked(tt *ui.Tester, name string) bool {
	_, ok := tt.AccessByRole(ui.RoleButton, "Everything else: "+name)
	return ok
}

// The header speaks up only when the rest goes around the proxy, with the rules open as well.
func TestRulesHeaderSaysWhenTheRestIsDirect(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	said := func() (n int) {
		for _, text := range tt.Texts() {
			if text == "Everything else" {
				n++
			}
		}
		return n
	}
	if said() != 0 || tt.HasText("Proxy") {
		t.Fatalf("the proxy is mentioned: %q", tt.Texts())
	}
	a.setFallback(pb.Fallback_FALLBACK_DIRECT)
	tt.Frame()
	if said() != 1 || !tt.HasText("Direct") {
		t.Fatalf("closed: %q", tt.Texts())
	}
	click(t, tt, "RULES")
	if said() != 2 { // the header, and the last row
		t.Fatalf("open: %q", tt.Texts())
	}
	a.setFallback(pb.Fallback_FALLBACK_PROXY)
	tt.Frame()
	if said() != 1 {
		t.Fatalf("open, back to the proxy: %q", tt.Texts())
	}
}

func TestEverythingElseTellsAScreenReaderWhatIsPicked(t *testing.T) {
	a := newTestApp(ukServers())
	a.status.Settings.Fallback = pb.Fallback_FALLBACK_DIRECT
	tt := tester(a)
	openElse(t, tt)
	for name, want := range map[string]bool{"Proxy": false, "Direct": true} {
		if got, ok := tt.AccessByRole(ui.RoleRadio, name); !ok || got.Checked != want {
			t.Errorf("%q: found %v, checked %v, want %v", name, ok, got.Checked, want)
		}
	}
}

// With no rule to match there is no "else", and Direct means nothing uses the proxy.
func TestEverythingWithoutRules(t *testing.T) {
	f := ukServers()
	f.rules = nil
	f.status.Settings.Fallback = pb.Fallback_FALLBACK_DIRECT
	a := newTestApp(f)
	tt := tester(a)
	if !tt.HasText("NO RULES") || !tt.HasText("Everything") || tt.HasText("Everything else") {
		t.Fatalf("closed: %q", tt.Texts())
	}
	click(t, tt, "NO RULES")
	if !tt.HasText("Nothing uses the proxy until you add one.") {
		t.Fatalf("open: %q", tt.Texts())
	}
}

// Nothing in the panel pauses the rules, but the command line and an earlier version's switch
// do. The header says so and is the way back.
func TestPausedRulesCanBeResumed(t *testing.T) {
	f := ukServers()
	f.status.Settings.RulesEnabled = false
	a := newTestApp(f)
	tt := tester(a)
	click(t, tt, "RULES, PAUSED")
	if !tt.HasText("Everything") || tt.HasText("Everything else") || !tt.HasText("Resume") {
		t.Fatalf("paused, open: %q", tt.Texts())
	}
	click(t, tt, "RULES, PAUSED") // closed
	click(t, tt, "Resume")
	if !f.called("rules enabled on") || tt.HasText("RULES, PAUSED") {
		t.Fatalf("calls = %v, texts = %q", f.calls, tt.Texts())
	}
	if a.open == sectionRules {
		t.Fatal("Resume also opened the rules")
	}
}

// The window follows the choices as they unfold, and ends at the page's own height.
func TestEverythingElseUnfoldsWithTheWindow(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	tt.Resize(float32(panelWidth), 900)
	click(t, tt, "RULES")
	a.motion.instant = false
	var asked []float32
	a.onHeight, a.frameSize = func(h float32) { asked = append(asked, h) }, true
	before := a.mainHeight
	for _, want := range []bool{true, false} {
		asked = nil
		if err := tt.Click("Everything else"); err != nil {
			t.Fatal(err)
		}
		moved := false
		for range 80 {
			tt.Advance(8 * time.Millisecond)
			if x := a.motion.elsePicker.x; x > 0.01 && x < 0.99 {
				moved = true
			}
		}
		if !moved || !a.motion.settled() || a.choosingElse != want {
			t.Fatalf("open %v: moved %v, settled %v", want, moved, a.motion.settled())
		}
		if len(asked) < 3 || abs32(asked[len(asked)-1]-a.mainHeight) > 0.5 {
			t.Fatalf("open %v: the window went %v, the page is %v", want, asked, a.mainHeight)
		}
		for i := 1; i < len(asked); i++ {
			if d := asked[i] - asked[i-1]; (want && d < -1) || (!want && d > 1) {
				t.Fatalf("open %v: the window went back: %v", want, asked)
			}
		}
	}
	if abs32(a.mainHeight-before) > 0.5 {
		t.Fatalf("closed again the page is %v, it was %v", a.mainHeight, before)
	}
}

// Closing the rules closes the choices too: they don't wait there for the next time.
func TestClosingTheRulesClosesTheChoices(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	openElse(t, tt)
	click(t, tt, "RULES")
	if a.choosingElse || a.motion.elsePicker.x != 0 {
		t.Fatal("the choices stayed open")
	}
}

// Whenever the choices open or close, also while the rules are still on their way, the window
// is as tall as the page drawn in it: neither cuts the footer off nor runs ahead of it.
func TestChoicesMovingWithTheRulesKeepTheWindowExact(t *testing.T) {
	const frame = 16 * time.Millisecond
	follow := func(t *testing.T, what string, a *app, tt *ui.Tester, asked *float32) {
		t.Helper()
		for i := range 80 {
			*asked = 0
			tt.Advance(frame)
			if *asked > 0 && abs32(*asked-a.mainHeight) > 0.5 {
				t.Fatalf("%s, frame %d: the window is %v, the page %v", what, i, *asked, a.mainHeight)
			}
		}
		if !a.motion.settled() {
			t.Fatalf("%s: still moving", what)
		}
	}
	during := 0
	for wait := range 16 {
		a := newTestApp(ukServers())
		tt := tester(a)
		tt.Resize(float32(panelWidth), 900)
		tt.Frame()
		a.motion.instant = false
		var asked float32
		a.onHeight, a.frameSize = func(h float32) { asked = h }, true
		if err := tt.Click("RULES"); err != nil {
			t.Fatal(err)
		}
		for range wait {
			tt.Advance(frame)
		}
		moving := !a.motion.listsSettled()
		if tt.Click("Everything else") != nil {
			continue // not unfolded far enough to be clicked
		}
		if moving {
			during++
		}
		follow(t, "opening", a, tt, &asked)
		if !a.choosingElse {
			t.Fatalf("after %d frames the choices didn't open", wait)
		}
		if err := tt.Click("RULES"); err != nil {
			t.Fatal(err)
		}
		follow(t, "closing both", a, tt, &asked)
	}
	if during == 0 {
		t.Fatal("no click came while the rules were moving")
	}
}

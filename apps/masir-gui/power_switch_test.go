package main

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// knobSpan is where the white knob of a switch starts and ends, from its left edge.
func knobSpan(t *testing.T, tt *ui.Tester, sw ui.Rect) (left, right float32) {
	t.Helper()
	im := tt.Image()
	left, right = -1, -1
	for x := float32(0); x < sw.W; x++ {
		r, g, b, _ := im.At(int(sw.X+x), int(sw.Y+sw.H/2)).RGBA()
		if r>>8 > 235 && g>>8 > 235 && b>>8 > 235 {
			if left < 0 {
				left = x
			}
			right = x + 1
		}
	}
	if left < 0 {
		t.Fatal("no knob in the switch")
	}
	return left, right
}

func connectedApp() (*fakeDaemon, *app) {
	f := ukServers()
	f.status.Settings.Power, f.status.XrayRunning = true, true
	return f, newTestApp(f)
}

func powerSwitchRect(t *testing.T, tt *ui.Tester) ui.Rect {
	t.Helper()
	sw, ok := tt.Find("Connect")
	if !ok {
		t.Fatalf("no power switch: %v", tt.Texts())
	}
	return sw
}

// The pressed knob stretches towards the middle, never past the end it rests at.
func TestPressedSwitchStretchesTowardsTheMiddle(t *testing.T) {
	for _, on := range []bool{false, true} {
		a := newTestApp(ukServers())
		if on {
			_, a = connectedApp()
		}
		tt := tester(a)
		sw := powerSwitchRect(t, tt)
		left, right := knobSpan(t, tt, sw)
		at := ui.Point{X: sw.X + sw.W/2, Y: sw.Y + sw.H/2}
		tt.PressButton(at, 0, 1)
		for range 40 {
			tt.Frame()
			l, r := knobSpan(t, tt, sw)
			if on && (r > right+1 || r < right-1) || !on && (l < left-1 || l > left+1) {
				t.Fatalf("on=%v: the pressed knob left its edge: %v-%v, at rest %v-%v", on, l, r, left, right)
			}
		}
		l, r := knobSpan(t, tt, sw)
		if r-l < right-left+2 {
			t.Fatalf("on=%v: the knob did not stretch: %v-%v, at rest %v-%v", on, l, r, left, right)
		}
	}
}

// The header changes on the same click, and the knob must still slide, not jump.
func TestPowerSwitchSlidesAndStaysUsable(t *testing.T) {
	_, a := connectedApp()
	release := held(a)
	tt := tester(a)
	sw := powerSwitchRect(t, tt)
	start, _ := knobSpan(t, tt, sw)
	if err := tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	between, last := 0, start
	for range 40 {
		tt.Frame()
		x, _ := knobSpan(t, tt, sw)
		if x > last+1 {
			t.Fatalf("the knob went back from %v to %v", last, x)
		}
		if x < start-1 && x > 3 {
			between++
		}
		last = x
	}
	if between < 3 || last > 3 {
		t.Fatalf("the knob did not slide to the left: %d frames between, ends at %v", between, last)
	}
	if err := tt.Click("Connect"); err != nil {
		t.Fatalf("the switch is locked while the daemon works: %v", err)
	}
	tt.Advance(time.Second)
	if x, _ := knobSpan(t, tt, sw); x < start-1 {
		t.Fatalf("the second click did not move the knob back: %v", x)
	}
	release()
}

// powerCalls is what the daemon was asked, in order.
func powerCalls(f *fakeDaemon) string {
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "power ") {
			out = append(out, strings.TrimPrefix(c, "power "))
		}
	}
	return strings.Join(out, " ")
}

func TestLatestPowerChoiceWins(t *testing.T) {
	for _, tc := range []struct {
		name    string
		choices []bool
		calls   string
		ends    bool
	}{
		{"one", []bool{false}, "off", false},
		{"changed back", []bool{false, true}, "off on", true},
		{"changed back twice", []bool{false, true, false}, "off", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, a := connectedApp()
			release := held(a)
			for _, on := range tc.choices {
				a.setPower(on)
			}
			release()
			if got := powerCalls(f); got != tc.calls {
				t.Fatalf("the daemon was asked %q, want %q", got, tc.calls)
			}
			if a.busy != "" || a.powerSending || a.switchOn() != tc.ends {
				t.Fatalf("busy=%q sending=%v on=%v, want on=%v at rest", a.busy, a.powerSending, a.switchOn(), tc.ends)
			}
		})
	}
}

func TestRefusedPowerChoiceGoesBack(t *testing.T) {
	f, a := connectedApp()
	f.failPow = errFake
	tt := tester(a)
	sw := powerSwitchRect(t, tt)
	start, _ := knobSpan(t, tt, sw)
	if err := tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if x, _ := knobSpan(t, tt, sw); x < start-1 || !a.switchOn() {
		t.Fatalf("the switch stayed off after a refusal: knob at %v, on=%v", x, a.switchOn())
	}
}

// A normal toggle goes straight to the state the person chose. Only one that takes long
// says what it is waiting for.
func TestHeaderNamesTheWaitOnlyWhenItIsLong(t *testing.T) {
	for _, tc := range []struct {
		on                      bool
		title, detail, waiting  string
		waitingTitle, trayState string
	}{
		{true, "Connected", "00:00:00", "Starting core...", "Connecting…", "Connected"},
		{false, "Disconnected", "Ready to connect", "Stopping core...", "Disconnecting…", "Disconnected"},
	} {
		f := ukServers()
		f.status.Settings.Power, f.status.XrayRunning = !tc.on, !tc.on
		a := newTestApp(f)
		var late []func()
		powerSlowAfter = func(d time.Duration, fn func()) {
			if d != powerGrace {
				t.Fatalf("waits %v", d)
			}
			late = append(late, fn)
		}
		release := held(a)
		tt := tester(a)
		if err := tt.Click("Connect"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if !tt.HasText(tc.title) || !tt.HasText(tc.detail) || tt.HasText(tc.waiting) {
			t.Fatalf("on=%v: right after the click: %q", tc.on, tt.Texts())
		}
		if got := a.trayFooterState().state; got != tc.trayState {
			t.Fatalf("on=%v: tray says %q", tc.on, got)
		}
		if a.trayLit() != tc.on || !strings.Contains(a.tooltip(), tc.trayState) {
			t.Fatalf("on=%v: tray icon %v, tooltip %q", tc.on, a.trayLit(), a.tooltip())
		}
		late[0]()
		tt.Frame()
		if !tt.HasText(tc.waitingTitle) || !tt.HasText(tc.waiting) {
			t.Fatalf("on=%v: after %v: %q", tc.on, powerGrace, tt.Texts())
		}
		if got := a.trayFooterState().state; got != tc.waitingTitle {
			t.Fatalf("on=%v: tray says %q after %v", tc.on, got, powerGrace)
		}

		// The next choice starts over, and the old timer no longer speaks for it.
		a.setPower(!tc.on)
		late[0]()
		if a.powerSlow || !a.powerSettling() {
			t.Fatalf("on=%v: a new choice is called slow by the one before it", tc.on)
		}
		release()
		// Answered: a timer still to come has nothing left to say.
		late[len(late)-1]()
		if a.powerSlow {
			t.Fatalf("on=%v: an accepted choice is called slow", tc.on)
		}
	}
}

// Masir is on but can't start, and the daemon tries again on its own. The header says so
// without a pulse, and one click, here or in the tray, ends the tries.
func TestAFailedStartCanBeTurnedOff(t *testing.T) {
	failed := func() (*fakeDaemon, *app) {
		f := ukServers()
		f.status.Settings.Power = true
		f.status.LastError = "failed to start Xray: listen tcp 127.0.0.1:7890: bind: address already in use"
		return f, newTestApp(f)
	}
	f, a := failed()
	tt := tester(a)
	if !tt.HasText("Retrying…") || tt.HasText("Connecting...") || tt.HasText("Connecting…") {
		t.Fatalf("header: %q", tt.Texts())
	}
	if _, _, _, pulse := a.statusText(); pulse {
		t.Fatal("the header still pulses")
	}
	if left, _ := knobSpan(t, tt, powerSwitchRect(t, tt)); left < 10 {
		t.Fatalf("the switch stands at off: knob at %v", left)
	}
	if a.trayLit() {
		t.Fatal("the tray icon says connected")
	}
	if err := tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if got := powerCalls(f); got != "off" {
		t.Fatalf("the daemon was asked %q", got)
	}
	if !tt.HasText("Disconnected") || a.trayFooterState().state != "Disconnected" {
		t.Fatalf("after the click: %q, tray %q", tt.Texts(), a.trayFooterState().state)
	}

	f, a = failed()
	item := (&shell{a: a}).connectMenuItem()
	if item.Label != "Couldn't connect" || a.trayFooterState().state != "Couldn't connect" {
		t.Fatalf("tray item %q, footer %q", item.Label, a.trayFooterState().state)
	}
	item.Click(item, nil)
	if got := powerCalls(f); got != "off" {
		t.Fatalf("the tray asked %q", got)
	}

	// Without an error the daemon is still on its first try.
	f, a = failed()
	f.status = proto.Clone(f.status).(*pb.Status)
	f.status.LastError = ""
	a.applyStatus(f.status)
	if title, _, _, pulse := a.statusText(); title != "Connecting..." || !pulse || a.switchOn() {
		t.Fatalf("first try: %q pulse=%v on=%v", title, pulse, a.switchOn())
	}
}

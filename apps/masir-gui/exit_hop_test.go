package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func exitOff(st *pb.Status) {
	st.Settings.ExitHop = pb.ExitHop_EXIT_HOP_NONE
	st.ExitHop = &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_OFF}
}

func exitOn(st *pb.Status, state pb.ExitHopState) {
	st.Settings.ExitHop, st.Settings.Power, st.XrayRunning = pb.ExitHop_EXIT_HOP_WARP, true, true
	st.ExitHop = &pb.ExitHopStatus{State: state, HasDevice: true}
}

func exitChecking(st *pb.Status) { exitOn(st, pb.ExitHopState_EXIT_HOP_STATE_CHECKING) }

func exitUp(st *pb.Status) {
	exitOn(st, pb.ExitHopState_EXIT_HOP_STATE_UP)
	st.ExitHop.Ip, st.ExitHop.Country = "104.28.1.2", "DE"
	st.ExitHop.Transport = pb.ExitTransport_EXIT_TRANSPORT_HTTP3
}

func exitUpSlower(st *pb.Status) {
	exitUp(st)
	st.ExitHop.Transport = pb.ExitTransport_EXIT_TRANSPORT_HTTP2
}

func exitWARPDown(st *pb.Status) {
	exitOn(st, pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN)
	st.ExitHop.Error = "the server answers, but WARP behind it doesn't"
}

// tell sends the app a status changed by edit, as the daemon's stream would.
func tell(a *app, edit func(*pb.Status)) {
	st := proto.Clone(a.status).(*pb.Status)
	edit(st)
	a.applyStatus(st)
	a.refreshUI()
}

func exitHopShot(edit func(*pb.Status)) func(*app, *ui.Tester) {
	return func(a *app, tt *ui.Tester) {
		tell(a, edit)
		tt.Frame()
		tt.Advance(1200 * time.Millisecond)
	}
}

func exitHopSettingsShot(edit func(*pb.Status)) func(*app, *ui.Tester) {
	return func(a *app, tt *ui.Tester) {
		tell(a, edit)
		_ = tt.Click("Settings")
		tt.Advance(time.Second)
		tt.Scroll(ui.Point{X: panelWidth / 2, Y: 300}, 0, 430)
		tt.Advance(time.Second)
	}
}

// newExitApp is an app on a daemon that has the exit hop, in the state edit leaves it.
func newExitApp(edit func(*pb.Status)) (*fakeDaemon, *app) {
	f := ukServers()
	edit(f.status)
	return f, newTestApp(f)
}

func hasTextLike(tt *ui.Tester, part string) bool {
	for _, s := range tt.Texts() {
		if strings.Contains(s, part) {
			return true
		}
	}
	return false
}

func pickExitHop(t *testing.T, tt *ui.Tester, from, to string) {
	t.Helper()
	clickInSettings(t, tt, from)
	tt.Advance(100 * time.Millisecond)
	if err := tt.Click(to); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
}

func TestExitHopIsHiddenWithAnOlderDaemon(t *testing.T) {
	a := newTestApp(ukServers()) // its settings say nothing about the hop
	if tt := openSettings(t, a); hasTextLike(tt, "EXIT HOP") || hasTextLike(tt, "PROXY PATH") {
		t.Error("the setting is offered by a daemon that doesn't have it")
	}
	if tt := tester(newTestApp(ukServers())); hasTextLike(tt, "WARP") {
		t.Errorf("the main page mentions WARP: %q", tt.Texts())
	}
}

func TestExitHopSettingTurnsWARPOnAndOff(t *testing.T) {
	f, a := newExitApp(exitOff)
	tt := openSettings(t, a)
	pickExitHop(t, tt, "None", "WARP")
	if !f.called("exit hop EXIT_HOP_WARP") {
		t.Fatalf("calls = %v", f.calls)
	}
	tell(a, exitUp)
	tt.Frame()
	if !tt.HasText("On. Sites see Germany • 104.28.1.2") {
		t.Fatalf("no state in %q", tt.Texts())
	}
	pickExitHop(t, tt, "WARP", "None")
	if !f.called("exit hop EXIT_HOP_NONE") {
		t.Fatalf("calls = %v", f.calls)
	}
}

// A refusal says why under the setting, puts the drop-down back, and raises no toast.
func TestRefusedExitHopSaysWhyInPlace(t *testing.T) {
	f, a := newExitApp(exitOff)
	f.failSettings = errors.New("turn masir on first: a WARP device is registered through the selected server, never directly")
	tt := openSettings(t, a)
	pickExitHop(t, tt, "None", "WARP")
	if a.exitHop() != "none" || !slices.Contains(tt.Texts(), "None") || slices.Contains(tt.Texts(), "WARP") {
		t.Errorf("the refused choice still shows: %q", tt.Texts())
	}
	if !hasTextLike(tt, "Connect first.") {
		t.Errorf("no reason in %q", tt.Texts())
	}
	if len(a.notices) != 0 {
		t.Errorf("a refusal under its field also raised a toast: %v", a.notices)
	}
	// The reason was about being disconnected.
	tell(a, func(st *pb.Status) { st.Settings.Power, st.XrayRunning = true, true })
	tt.Frame()
	if hasTextLike(tt, "Connect first.") {
		t.Error("the reason outlived the connection it was about")
	}
}

// slowExitDaemon answers a change of the hop when told to, or when the app gives up on it.
type slowExitDaemon struct {
	*fakeDaemon
	asked  chan pb.ExitHop
	answer chan struct{}
}

func (d *slowExitDaemon) UpdateSettings(ctx context.Context, r *pb.UpdateSettingsRequest, _ ...grpc.CallOption) (*pb.UpdateSettingsResponse, error) {
	d.asked <- r.GetExitHop()
	select {
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	case <-d.answer:
		return &pb.UpdateSettingsResponse{}, nil
	}
}

// Two requests on their way at once can reach the daemon in either order. So the last choice
// is sent when the one before it has ended, and ends it: that one may be waiting for
// Cloudflare.
func TestQuickExitHopChoicesReachTheDaemonInOrder(t *testing.T) {
	const none, on = pb.ExitHop_EXIT_HOP_NONE, pb.ExitHop_EXIT_HOP_WARP
	for name, choices := range map[string][]pb.ExitHop{
		"off and on": {none, on}, "on and off": {on, none}, "on, off and on": {on, none, on},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := newExitApp(exitUp)
			d := &slowExitDaemon{f, make(chan pb.ExitHop, len(choices)), make(chan struct{})}
			a.d = d
			ui := make(chan func(), 8)
			a.async = func(fn func()) { go fn() }
			a.post = func(fn func()) { ui <- fn }
			for i, hop := range choices {
				a.setExitHop(map[pb.ExitHop]string{none: "none", on: "warp"}[hop])
				if i == 0 {
					<-d.asked
				}
			}
			select {
			case hop := <-d.asked:
				t.Fatalf("%v was sent while the first request was on its way", hop)
			case <-time.After(50 * time.Millisecond):
			}
			(<-ui)() // the first request ended, without an answer
			last := choices[len(choices)-1]
			if hop := <-d.asked; hop != last {
				t.Fatalf("sent %v, want %v", hop, last)
			}
			d.answer <- struct{}{}
			(<-ui)()
			if hop, ok := a.pend.exitHop.get(); !ok || hop != last || a.pend.exitHop.inFlight() || a.exit.err != "" {
				t.Fatalf("shows %v (%v), in flight %v, error %q", hop, ok, a.pend.exitHop.inFlight(), a.exit.err)
			}
			if len(d.asked) != 0 {
				t.Fatal("sent once more")
			}
		})
	}
}

func TestExitHopShowsRegistration(t *testing.T) {
	_, a := newExitApp(exitOff)
	var finish []func()
	a.async = func(fn func()) { finish = append(finish, fn) }
	tt := openSettings(t, a)
	const registering = "Registering a WARP device through your server…"
	pickExitHop(t, tt, "None", "WARP")
	if !tt.HasText(registering) {
		t.Fatalf("no progress in %q", tt.Texts())
	}
	if a.exitHopOn() {
		t.Error("the path is claimed before the daemon has it")
	}
	for _, fn := range finish {
		fn()
	}
	tell(a, func(st *pb.Status) {
		st.ExitHop.Error = "Cloudflare didn't answer through the server"
	})
	tt.Frame()
	if tt.HasText(registering) || !hasTextLike(tt, "The last try failed.") {
		t.Errorf("a failed registration isn't told: %q", tt.Texts())
	}
	// Started from the command line, it shows here too.
	tell(a, func(st *pb.Status) {
		st.ExitHop = &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_REGISTERING}
	})
	tt.Frame()
	if !tt.HasText(registering) {
		t.Errorf("a registration started elsewhere isn't shown: %q", tt.Texts())
	}
}

func TestNewWARPDevice(t *testing.T) {
	f, a := newExitApp(func(st *pb.Status) {
		exitOn(st, pb.ExitHopState_EXIT_HOP_STATE_NO_DEVICE)
		st.ExitHop.HasDevice = false
		st.ExitHop.Error = "no WARP device is registered"
	})
	f.failRenew = errors.New("Cloudflare is refusing new devices")
	tt := openSettings(t, a)
	clickInSettings(t, tt, "Get New WARP Device")
	tt.Frame()
	if !f.called("renew exit device") || a.exit.renewing {
		t.Fatalf("calls = %v, renewing %v", f.calls, a.exit.renewing)
	}
	if !hasTextLike(tt, "Cloudflare isn't taking new devices") || len(a.notices) != 0 {
		t.Errorf("texts %q, notices %v", tt.Texts(), a.notices)
	}
}

// A renewal that fails leaves the hop as it was, and the daemon says so when it is back from
// registering. That status can come after the refusal, which must stay to be read.
func TestFailedRenewalIsStillToldWhenTheHopWorks(t *testing.T) {
	f, a := newExitApp(exitUp)
	f.failRenew = errors.New("Cloudflare is refusing new devices")
	registering := func(st *pb.Status) {
		st.ExitHop = &pb.ExitHopStatus{State: pb.ExitHopState_EXIT_HOP_STATE_REGISTERING, HasDevice: true}
	}
	const why = "Cloudflare isn't taking new devices"
	tt := openSettings(t, a)
	tell(a, registering)
	a.renewExitDevice()
	tell(a, exitUp)
	tt.Frame()
	if !hasTextLike(tt, why) {
		t.Fatalf("the refusal is gone: %q", tt.Texts())
	}
	// It is old news once the hop itself has some.
	tell(a, exitWARPDown)
	tt.Frame()
	if hasTextLike(tt, why) || !hasTextLike(tt, "WARP doesn't answer behind it") {
		t.Errorf("the refusal hides how the hop is doing: %q", tt.Texts())
	}
	a.renewExitDevice()
	tell(a, registering)
	tell(a, func(st *pb.Status) { exitUp(st); st.ActiveConfigId = "c2" })
	if a.exit.err != "" {
		t.Error("the refusal outlived the server it was about")
	}
}

// A renewal can take half a minute. What it says about the server it went through is no news
// for the one the person has moved to, and would hide how that one does.
func TestFailedRenewalOfAnotherServerIsNotTold(t *testing.T) {
	const why = "Cloudflare isn't taking new devices"
	for name, tc := range map[string]struct {
		meanwhile func(*pb.Status)
		told      bool
	}{
		"another server":          {func(st *pb.Status) { st.ActiveConfigId = "c2" }, false},
		"disconnected":            {func(st *pb.Status) { st.Settings.Power = false }, false},
		"the hop turned off":      {exitOff, false},
		"the hop broke meanwhile": {exitWARPDown, true},
		"nothing":                 {func(*pb.Status) {}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := newExitApp(exitUp)
			f.failRenew = errors.New("Cloudflare is refusing new devices")
			var finish []func()
			a.async = func(fn func()) { finish = append(finish, fn) }
			a.renewExitDevice()
			tell(a, tc.meanwhile)
			for _, fn := range finish {
				fn()
			}
			if a.exit.renewing || strings.Contains(a.exit.err, why) != tc.told {
				t.Errorf("renewing %v, says %q; told: want %v", a.exit.renewing, a.exit.err, tc.told)
			}
		})
	}
}

// Restoring the defaults first asks the daemon for them. A choice of the exit hop that the
// person makes in that time is the later one.
func TestRestoredDefaultsDontUndoALaterExitHop(t *testing.T) {
	for name, tc := range map[string]struct {
		before, during string // the person's choices
		want           []string
	}{
		"nothing else":        {"", "", []string{"exit hop EXIT_HOP_NONE"}},
		"WARP while it loads": {"", "warp", []string{"exit hop EXIT_HOP_WARP"}},
		"WARP before":         {"warp", "", []string{"exit hop EXIT_HOP_WARP", "exit hop EXIT_HOP_NONE"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := newExitApp(exitUp)
			f.defaultExitHop = pb.ExitHop_EXIT_HOP_NONE
			var work []func()
			a.async = func(fn func()) { work = append(work, fn) }
			run := func() {
				for len(work) > 0 {
					fn := work[0]
					work = work[1:]
					fn()
				}
			}
			if tc.before != "" {
				a.setExitHop(tc.before)
				run()
			}
			a.restoreDefaults()
			asked := work
			work = nil
			if tc.during != "" {
				a.setExitHop(tc.during)
				run()
			}
			work = append(work, asked...)
			run()
			var got []string
			for _, call := range f.calls {
				if strings.HasPrefix(call, "exit hop") {
					got = append(got, call)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the daemon heard %q, want %q", got, tc.want)
			}
			if !f.called("port 7890") {
				t.Errorf("the other defaults weren't restored: %q", f.calls)
			}
		})
	}
}

func TestSettingsCountRulesThatLeaveElsewhere(t *testing.T) {
	_, a := newExitApp(func(st *pb.Status) { exitUp(st); st.ExitHop.OtherExitRules = 2 })
	if tt := openSettings(t, a); !tt.HasText(otherExitRules(2)) {
		t.Errorf("no count in %q", tt.Texts())
	}
}

// The app says that WARP may be slow here, and nothing about protocols.
func TestSettingsSayWhenWARPIsSlower(t *testing.T) {
	_, a := newExitApp(exitUpSlower)
	tt := openSettings(t, a)
	if !tt.HasText(exitHopSlower) {
		t.Errorf("no word about it in %q", tt.Texts())
	}
	// Nor does it blame the server: HTTP/3 may only have been slow when it was tried.
	for _, jargon := range []string{"UDP", "HTTP/", "MASQUE", "server allows"} {
		if hasTextLike(tt, jargon) {
			t.Errorf("%s in %q", jargon, tt.Texts())
		}
	}
	for name, edit := range map[string]func(*pb.Status){
		"the usual way": exitUp,
		"an answer from a daemon that doesn't say": func(st *pb.Status) {
			exitUp(st)
			st.ExitHop.Transport = pb.ExitTransport_EXIT_TRANSPORT_UNSPECIFIED
		},
		"a hop that is down": func(st *pb.Status) {
			exitWARPDown(st)
			st.ExitHop.Transport = pb.ExitTransport_EXIT_TRANSPORT_HTTP2
		},
	} {
		tell(a, edit)
		tt.Frame()
		if tt.HasText(exitHopSlower) {
			t.Errorf("%s is called slower", name)
		}
	}
}

func TestMainPageShowsThePath(t *testing.T) {
	const through, blocked = "→ WARP → internet", "→ WARP"
	for _, tc := range []struct {
		name       string
		edit       func(*pb.Status)
		path       string
		title      string
		want, deny string
	}{
		{"off", exitOff, "", "Disconnected", "", "WARP"},
		{"up", exitUp, through, "Connected", "Sites see Germany • 104.28.1.2", "Blocked"},
		{"checking", exitChecking, through, "Connected", "Checking WARP…", "Sites see"},
		{"exit down", exitWARPDown, blocked, "Connection issue", "Your server works, but WARP doesn't answer behind it.", "Sites see"},
		{"server down", func(st *pb.Status) {
			exitOn(st, pb.ExitHopState_EXIT_HOP_STATE_SERVER_DOWN)
			st.ExitHop.Error = "the selected server doesn't answer"
		}, blocked, "Connection issue", "Your server doesn't answer. Try another one.", "Sites see"},
		{"direct mode", func(st *pb.Status) {
			exitUp(st)
			st.Settings.Fallback = pb.Fallback_FALLBACK_DIRECT
		}, through, "Connected", "Proxied sites see Germany • 104.28.1.2", "Blocked"},
		{"disconnected", func(st *pb.Status) {
			exitOn(st, pb.ExitHopState_EXIT_HOP_STATE_IDLE)
			st.Settings.Power, st.XrayRunning = false, false
		}, through, "Disconnected", "Path for proxied traffic", "Sites see"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, a := newExitApp(tc.edit)
			tt := tester(a)
			path := ""
			for _, s := range tt.Texts() {
				if strings.HasPrefix(s, "→ WARP") {
					path = s
				}
			}
			if path != tc.path || !tt.HasText(tc.title) {
				t.Errorf("path %q, want %q with %q in %q", path, tc.path, tc.title, tt.Texts())
			}
			if !hasTextLike(tt, tc.want) || hasTextLike(tt, tc.deny) {
				t.Errorf("want %q and not %q in %q", tc.want, tc.deny, tt.Texts())
			}
		})
	}
}

// What the daemon learned about one server isn't shown for the next.
func TestPathIsCheckedAgainForAnotherServer(t *testing.T) {
	_, a := newExitApp(exitUp)
	tt := tester(a)
	a.pend.active.set(serverKey{"s1", "c2"})
	a.refreshUI()
	tt.Frame()
	if hasTextLike(tt, "Sites see") || !tt.HasText("Checking WARP…") || !tt.HasText(ltr("Germany")) {
		t.Errorf("the old exit shows for the new server: %q", tt.Texts())
	}
}

func TestExitHopIsPartOfTheConnection(t *testing.T) {
	_, a := newExitApp(exitUp)
	good := func() {
		a.connection = connectionState{checked: true, internetOK: true, proxyOK: true, proxyTested: true, identity: a.connectionIdentity()}
	}
	good()
	if msg, ok := a.connectionMessage(); !ok {
		t.Fatalf("a working hop reads %q", msg)
	}
	if !strings.Contains(a.tooltip(), "→ WARP)") {
		t.Errorf("tooltip %q hides the hop", a.tooltip())
	}
	for name, edit := range map[string]func(*pb.Status){
		"off": func(st *pb.Status) { exitOff(st) }, "down": exitWARPDown, "checking": exitChecking,
		"another country": func(st *pb.Status) { st.ExitHop.Country = "NL" },
	} {
		tell(a, exitUp)
		good()
		tell(a, edit)
		if a.connection.checked {
			t.Errorf("%s: a check of the old path still counts", name)
		}
	}
	tell(a, exitWARPDown)
	if msg, ok := a.connectionMessage(); ok || !strings.HasPrefix(msg, "WARP doesn't answer") {
		t.Errorf("a dead hop reads %q", msg)
	}
	if a.trayFooterState().tone != "degraded" {
		t.Error("the tray calls a dead hop healthy")
	}
	if a.healthyConnection(time.Now()) {
		t.Error("a dead hop counts as a healthy connection")
	}
}

// The window takes the row's height when it comes, and gives it back.
func TestPathRowResizesThePanel(t *testing.T) {
	_, a := newExitApp(exitOff)
	tt := tester(a)
	without := a.mainHeight
	tell(a, exitUp)
	tt.Frame()
	tt.Frame()
	if a.mainHeight <= without {
		t.Errorf("height %v with the path, %v without", a.mainHeight, without)
	}
	tell(a, exitOff)
	tt.Frame()
	tt.Frame()
	if a.mainHeight != without {
		t.Errorf("height %v after the path went, want %v", a.mainHeight, without)
	}
}

func TestRestoreDefaultsTurnsTheExitHopOff(t *testing.T) {
	f, a := newExitApp(exitUp)
	f.defaultExitHop = pb.ExitHop_EXIT_HOP_NONE
	a.restoreDefaults()
	if !f.called("exit hop EXIT_HOP_NONE") {
		t.Errorf("calls = %v", f.calls)
	}
	f, a = newExitApp(func(*pb.Status) {}) // an older daemon has no default for it
	a.restoreDefaults()
	if f.called("exit hop EXIT_HOP_NONE") || f.called("exit hop EXIT_HOP_UNSPECIFIED") {
		t.Errorf("an older daemon was sent the exit hop: %v", f.calls)
	}
}

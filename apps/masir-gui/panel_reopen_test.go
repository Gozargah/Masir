package main

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
	"google.golang.org/protobuf/proto"
)

// These tests close and open the panel the way the shells do, and compare the window's
// height with what the page that shows actually drew. A height that is only asked for
// proves nothing: the window has to have it, at rest and in the frame it opens with.

// testPanel is the shell without a window of the system's. It opens with shell.start and
// closes with shell.stop, as shell_darwin.go and shell_window.go do, and takes a height
// the way shell.setHeight does: the latest ask, once, after the frame that asked.
type testPanel struct {
	t  *testing.T
	a  *app
	f  *fakeDaemon
	s  *shell
	tt *ui.Tester

	// popover is the macOS panel: a new window, and so a new view, for every open. The
	// window of Windows and Linux is hidden and shown again with the view it had.
	popover bool

	open   bool
	height int   // the window's
	want   int   // the latest ask
	queued bool  // a resize waits for the frame to end
	sizes  []int // the heights the window took since it opened
	did    []string
}

func newTestPanel(t *testing.T, f *fakeDaemon, popover bool) *testPanel {
	a := newTestApp(f)
	a.motion.instant = false
	return &testPanel{t: t, a: a, f: f, s: &shell{a: a, frameSize: true}, popover: popover}
}

// eachPanel runs a test for the popover and for the window.
func eachPanel(t *testing.T, run func(t *testing.T, popover bool)) {
	t.Run("popover", func(t *testing.T) { run(t, true) })
	t.Run("window", func(t *testing.T) { run(t, false) })
}

func (p *testPanel) setHeight(h float32) {
	if !p.open || h <= 0 {
		return
	}
	p.want = int(round32(h))
	if p.want == p.height || p.queued {
		return
	}
	p.queued = true
}

// flush is the update shell.setHeight posts: it runs after the frame, and the resize draws
// a frame of its own.
func (p *testPanel) flush() {
	for i := 0; p.queued && i < 50; i++ {
		p.queued = false
		if !p.open || p.want == p.height {
			return
		}
		p.height = p.want
		p.sizes = append(p.sizes, p.height)
		p.a.resizing = true
		p.tt.Resize(panelWidth, float32(p.height))
		p.a.resizing = false
	}
}

// show is shell.show: the panel is open, at the height start returned, before it draws.
// It returns that height.
func (p *testPanel) show() int {
	p.t.Helper()
	if p.open {
		p.t.Fatal("the panel is open already")
	}
	async := p.a.async
	p.a.async = func(func()) {} // the fake daemon has no traffic to stream
	h := int(round32(p.s.start()))
	p.a.async = async
	p.a.onHeight = p.setHeight
	p.height, p.want, p.queued, p.sizes, p.open = h, h, false, nil, true
	p.a.askedHeight = float32(h)
	if p.popover || p.tt == nil {
		p.tt = newTestUI(p.a.view, panelWidth, float32(h))
	} else {
		p.tt.Resize(panelWidth, float32(h))
		p.a.refreshUI() // shell.sync, which the window's show ends with
		p.tt.Frame()
	}
	p.flush()
	return h
}

// hide is the popover closing or the window going into the tray.
func (p *testPanel) hide() {
	p.open, p.queued = false, false
	p.s.stop()
	if p.popover {
		p.tt = nil
	}
	// A hidden window keeps its view and draws nothing: no frame runs until show.
}

func (p *testPanel) frame()                  { p.tt.Frame(); p.flush() }
func (p *testPanel) advance(d time.Duration) { p.tt.Advance(d); p.flush() }

// rest runs frames until nothing moves and no resize waits, then some more.
func (p *testPanel) rest() {
	for i := 0; i < 400; i++ {
		p.advance(16 * time.Millisecond)
		if i > 5 && !p.queued && p.a.atRest() {
			break
		}
	}
	p.advance(time.Second)
	p.advance(time.Second)
}

// drawn is the height the page that shows needs. The main page's is read from the layout
// itself, not from what the app recorded: the bottom of its footer and the padding under it.
func (p *testPanel) drawn() float32 {
	p.t.Helper()
	if !pageOf(p.a.path).main {
		return p.a.restHeight()
	}
	r, ok := p.tt.Find("Settings")
	if !ok {
		p.t.Fatalf("the main page has no footer: %q", p.tt.Texts())
	}
	const border = 1 // the button is that much lower than the middle of its row
	return r.Y + r.H/2 + mainFooterHeight/2 + mainFooterInset - border
}

// fits checks that the window is as tall as the page drew.
func (p *testPanel) fits(when string) {
	p.t.Helper()
	if !p.open {
		return
	}
	if d := p.drawn(); abs32(d-float32(p.height)) > 1 {
		p.t.Errorf("%s: the window is %d tall and the page drew %.1f (page %s, section %v, took %v)\n\t%s",
			when, p.height, d, p.a.path, p.a.open, p.sizes, strings.Join(p.did, " "))
	}
}

// status is the daemon reporting a change.
func (p *testPanel) status(change func(*pb.Status)) {
	st := proto.Clone(p.f.status).(*pb.Status)
	change(st)
	p.f.status = st
	p.a.applyStatus(st)
	p.a.refreshUI()
}

const testConnectError = "failed to start Xray: listen tcp 127.0.0.1:7890: bind: address already in use"

func (p *testPanel) setError(msg string) { p.status(func(st *pb.Status) { st.LastError = msg }) }

func (p *testPanel) removeSubscriptions() {
	p.f.subs, p.f.configs = nil, nil
	p.status(func(st *pb.Status) {
		st.Revision++
		st.ActiveSubscriptionId, st.ActiveConfigId, st.ActiveConfigName = "", "", ""
	})
}

func (p *testPanel) addSubscriptions() {
	uk := ukServers()
	p.f.subs, p.f.configs = uk.subs, uk.configs
	p.status(func(st *pb.Status) {
		st.Revision++
		st.ActiveSubscriptionId, st.ActiveConfigId, st.ActiveConfigName = "s1", "c1", "🇬🇧 England"
	})
}

func (p *testPanel) setUpdate(on bool) {
	p.a.updates.state.phase = updateIdle
	if on {
		p.a.updates.state.phase = updateAvailable
	}
	bump(p.a.uiUpdates)
	p.a.refreshUI()
}

func emptyDaemon() *fakeDaemon {
	f := ukServers()
	f.subs, f.configs = nil, nil
	f.status.ActiveSubscriptionId, f.status.ActiveConfigId, f.status.ActiveConfigName = "", "", ""
	return f
}

// panelStep is one thing that happens to a panel.
type panelStep struct {
	name string
	can  func(p *testPanel) bool
	do   func(p *testPanel)
}

func panelSteps() []panelStep {
	always := func(*testPanel) bool { return true }
	shown := func(p *testPanel) bool { return p.open }
	onMain := func(p *testPanel) bool { return p.open && p.a.path == mainPath }
	hasLists := func(p *testPanel) bool { return onMain(p) && p.a.serversState() == serversShown }
	open := func(path pagePath) func(*testPanel) { return func(p *testPanel) { p.a.openPage(path) } }
	return []panelStep{
		{"hide", shown, (*testPanel).hide},
		{"show", func(p *testPanel) bool { return !p.open }, func(p *testPanel) { p.show() }},
		{"frame", shown, (*testPanel).frame},
		{"frames", shown, func(p *testPanel) { p.advance(50 * time.Millisecond) }},
		{"rest", shown, (*testPanel).rest},
		{"servers", hasLists, func(p *testPanel) { p.a.toggle(sectionServers) }},
		{"rules", hasLists, func(p *testPanel) { p.a.toggle(sectionRules) }},
		{"settings", onMain, open(settingsPath)},
		{"add", onMain, open(addSubscriptionPath)},
		{"subscriptions", onMain, open(subscriptionsPath)},
		{"troubleshooting", onMain, open(troubleshootingPath)},
		{"rule", func(p *testPanel) bool { return onMain(p) && len(p.a.rules.rules) > 0 }, func(p *testPanel) { p.a.openRule(p.a.rules.rules[0]) }},
		{"edit-rule", func(p *testPanel) bool { return onMain(p) && len(p.a.rules.rules) > 0 }, func(p *testPanel) { p.a.editRule(p.a.rules.rules[0]) }},
		{"subscription", func(p *testPanel) bool { return onMain(p) && len(p.a.subscriptions.subscriptions) > 0 }, func(p *testPanel) {
			p.a.openSubscription(p.a.subscriptions.subscriptions[0].Id)
		}},
		{"back", func(p *testPanel) bool { return p.open && p.a.path != mainPath && p.a.path != onboardingPath }, func(p *testPanel) { p.a.goBack() }},
		{"error", always, func(p *testPanel) { p.setError(testConnectError) }},
		{"no-error", always, func(p *testPanel) { p.setError("") }},
		{"no-subscriptions", always, (*testPanel).removeSubscriptions},
		{"subscriptions-arrive", always, (*testPanel).addSubscriptions},
		{"update", always, func(p *testPanel) { p.setUpdate(true) }},
		{"no-update", always, func(p *testPanel) { p.setUpdate(false) }},
		{"unreachable", always, func(p *testPanel) { p.a.setUnreachable(); p.a.refreshUI() }},
		{"reachable", always, func(p *testPanel) { p.status(func(*pb.Status) {}) }},
	}
}

func (p *testPanel) step(name string) {
	p.t.Helper()
	for _, s := range panelSteps() {
		if s.name == name {
			if !s.can(p) {
				p.t.Fatalf("can't %s now: %s", name, strings.Join(p.did, " "))
			}
			p.did = append(p.did, name)
			s.do(p)
			return
		}
	}
	p.t.Fatalf("no step called %q", name)
}

func (p *testPanel) steps(names string) {
	p.t.Helper()
	for _, name := range strings.Fields(names) {
		p.step(name)
	}
}

// The panel is closed on every page and in every state of the main one, something
// changes while it is closed, and it opens again: at rest the window is as tall as the
// page that shows. Each is tried settled and a few frames into its transition, because a
// click away doesn't wait for one.
func TestAReopenedPanelIsAsTallAsItsPage(t *testing.T) {
	closedOn := []string{
		"", "servers", "rules", "error", "update", "no-subscriptions", "unreachable",
		"settings", "add", "subscriptions", "subscription", "rule", "edit-rule", "troubleshooting",
		"rules no-subscriptions", "servers settings", "error settings", "no-subscriptions add",
	}
	whileClosed := []string{"", "error", "no-subscriptions", "subscriptions-arrive", "update", "unreachable reachable"}
	eachPanel(t, func(t *testing.T, popover bool) {
		for _, on := range closedOn {
			for _, change := range whileClosed {
				for _, settled := range []bool{true, false} {
					if !settled && change != "" && change != "error" {
						continue // what changes while it is closed doesn't depend on how it closed
					}
					name := fmt.Sprintf("%s/%s/settled=%v", strings.ReplaceAll(on, " ", "+"), strings.ReplaceAll(change, " ", "+"), settled)
					t.Run(name, func(t *testing.T) {
						p := newTestPanel(t, ukServers(), popover)
						p.show()
						p.rest()
						p.fits("first open")
						p.steps(on)
						if settled {
							p.rest()
							p.fits("before it closed")
						} else {
							p.advance(50 * time.Millisecond)
						}
						p.step("hide")
						p.steps(change)
						p.step("show")
						p.rest()
						p.fits("open again")
						if p.a.path != mainPath {
							t.Fatalf("opened on %s, not the main page", p.a.path)
						}
					})
				}
			}
		}
	})
}

// A height the main page recorded is the height of what it showed then. The rules were
// open over the servers, the subscriptions went, and the notice in their place was
// measured as "the page with the rules open". The window was hidden and shown again: the
// page looked the same, so nothing measured it again, its height still said "rules open",
// and the panel kept the height of a page with servers, 119 too short.
func TestAHiddenPanelOpensAgainAsTallAsItsPage(t *testing.T) {
	eachPanel(t, func(t *testing.T, popover bool) {
		p := newTestPanel(t, ukServers(), popover)
		p.show()
		p.rest()
		p.steps("rules rest no-subscriptions rest")
		p.fits("with the notice")
		p.steps("hide show rest")
		p.fits("open again")
	})
}

// A list marked open over a page that shows no list: a click on the rules and the last
// subscription going, in the time of a page change. The window went on to the height of
// the rules it never showed and stayed there, over 200 of nothing under the notice.
func TestAListThatNeverShowedLeavesNoRoomBehind(t *testing.T) {
	eachPanel(t, func(t *testing.T, popover bool) {
		p := newTestPanel(t, ukServers(), popover)
		p.show()
		p.rest()
		p.steps("no-subscriptions rest add frames subscriptions-arrive back rules no-subscriptions rest")
		p.fits("at rest")
	})
}

// The main page opens at the height of what it shows now, in its first frame: nothing
// resizes a panel that has just appeared. Each case changes what the page shows while it
// is closed, or opens it on something it has never drawn.
func TestThePanelOpensAsTallAsWhatItShows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		daemon func() *fakeDaemon
		before string // with the panel open
		closed string // while it is closed
	}{
		{"nothing changed", ukServers, "", ""},
		{"the subscriptions went", ukServers, "", "no-subscriptions"},
		{"the first subscription arrived", emptyDaemon, "", "subscriptions-arrive"},
		{"the first subscription arrived on Add Config", emptyDaemon, "add rest subscriptions-arrive", ""},
		{"the subscriptions went on Settings", ukServers, "settings rest no-subscriptions", ""},
		{"an error it has shown before", ukServers, "error rest no-error rest", "error"},
		{"an error that went", ukServers, "error rest", "no-error"},
		{"an update it has shown before", ukServers, "update rest no-update rest", "update"},
		{"closed with a list open", ukServers, "servers rest", ""},
		{"closed while a list folded", ukServers, "rules rest rules frames", ""},
		{"closed while a list unfolded", ukServers, "servers frames", ""},
		{"closed on its way back from Settings", ukServers, "settings rest back frames", ""},
	} {
		eachPanel(t, func(t *testing.T, popover bool) {
			t.Run(tc.name, func(t *testing.T) {
				p := newTestPanel(t, tc.daemon(), popover)
				p.show()
				p.rest()
				p.steps(tc.before)
				p.step("hide")
				p.steps(tc.closed)
				opened := p.show()
				p.frame()
				if d := p.drawn(); abs32(d-float32(opened)) > 1 {
					t.Errorf("opened %d tall on a page that drew %.1f", opened, d)
				}
				p.rest()
				if len(p.sizes) != 0 {
					t.Errorf("the panel was resized to %v after it opened at %d", p.sizes, opened)
				}
				p.fits("at rest")
			})
		})
	}
}

// The owner's report. The first launch opens on the walkthrough, which ends on Add Config;
// a click away closes the panel there, and the next open shows the main page for the first
// time, with no servers. It has never been drawn, so nothing is remembered of it: it opened
// at the height of a page with servers and was resized a frame later, inside the popover's
// own opening.
func TestThePanelAfterOnboardingOpensAsTallAsItsPage(t *testing.T) {
	for _, leave := range []string{"Add Config", "Set up later"} {
		eachPanel(t, func(t *testing.T, popover bool) {
			t.Run(leave, func(t *testing.T) {
				f := emptyDaemon()
				p := newTestPanel(t, f, popover)
				p.a.onboardingDone = false
				p.show()
				p.rest()
				if p.a.path != onboardingPath || p.height != onboardingHeight {
					t.Fatalf("the first open is %s at %d, want the walkthrough at %d", p.a.path, p.height, onboardingHeight)
				}
				for _, button := range []string{"Continue", leave} {
					if err := p.tt.Click(button); err != nil {
						t.Fatal(err)
					}
					p.flush()
					p.rest()
				}
				p.fits("after the walkthrough")
				p.hide()

				opened := p.show()
				p.frame()
				if !p.tt.HasText("No Servers Yet") {
					t.Fatalf("opened on %s: %q", p.a.path, p.tt.Texts())
				}
				if d := p.drawn(); abs32(d-float32(opened)) > 1 {
					t.Errorf("opened %d tall on a page that drew %.1f", opened, d)
				}
				p.rest()
				p.fits("at rest")
				if leave == "Add Config" && len(p.sizes) != 0 {
					// "Set up later" has shown the page before it closed; after Add Config
					// this is the first time anything draws it.
					t.Errorf("the panel was resized to %v after it opened at %d", p.sizes, opened)
				}
			})
		})
	}
}

// What a page that has never been drawn opens at is an estimate. It has to be the height
// the page draws, or every first open is resized.
func TestTheEstimatesAreWhatThePagesDraw(t *testing.T) {
	failed := emptyDaemon()
	failed.failLists = fmt.Errorf("the daemon didn't answer")
	for _, tc := range []struct {
		name     string
		daemon   *fakeDaemon
		estimate float32
		text     string
	}{
		{"servers", ukServers(), defaultPanelHeight, "RULES"},
		{"no servers", emptyDaemon(), noServersPanelHeight, "No Servers Yet"},
		{"list not loaded", failed, listFailedPanelHeight, "Couldn't load your servers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestPanel(t, tc.daemon, true)
			if got := p.a.heightForOpen(); got != tc.estimate {
				t.Fatalf("a page never drawn opens at %v, want the estimate %v", got, tc.estimate)
			}
			p.show()
			p.rest()
			if !p.tt.HasText(tc.text) {
				t.Fatalf("not the page meant: %q", p.tt.Texts())
			}
			if d := p.drawn(); abs32(d-tc.estimate) > 1 {
				t.Fatalf("the page draws %.1f, and its estimate is %v", d, tc.estimate)
			}
		})
	}
}

// App data keeps one height, for the first open of the next launch: the plain main page's.
// A page with no servers or with an error is taller, and its height written there opened
// the next launch's plain page at it.
func TestOnlyThePlainPageIsRemembered(t *testing.T) {
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	p := newTestPanel(t, ukServers(), true)
	p.a.heightFile = filepath.Join(t.TempDir(), "panel-height")
	p.show()
	p.rest()
	plain := read(p.a.heightFile)
	if plain == "" {
		t.Fatal("the plain page's height was not remembered")
	}
	for _, steps := range []string{"error rest", "no-error no-subscriptions rest", "update rest", "settings rest back rest", "hide show rest"} {
		p.steps(steps)
		p.fits(steps)
		if got := read(p.a.heightFile); got != plain {
			t.Fatalf("after %q app data remembers %s, want the plain page's %s", steps, got, plain)
		}
	}
	p.a.flushPanelHeight()
	if got := read(p.a.heightFile); got != plain {
		t.Fatalf("quitting remembered %s, want the plain page's %s", got, plain)
	}

	// A launch that never draws the plain page writes nothing.
	q := newTestPanel(t, emptyDaemon(), true)
	q.a.heightFile = filepath.Join(t.TempDir(), "panel-height")
	q.show()
	q.rest()
	q.a.flushPanelHeight()
	if got := read(q.a.heightFile); got != "" {
		t.Fatalf("a page with no servers was remembered as %s", got)
	}
}

// A walk of everything that can happen to a panel, in any order and at any moment: pages,
// lists, what the daemon reports, closing and opening, with and without waiting for the
// movement to end. Wherever it comes to rest, the window is as tall as the page. The seeds
// are fixed, so a failure names its walk.
func TestPanelHeightSurvivesAnyWalk(t *testing.T) {
	walks, length := 40, 22
	if testing.Short() {
		walks = 10
	}
	all := panelSteps()
	eachPanel(t, func(t *testing.T, popover bool) {
		for seed := 0; seed < walks; seed++ {
			r := rand.New(rand.NewSource(int64(seed)))
			p := newTestPanel(t, ukServers(), popover)
			p.show()
			p.rest()
			p.fits("first open")
			for i := 0; i < length && !t.Failed(); {
				s := all[r.Intn(len(all))]
				if !s.can(p) {
					continue
				}
				i++
				p.did = append(p.did, s.name)
				s.do(p)
				if s.name == "rest" {
					p.fits(fmt.Sprintf("walk %d", seed))
					if p.a.serversState() != serversShown {
						p.nothingOpen() // a list is open only in its card
					}
				}
			}
			if !p.open {
				p.step("show")
			}
			p.step("rest")
			p.fits(fmt.Sprintf("the end of walk %d", seed))
			if t.Failed() {
				return
			}
		}
	})
}

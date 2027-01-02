package main

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// Every page of the editor opens at the height it needs: the window goes there in one move,
// and at rest holds the whole page, its last button included.
func TestRulePagesOpenAtTheirHeight(t *testing.T) {
	filled := func(a *app) {
		a.newRule()
		a.rulePage.add("process", "/Applications/Steam.app/")
		a.rulePage.target = "config:s1/c2"
	}
	for _, tc := range []struct {
		name   string
		under  func(*app) // the page it opens from; nil for the main one
		open   func(*app)
		bottom string // the lowest thing on it
	}{
		{"new", nil, (*app).newRule, "Save rule"},
		{"edit", nil, func(a *app) { a.editRule(a.ruleByTag("r1")) }, "Save rule"},
		{"start", nil, func(a *app) { a.newRuleAbout(ruleStart{startCountry, "ir"}) }, "Save rule"},
		{"app", (*app).newRule, func(a *app) { a.openRulePick("process") }, "Choose a file…"},
		{"website", (*app).newRule, func(a *app) { a.openRulePick("domain") }, "Match only part of a name, or a pattern…"},
		{"match", (*app).newRule, func(a *app) { a.openWebsiteMatch("") }, "Use this"},
		{"address", (*app).newRule, func(a *app) { a.openRulePickFor("ip", true) }, ""},
		{"port", filled, func(a *app) { a.openRulePick("port") }, "Use this port"},
		{"traffic", filled, func(a *app) { a.openRulePick("protocol") }, "Pick BitTorrent"},
		{"device", filled, func(a *app) { a.openRulePick("source") }, "Use this device"},
		{"source port", filled, func(a *app) { a.openRulePick("sourcePort") }, "Use this port"},
		{"more", filled, func(a *app) { a.openRulePage(ruleMorePath) }, "It comes from a port"},
		{"country", (*app).newRule, func(a *app) { a.openRulePage(ruleCountryPath) }, ""},
		{"country part", (*app).newRule, func(a *app) { a.openCountry("ir") }, "Use Iran"},
		{"server", filled, func(a *app) { a.openRulePage(ruleServerPath) }, "Use marzban 🇩🇪 Deutschland"},
		{"missing", filled, func(a *app) { a.openRulePage(ruleMissingPath) }, "Use the active server. It goes out like the rest of the proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &ruleEditorDaemon{fakeDaemon: ukServers()}
			a := newTestApp(f.fakeDaemon)
			a.d = f
			a.motion.instant = false
			a.frameSize = true
			a.refreshUI()
			var asked, all []float32
			a.onHeight = func(h float32) { asked = append(asked, h) }
			tt := newTestUI(a.view, panelWidth, 600)
			run := func(frames int) {
				for range frames {
					tt.Advance(16 * time.Millisecond)
					for len(asked) > 0 {
						h := asked[len(asked)-1]
						all, asked = append(all, h), nil
						tt.Resize(panelWidth, h)
						tt.Frame()
					}
				}
			}
			tt.Frame()
			run(40)
			if tc.under != nil {
				tc.under(a)
				ruleShotApps(a)
				a.refreshUI()
				run(80)
			}
			from := a.windowHeight()
			all = nil
			tc.open(a)
			if tc.name == "app" {
				ruleShotApps(a)
				a.refreshUI()
			}
			run(80)
			rest := a.restHeight()
			if got := a.windowHeight(); abs32(got-rest) > 1 || rest > pageOf(a.path).height {
				t.Fatalf("the window rests at %v, the page needs %v of at most %v", got, rest, pageOf(a.path).height)
			}
			prev := from
			for i, h := range all {
				if (rest-from)*(h-prev) < -1 || h > max(from, rest)+1 || h < min(from, rest)-1 {
					t.Fatalf("from %v to %v the window went %v at step %d: %v", from, rest, h, i, all)
				}
				prev = h
			}
			if tc.bottom != "" {
				b, ok := tt.Find(tc.bottom)
				if !ok || b.Y+b.H > rest+0.5 {
					t.Fatalf("%q is at %+v in a window %v tall", tc.bottom, b, rest)
				}
				if room := rest - b.Y - b.H; room > 40 {
					t.Fatalf("%v of nothing under %q", room, tc.bottom)
				}
			}
			all = nil
			a.refreshUI()
			run(40)
			if len(all) != 0 {
				t.Fatalf("the window moved again at rest: %v", all)
			}
		})
	}
}

// Answering the first question changes what the page holds; the window follows once.
func TestTheEditorFollowsItsContent(t *testing.T) {
	r := openRulePages(t, (*app).newRule)
	empty := r.a.restHeight()
	r.click("Something else…", "It is a kind of traffic", "Pick BitTorrent")
	one := r.a.restHeight()
	r.click("Proxy")
	both := r.a.restHeight()
	if one >= empty || both <= one {
		t.Fatalf("empty %v, one answer %v, both %v", empty, one, both)
	}
	r.tt.Resize(panelWidth, both)
	r.tt.Scroll(ui.Point{X: 150, Y: 100}, 0, 200)
	r.settle()
	if heading, ok := r.tt.Find("THIS KIND OF TRAFFIC"); !ok || heading.Y < 30 {
		t.Fatalf("a page that fits scrolled: %+v", heading)
	}
}

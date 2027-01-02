package main

import (
	"fmt"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
)

// A list unfolds in the card of the servers and the rules. These tests take the card away
// under a list that is open, on its way, or only asked for, in each way that can happen,
// and watch the window: it has no list to make room for, so it goes to the height of the
// page that shows and stays there.

// settle runs frames until nothing moves, and returns the heights the window took after
// that: a panel at rest has its height already.
func (p *testPanel) settle() []int {
	for i := 0; i < 400; i++ {
		p.advance(16 * time.Millisecond)
		if i > 5 && !p.queued && p.a.atRest() {
			break
		}
	}
	at := len(p.sizes)
	for i := 0; i < 4; i++ {
		p.advance(16 * time.Millisecond)
	}
	p.advance(time.Second)
	return p.sizes[at:]
}

// staysWithThePage checks the window from since, an index in p.sizes, when it was from
// tall: every height it took is nearer to what the page draws than the one before, so it
// never grew for a list that isn't there and never came back from one, and once the panel
// is at rest nothing resizes it.
func (p *testPanel) staysWithThePage(since, from int) {
	p.t.Helper()
	late := p.settle()
	drawn := p.drawn()
	took := p.sizes[since:]
	prev := float32(from)
	for _, h := range took {
		if abs32(float32(h)-drawn) > abs32(prev-drawn)+1 {
			p.t.Errorf("the page draws %.1f and the window went from %d through %v", drawn, from, took)
			break
		}
		prev = float32(h)
	}
	if len(late) != 0 {
		p.t.Errorf("the window was resized to %v after the panel came to rest", late)
	}
	p.fits("at rest")
}

// nothingOpen checks that no list is marked open, on its way, or left with what it held.
func (p *testPanel) nothingOpen() {
	p.t.Helper()
	a := p.a
	if a.open != sectionNone || a.choosingElse {
		p.t.Errorf("no card shows, and the list marked open is %v (choosing for everything else: %v)", a.open, a.choosingElse)
	}
	if m := a.motion; m.servers != (spring{}) || m.rules != (spring{}) || m.elsePicker != (spring{}) {
		p.t.Errorf("no card shows, and the lists' springs are %+v, %+v and %+v", m.servers, m.rules, m.elsePicker)
	}
	if a.query != "" || a.ruleQuery != "" {
		p.t.Errorf("the searches of lists that are gone are %q and %q", a.query, a.ruleQuery)
	}
	if a.menu.open {
		p.t.Error("the menu of a row that is gone is open")
	}
}

// notAnswering is a daemon that hasn't answered yet: the page shows its card, with no
// servers in it.
func (p *testPanel) notAnswering() {
	p.a.setUnreachable()
	p.a.refreshUI()
}

func failingDaemon() *fakeDaemon {
	f := emptyDaemon()
	f.failLists = fmt.Errorf("the daemon didn't answer")
	return f
}

// Each way the card of an open list goes, and each way a list is marked open over a page
// that has no card.
func TestAListWithoutItsCardTakesNoRoom(t *testing.T) {
	removed := func(p *testPanel) { p.step("no-subscriptions") }
	answers := func(p *testPanel) { p.step("reachable") }
	for _, tc := range []struct {
		name   string
		daemon func() *fakeDaemon
		before func(p *testPanel) // with the card there
		lose   func(p *testPanel) // what takes it away, or asks for a list without it
	}{
		{"the last subscription goes under the servers", ukServers, func(p *testPanel) {
			p.steps("servers rest")
			p.a.query = "eng"
			p.a.refreshUI()
			p.rest()
		}, removed},
		{"the last subscription goes under the rules", ukServers, func(p *testPanel) {
			p.steps("rules rest")
			p.a.ruleQuery = "bank"
			p.a.refreshUI()
			p.rest()
		}, removed},
		{"the last subscription goes under the choices for everything else", ukServers, func(p *testPanel) {
			p.steps("rules rest")
			p.a.choosingElse = true
			p.a.requestHeight()
			p.a.refreshUI()
			p.rest()
		}, removed},
		{"the last subscription goes under a row's menu", ukServers, func(p *testPanel) {
			p.steps("rules rest")
			p.a.showMenu(ruleMenu{tag: "r1", x: 40, y: 200})
			p.frame()
		}, removed},
		{"the last subscription goes with the click on the servers", ukServers, func(p *testPanel) { p.step("servers") }, removed},
		{"the last subscription goes with the click on the rules", ukServers, func(p *testPanel) { p.step("rules") }, removed},
		{"the last subscription goes as the servers unfold", ukServers, func(p *testPanel) { p.steps("servers frames") }, removed},
		{"the last subscription goes as the rules unfold", ukServers, func(p *testPanel) { p.steps("rules frames") }, removed},
		{"the last subscription goes as the rules fold", ukServers, func(p *testPanel) { p.steps("rules rest rules frames") }, removed},
		{"the last subscription goes as the choices unfold", ukServers, func(p *testPanel) {
			p.steps("rules rest")
			p.a.choosingElse = true
			p.a.requestHeight()
			p.a.refreshUI()
			p.advance(50 * time.Millisecond)
		}, removed},
		{"the last subscription is removed on another page", ukServers, func(p *testPanel) { p.steps("rules rest subscriptions rest") },
			func(p *testPanel) { p.steps("no-subscriptions rest back") }},
		{"the last subscription is removed on a page opened as a list unfolded", ukServers, func(p *testPanel) { p.steps("servers frames settings rest") },
			func(p *testPanel) { p.steps("no-subscriptions back") }},
		{"the daemon answers, with no servers", emptyDaemon, func(p *testPanel) {
			p.notAnswering()
			p.steps("rest rules rest")
		}, answers},
		{"the daemon answers as a list unfolds, with no servers", emptyDaemon, func(p *testPanel) {
			p.notAnswering()
			p.steps("rest rules frames")
		}, answers},
		{"the daemon answers with the click on a list, with no servers", emptyDaemon, func(p *testPanel) {
			p.notAnswering()
			p.steps("rest servers")
		}, answers},
		{"the daemon answers, and the list can't be loaded", failingDaemon, func(p *testPanel) {
			p.notAnswering()
			p.steps("rest servers rest")
		}, answers},
		{"the daemon answers as a list unfolds, and the list can't be loaded", failingDaemon, func(p *testPanel) {
			p.notAnswering()
			p.steps("rest rules frames")
		}, answers},
		{"Connect asks for a server when there is none", emptyDaemon, func(p *testPanel) {
			p.status(func(st *pb.Status) { st.ActiveStale = true })
			p.rest()
		}, func(p *testPanel) {
			p.a.setPower(true)
			if !hasNotice(p.a, "Select a server to connect") {
				p.t.Fatalf("Connect didn't ask for a server: %v", p.a.notices)
			}
		}},
		{"a subscription is added that has no servers", emptyDaemon, func(p *testPanel) { p.steps("add rest") }, func(p *testPanel) {
			p.a.subURL = "https://example.com/sub/empty"
			p.a.addSubscription()
			if p.a.path != mainPath || !p.f.called("add https://example.com/sub/empty") {
				p.t.Fatalf("the subscription wasn't added: on %s, calls %v", p.a.path, p.f.calls)
			}
		}},
		{"a page asks for the servers on its way back, and there are none", emptyDaemon, func(p *testPanel) { p.steps("subscriptions rest") }, func(p *testPanel) {
			// What Open My Servers and an import do, as the last of them is removed.
			p.a.query, p.a.open = "", sectionServers
			p.a.goBack()
		}},
	} {
		eachPanel(t, func(t *testing.T, popover bool) {
			t.Run(tc.name, func(t *testing.T) {
				p := newTestPanel(t, tc.daemon(), popover)
				p.show()
				p.rest()
				tc.before(p)
				since, from := len(p.sizes), p.height
				tc.lose(p)
				p.staysWithThePage(since, from)
				if p.a.path != mainPath || p.a.serversState() == serversShown || p.tt.HasText("RULES") {
					t.Fatalf("on %s, with the card %v: not the page meant: %q", p.a.path, p.a.serversState() == serversShown, p.tt.Texts())
				}
				p.nothingOpen()
			})
		})
	}
}

// A list that was open when its card went is closed: when the servers come back it stays
// closed, and opens on the whole list. Nothing unfolds that nobody asked for.
func TestAListThatLostItsCardStaysClosed(t *testing.T) {
	for _, list := range []string{"servers", "rules"} {
		eachPanel(t, func(t *testing.T, popover bool) {
			t.Run(list, func(t *testing.T) {
				p := newTestPanel(t, ukServers(), popover)
				p.show()
				p.rest()
				p.steps(list + " rest no-subscriptions rest subscriptions-arrive")
				if late := p.settle(); len(late) != 0 {
					t.Errorf("the window was resized to %v after the panel came to rest", late)
				}
				p.fits("with the servers back")
				if !p.tt.HasText("RULES") {
					t.Fatalf("the card isn't back: %q", p.tt.Texts())
				}
				p.nothingOpen()
				p.steps(list + " rest")
				p.fits("opened again")
			})
		})
	}
}

// A list asked for while the page has no card for it waits for the card: the servers of a
// first subscription arrive a moment after it is added, and the list the person was
// promised opens with them.
func TestAListAskedForOpensWithItsCard(t *testing.T) {
	eachPanel(t, func(t *testing.T, popover bool) {
		p := newTestPanel(t, emptyDaemon(), popover)
		p.show()
		p.rest()
		p.steps("add rest")
		since, from := len(p.sizes), p.height
		p.a.subURL = "https://example.com/sub/first"
		p.a.addSubscription()
		p.staysWithThePage(since, from)
		p.nothingOpen()

		p.step("subscriptions-arrive")
		p.rest()
		if p.a.open != sectionServers || !p.tt.HasText("Deutschland") {
			t.Fatalf("the list marked open is %v: %q", p.a.open, p.tt.Texts())
		}
		p.fits("with the first servers")

		// It waits no longer than the panel is open.
		q := newTestPanel(t, emptyDaemon(), popover)
		q.show()
		q.rest()
		q.steps("add rest")
		q.a.subURL = "https://example.com/sub/first"
		q.a.addSubscription()
		q.steps("rest hide subscriptions-arrive show rest")
		q.fits("opened again")
		q.nothingOpen()
	})
}

// A row is held in the air when the servers go. Its list goes with the card: nothing is
// moved when the button is let go, and the pointer is free for the page that shows.
func TestADragEndsWithItsList(t *testing.T) {
	for _, gone := range []bool{false, true} {
		a, d, tt := orderedServers(t)
		tt.Advance(time.Second)
		rows := serverRows(a, tt)
		row, ok := rows["a1"]
		to, there := rows["a3"]
		if !ok || !there {
			t.Fatalf("no rows to drag: %v", rows)
		}
		tt.Press(ui.Point{X: row.X + 60, Y: row.Center().Y}, 0)
		at := ui.Point{X: row.X + 60, Y: to.Y + to.H - 3}
		tt.MoveTo(at)
		tt.Advance(50 * time.Millisecond)
		if gone {
			d.subs, d.configs = nil, nil
			a.refreshLists()
			a.refreshUI()
			tt.Advance(100 * time.Millisecond)
		}
		tt.Release(at)
		tt.Advance(time.Second)
		if !gone {
			// The same drag with the servers still there is a move: it was in progress.
			if len(d.moves) == 0 {
				t.Fatal("the drag this test lets go of moves nothing")
			}
			continue
		}
		if !tt.HasText("No Servers Yet") || a.open != sectionNone {
			t.Fatalf("the list marked open is %v: %q", a.open, tt.Texts())
		}
		if len(d.moves) != 0 {
			t.Fatalf("a drop on a list that is gone moved %v", d.moves)
		}
		if err := tt.Click("Subscriptions"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
		if a.path != subscriptionsPath {
			t.Fatalf("a click after the drag opened %s", a.path)
		}
	}
}

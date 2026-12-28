package main

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Use the fastest server: `masir use --fastest` in the app. It tests a group of servers
// with the probe the rows use, so the rows show it as a test, and then selects the one
// that answered fastest as a click on its row would.
//
// It acts on the person's behalf a while after they asked, so anything they do about the
// connection in the meantime ends it: selecting a server, changing the power, starting a
// test, or leaving the list it runs in.

// allServers is the scope of a search through every server. A smaller search has its
// group's id, which is never empty.
const allServers = ""

// probeLimit ends a test that stopped getting anywhere.
const probeLimit = 2 * time.Minute

// fastestPick is one search. Only the main thread reads or changes it.
type fastestPick struct {
	scope  string
	cancel context.CancelFunc
	ended  bool // selected, given up or stopped: what its probes still say is dropped

	// waiting holds the servers without a verdict; the value says this search started
	// the probe, rather than finding one running.
	waiting map[serverKey]bool
	total   int
	answers []fastestAnswer // in the order they came, which decides a tie
	err     error           // the first subscription that couldn't be tested

	// The connection as it stood at the start.
	power  bool
	active serverKey
}

type fastestAnswer struct {
	key serverKey
	ms  int64
	gen uint64
}

// over reports that the probes' results have no use. A plain test is never over.
func (p *fastestPick) over() bool { return p != nil && p.ended }

// probeContext bounds a plain test. A search has a Stop button instead: a long list of dead
// servers takes minutes at the daemon's gentle pace, and choosing from the part that was
// reached by then would not be the command line's answer.
func (p *fastestPick) probeContext(parent context.Context) (context.Context, context.CancelFunc) {
	if p == nil {
		return context.WithTimeout(parent, probeLimit)
	}
	return context.WithCancel(parent)
}

func (p *fastestPick) progress() string {
	return fmt.Sprintf("%d/%d", p.total-len(p.waiting), p.total)
}

// groupServers are a group's servers, whatever the search field leaves on screen.
func (a *app) groupServers(id string) []server {
	switch id {
	case allServers:
		return a.subscriptions.servers
	case favouritesGroupID:
		return a.favouriteServers()
	}
	var out []server
	for _, s := range a.subscriptions.servers {
		if s.key.sub == id || (id == "custom" && s.key.sub == "") {
			out = append(out, s)
		}
	}
	return out
}

// useFastest tests a group's servers and selects the fastest. Servers under test already
// are waited for, not tested twice.
func (a *app) useFastest(scope string) {
	a.stopFastest()
	targets := a.groupServers(scope)
	if len(targets) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &fastestPick{scope: scope, cancel: cancel, waiting: make(map[serverKey]bool, len(targets)), power: a.chosenPower(), active: a.chosenServer()}
	for _, s := range targets {
		p.waiting[s.key] = !a.testing[s.key]
	}
	p.total = len(p.waiting)
	a.fastest = p
	bump(a.uiLatency)
	a.probeFor(p, ctx, false, targets)
}

// stopFastest ends the search and its probes, and changes nothing. The rows stop at once,
// so a new test can have them before the old streams have wound down.
func (a *app) stopFastest() {
	p := a.fastest
	if p == nil {
		return
	}
	a.fastest = nil
	p.ended = true
	p.cancel()
	for k, own := range p.waiting {
		if own {
			delete(a.testing, k)
		}
	}
	bump(a.uiLatency)
}

// releaseFastest gives up on selecting but lets the probes finish, as a plain test.
func (a *app) releaseFastest() {
	if a.fastest != nil {
		a.fastest = nil
		bump(a.uiLatency)
	}
}

// chosenPower and chosenServer are the person's latest choices, whether or not the daemon
// has carried them out.
func (a *app) chosenPower() bool {
	if on, ok := a.pend.power.get(); ok {
		return on
	}
	return a.wantsOn()
}

func (a *app) chosenServer() serverKey {
	if k, ok := a.pend.active.get(); ok {
		return k
	}
	return serverKey{a.status.GetActiveSubscriptionId(), a.status.GetActiveConfigId()}
}

// checkFastest stops the search when the daemon reports a choice made elsewhere, as in the
// command line.
func (a *app) checkFastest() {
	if p := a.fastest; p != nil && (a.chosenPower() != p.power || a.chosenServer() != p.active) {
		a.stopFastest()
	}
}

// settleFastest takes a server's verdict from any probe; nil is one that never came.
func (a *app) settleFastest(k serverKey, r *pb.LatencyResult) {
	p := a.fastest
	if p == nil {
		return
	}
	if _, ok := p.waiting[k]; !ok {
		return
	}
	delete(p.waiting, k)
	if r != nil && r.GetError() == "" {
		p.answers = append(p.answers, fastestAnswer{key: k, ms: r.GetLatencyMs(), gen: a.latencyGen[k]})
	}
	if len(p.waiting) == 0 {
		a.finishFastest(p)
		return
	}
	bump(a.uiLatency)
}

func (a *app) finishFastest(p *fastestPick) {
	defer a.refreshUI()
	a.fastest = nil
	p.ended = true
	p.cancel()
	bump(a.uiLatency)

	var best server
	bestMs := int64(-1)
	for _, r := range p.answers {
		s, listed := a.subscriptions.byKey[r.key]
		if !listed || a.latencyGen[r.key] != r.gen { // a refresh removed or replaced it
			continue
		}
		if bestMs < 0 || r.ms < bestMs {
			best, bestMs = s, r.ms
		}
	}
	switch active, ok := a.activeKey(); {
	case bestMs < 0 && p.err != nil:
		a.fail("Couldn't complete the latency test: ", p.err)
	case bestMs < 0:
		a.notifyWarning("No server responded")
	case ok && active == best.key:
		a.notify("The fastest server is already selected")
	default:
		a.selectServerFor("fastest", best, func() {
			// The main page shows the server it chose. A subscription's own page only
			// marks its row, which can be anywhere in the list.
			if a.path != mainPath {
				title, _ := serverMenuLabel(best)
				a.notifySuccess("Selected " + title)
			}
		})
	}
}

// fastestButton starts a group's search and, while it runs, stops it. The one for every
// server stops any search: its group's own button can be scrolled out of sight.
func (a *app) fastestButton(p palette, scope, title string, size iconSize, variant iconVariant, glyph float32) {
	// Only starting and ending change the button, so results keep its tooltip.
	ui.DynamicOn(func() bool {
		a.uiLatency.Get()
		return a.fastest != nil && (scope == allServers || a.fastest.scope == scope)
	}, func(running bool) {
		key := "fastest-" + scope
		if running {
			iconButton(key, iconX, "Stop testing", p, size, variant, glyph).OnClick(a.stopFastest)
			return
		}
		iconButton(key, iconTrophy, title, p, size, variant, glyph).OnClick(func() { a.useFastest(scope) })
	})
}

// fastestProgress counts the servers a search has heard about, beside the button that
// stops it.
func (a *app) fastestProgress(p palette) {
	running := func() bool { a.uiLatency.Get(); return a.fastest != nil }
	ui.Show(running, func() {
		ui.Text(func() string {
			a.uiLatency.Get()
			if a.fastest == nil {
				return ""
			}
			return a.fastest.progress()
		}).Style(style.FontSize(sizeCaption), style.FixedLineHeight(14), style.TextColor(p.muted), style.FontFeatures("tnum"), style.NoShrink(true))
	})
}

package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Use the fastest server: `masir use --fastest` in the app. It tests every server with the
// probe the rows use, so the rows show it as a test, and then selects the one that answered
// fastest as a click on its row would.
//
// With many servers that takes a while, so it stays out of the way of the controls people
// use all the time: its button, progress and outcome are one area at the end of the list.
//
// It acts on the person's behalf a while after they asked, so anything they do about the
// connection in the meantime ends it: selecting a server, changing the power, starting a
// test, or leaving the list it runs in.

// fastestPick is one search. Only the main thread reads or changes it.
type fastestPick struct {
	ctx    context.Context // its probes'
	cancel context.CancelFunc
	ended  bool // selected, given up or stopped: what its probes still say is dropped

	// waiting holds the servers without a verdict; the value says this search started
	// the probe, rather than finding one running.
	waiting map[serverKey]bool
	total   int
	heard   []fastestAnswer // in the order they came, which decides a tie
	err     error           // the first subscription that couldn't be tested
	// idle holds the idle limits of the search's own probes. They can wait for the daemon's
	// slots behind a test that was running already, whose results show it is moving.
	idle []*time.Timer

	// The connection as it stood at the start.
	power  bool
	active serverKey
}

// fastestAnswer is a server that was measured, whether it responded or not. How fast it is
// stands in its row, where a newer test can have replaced the search's own result.
type fastestAnswer struct {
	key       serverKey
	gen       uint64
	responded bool
}

// over reports that the probes' results have no use. A plain test is never over.
func (p *fastestPick) over() bool { return p != nil && p.ended }

func (p *fastestPick) progress() string {
	return fmt.Sprintf("Tested %d of %d", p.total-len(p.waiting), p.total)
}

// fastestNote says why a search changed nothing, and what can be done about it. problem
// marks a failure, rather than having nothing to change.
type fastestNote struct {
	title, hint string
	problem     bool
	active      serverKey // the server in use then; the note goes when another is chosen
}

func (n fastestNote) text() string {
	if n.hint == "" {
		return n.title
	}
	return n.title + ". " + n.hint
}

// useFastest tests every server and selects the fastest. Servers under test already
// are waited for, not tested twice.
func (a *app) useFastest() {
	a.stopFastest()
	targets := a.subscriptions.servers
	if len(targets) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &fastestPick{ctx: ctx, cancel: cancel, waiting: make(map[serverKey]bool, len(targets)), power: a.chosenPower(), active: a.chosenServer()}
	for _, s := range targets {
		p.waiting[s.key] = !a.testing[s.key]
	}
	p.total = len(p.waiting)
	a.fastest = p
	bump(a.uiLatency)
	a.probeFor(p, "", p.ctx, false, targets)
}

// stopFastest ends the search and its probes, and changes nothing. The rows stop at once,
// so a new test can have them before the old streams have wound down.
func (a *app) stopFastest() {
	a.clearFastestNote()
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
	a.clearFastestNote()
	if a.fastest != nil {
		a.fastest = nil
		bump(a.uiLatency)
	}
}

func (a *app) clearFastestNote() {
	if a.fastestNote != (fastestNote{}) {
		a.fastestNote = fastestNote{}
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
	if a.fastestNote.active != a.chosenServer() {
		a.clearFastestNote()
	}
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
	if r != nil {
		p.heard = append(p.heard, fastestAnswer{key: k, gen: a.latencyGen[k], responded: r.GetError() == ""})
		for _, t := range p.idle {
			t.Reset(latencyIdleLimit)
		}
	}
	if len(p.waiting) == 0 {
		a.finishFastest(p)
		return
	}
	bump(a.uiLatency)
}

// takeOverFastest makes the servers the search only waited for its own, and tests them. It is
// for the ones a test that ended early left out.
func (a *app) takeOverFastest(left []server) {
	p := a.fastest
	for _, s := range left {
		p.waiting[s.key] = true
	}
	a.probeFor(p, "", p.ctx, false, left)
}

// borrowsFastest says whether the search waits for a probe of k that it didn't start.
func (a *app) borrowsFastest(k serverKey) bool {
	if a.fastest == nil {
		return false
	}
	own, waiting := a.fastest.waiting[k]
	return waiting && !own
}

func (a *app) finishFastest(p *fastestPick) {
	defer a.refreshUI()
	a.fastest = nil
	p.ended = true
	p.cancel()
	bump(a.uiLatency)

	var best server
	bestMs := int64(-1)
	expired := false
	for _, r := range p.heard {
		s, listed := a.subscriptions.byKey[r.key]
		if !listed || a.latencyGen[r.key] != r.gen { // a refresh removed or replaced it
			continue
		}
		ms, shown := a.latency[r.key]
		if !shown {
			expired = expired || r.responded
			continue
		}
		if ms < 0 { // it didn't respond
			continue
		}
		if bestMs < 0 || ms < bestMs {
			best, bestMs = s, ms
		}
	}
	switch active, ok := a.activeKey(); {
	case bestMs < 0 && p.err != nil && isConnectionDrop(p.err):
		a.fail("Couldn't test the servers: ", p.err) // the one notice every action shares
	case expired: // any server still measured has too few left to compare with
		a.noteFastest(fastestNote{title: "The results are too old now. Try again."})
	case bestMs < 0 && p.err != nil:
		const action = "Couldn't test the servers"
		recordFailure(action, p.err.Error())
		a.noteFastest(fastestNote{title: action, hint: inlineHint(p.err, "try again in a moment"), problem: true})
	case bestMs < 0:
		a.noteFastest(fastestNote{title: "No server responded", problem: true})
	case ok && active == best.key:
		a.noteFastest(fastestNote{title: "The fastest server is already selected"})
	default:
		a.selectServerFor("fastest", best, nil, nil)
	}
}

// noteFastest tells how the search ended in the area it ran in. A person who scrolled or
// filtered the area out of sight gets a toast, as nothing else would tell them.
func (a *app) noteFastest(n fastestNote) {
	_, last := a.serversList.Visible()
	switch {
	case a.showsFastest() && a.isFastestArea(last-1):
		n.active = a.chosenServer()
		a.fastestNote = n
		bump(a.uiLatency)
		a.serversList.ScrollToEnd() // its line may be below the edge, and a long reason takes another
	case n.hint != "":
		a.actionError(n.title, n.hint)
	case n.problem:
		a.notifyWarning(n.title)
	default:
		a.notify(n.title)
	}
}

// ---- the area at the end of the server list ----

const (
	fastestAreaKey = "fastest-server" // server and group keys start with "s:", "f:" or "g:"

	fastestSlotHeight float32 = 26 // a thin button's, which the progress takes over
	fastestLineHeight float32 = 15
	// fastestAreaHeight is the area while idle or running: the divider, the button, the
	// line under it and the padding around them.
	fastestAreaHeight         = 1 + 2*fastestAreaPad + fastestSlotHeight + fastestAreaGap + fastestLineHeight
	fastestAreaPad    float32 = 8
	fastestAreaGap    float32 = 6
)

// showsFastest says whether the list ends with the area. One server has no rival. A search
// field with text in it asks for certain servers, and a button for all of them under those
// would read as choosing among them. A search that is running keeps its way to stop, whatever
// becomes of the list.
func (a *app) showsFastest() bool {
	return a.fastest != nil || len(a.subscriptions.servers) > 1 && strings.TrimSpace(a.query) == ""
}

// isFastestArea tells the area from the headers and servers by its row in the list: it is
// the one after them, and never one of a.serverItems.
func (a *app) isFastestArea(row int) bool { return row == len(a.serverItems) }

// fastestArea is the button that starts a search, or the progress and Stop of the one that
// is running, and a line that says what to expect or how the last one ended.
func (a *app) fastestArea(p palette) {
	c := ui.Current()
	// The margins undo the list's padding, as the group headers' do.
	listEndArea(p, style.Margin(0, -tw(1.5), 0, -tw(1)), func() {
		// Only starting and ending change the slot; results update the text in it.
		var control ui.Element
		byKeyboard := false
		ui.DynamicOn(func() bool {
			a.uiLatency.Get()
			byKeyboard = ui.Untrack(control.FocusVisible) // before the control goes
			return a.fastest != nil
		}, func(running bool) {
			if running {
				control = a.fastestProgress(p)
			} else {
				control = listEndButton("fastest-start", iconZap, "Use the Fastest Server", p).OnClick(a.useFastest)
			}
			// The keyboard stays in the area when one control replaces the other.
			if byKeyboard {
				control.AutoFocus()
			}
		})
		note := func() fastestNote { a.uiLatency.Get(); return a.fastestNote }
		// Said once, as it comes: not again whenever the area scrolls back into view.
		ui.Watch(note, func(n, _ fastestNote) { c.Announce(n.text()) })
		ui.DynamicOn(note, func(n fastestNote) {
			text, color := "Tests every server, so it can take a while", p.muted
			if n.title != "" {
				text = n.text()
			}
			if n.problem {
				color = p.errorC
			}
			listEndLine(text, color)
		})
	})
}

// listEndArea is what a list of servers offers after its last row: a divider over a button
// and a line about it. margin undoes the list's own padding.
func listEndArea(p palette, margin style.Attr, build func()) {
	ui.Column().Style(margin, style.NoShrink(true)).Children(func() {
		ui.Box().Style(style.Height(1), style.Background(p.borderSubtle), style.NoShrink(true))
		ui.Column().Style(style.Padding(fastestAreaPad), style.Gap(fastestAreaGap), style.NoShrink(true)).Children(build)
	})
}

func listEndButton(key string, icon *ui.SVG, text string, p palette) ui.Element {
	return thinIconButton(key, icon, text, p).Style(style.Width(style.Fill))
}

func listEndLine(text string, color style.Color) {
	label(text, sizeCaption, fastestLineHeight, 400, color).Style(style.TextAlign(style.Center))
}

// fastestProgress counts the servers heard about, and returns the button that stops.
func (a *app) fastestProgress(p palette) (stop ui.Element) {
	// No box of its own: the count is a line of the area, and Stop its one button.
	ui.Row().Key("fastest-progress").Style(style.Height(fastestSlotHeight), style.Padding(0, 0, 0, tw(1)), style.Gap(tw(2)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Spinner().Style(style.Width(12), style.Height(12), style.NoShrink(true))
		ui.Text(func() string {
			a.uiLatency.Get()
			if a.fastest == nil {
				return ""
			}
			return a.fastest.progress()
		}).Style(style.FontSize(sizeCaption), style.FixedLineHeight(18), style.FontWeight(500), style.TextColor(p.text), style.FontFeatures("tnum"), style.SingleLine(true), style.Grow(1), style.Basis(0), style.MinWidth(0))
		stop = thinButton("fastest-stop", "Stop", false, false, false, p).Label("Stop testing").OnClick(a.stopFastest)
	})
	return stop
}

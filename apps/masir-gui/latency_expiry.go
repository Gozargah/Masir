package main

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// latencyKeep is how long latency results outlive the person's attention. An old result
// says more about the network of that moment than about the server.
const latencyKeep = 5 * time.Minute

var latencyExpiryAfter = time.AfterFunc

// leaveLatency starts the countdown when the panel closes or loses focus. A window that
// is hidden after it lost focus keeps the first countdown.
func (a *app) leaveLatency() {
	if !a.awaySince.IsZero() {
		return
	}
	// Wall time: the monotonic clock may stand still while the computer sleeps.
	a.countLatencyDown(nowTime().Round(0))
}

func (a *app) countLatencyDown(since time.Time) {
	if a.awayTimer != nil {
		a.awayTimer.Stop()
	}
	a.awaySince = since
	a.awayTimer = latencyExpiryAfter(latencyKeep, func() {
		a.post(func() {
			// Still away, and the same countdown. A running test starts a new one.
			if a.awaySince.Equal(since) && a.latencyTests == 0 {
				// Not up to now: a result from during the absence (the CLI's) is recent.
				a.expireLatency(nowTime().Add(-latencyKeep))
			}
		})
	})
}

// returnLatency ends the countdown when the panel opens or gets focus. The next absence
// counts from zero.
func (a *app) returnLatency() {
	if a.awaySince.IsZero() {
		return
	}
	now := nowTime().Round(0)
	away := now.Sub(a.awaySince)
	a.awaySince = time.Time{}
	if a.awayTimer != nil {
		a.awayTimer.Stop()
		a.awayTimer = nil
	}
	if away >= latencyKeep && a.latencyTests == 0 {
		// The timer may have slept with the computer, and a server that was in use for a
		// part of the absence left its last probe behind.
		a.expireLatency(now.Add(-latencyKeep))
	}
}

// latencyTestEnded is called when a test the person started is done with a subscription. A
// long list takes many minutes; whoever waits elsewhere gets the full time to come back to
// its results.
func (a *app) latencyTestEnded() {
	a.latencyTests--
	if a.latencyTests == 0 && !a.awaySince.IsZero() {
		a.countLatencyDown(nowTime().Round(0))
	}
}

// expireLatency forgets the results measured up to cutoff, and keeps the daemon's saved
// copies of them out. The server in use stays: it is measured all the time.
func (a *app) expireLatency(cutoff time.Time) {
	ms := cutoff.UnixMilli()
	a.latencyFloor = max(a.latencyFloor, ms)
	inUse, on := a.activeProbeTarget()
	for key := range a.latency {
		if (on && key == inUse) || a.latencyAt[key] > ms {
			continue
		}
		delete(a.latency, key)
	}
	a.clearFastestNote() // it speaks of results that are gone
	bump(a.uiLatency)
}

// newerLatency reports whether a result the daemon saved at testedAt should replace what
// the app has: it is newer, and not from before the last expiry.
func (a *app) newerLatency(key serverKey, testedAt int64) bool {
	return testedAt > max(a.latencyAt[key], a.latencyFloor)
}

// serverLatency is the badge of a server's row. A server without a result has none; its
// context menu tests it.
func (a *app) serverLatency(key string, s server, p palette) {
	read := func() (int64, bool) {
		a.uiLatency.Get()
		return a.latency[s.key], a.testing[s.key]
	}
	ui.Show(func() bool {
		ms, testing := read()
		return ms != 0 || testing
	}, func() {
		latencyBadge(key, a.latency[s.key], a.testing[s.key], p, read).OnClick(func() {
			defer a.refreshUI()
			a.testServers(s)
		})
	})
}

package main

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

// stillWorking stands where a change shows that it is being made, once it has taken longer
// than limits.Action.
const stillWorking = "Still working…"

// changeLateAfter schedules that; tests replace it.
var changeLateAfter = func(d time.Duration, fn func()) { time.AfterFunc(d, fn) }

// followed is the context of a change that the daemon applies, for as long as that takes. It
// has no deadline: the daemon drops a change whose caller left while it waited for its turn,
// and a page that says "failed" about one that is still being applied is wrong a moment
// later. After limits.Action the page says that Masir is still working, until done. Call it
// where the call is made, off the main thread, and done after the answer.
func (a *app) followed() (ctx context.Context, done func()) {
	const (
		waiting = iota
		late
		answered
	)
	var state atomic.Int32
	changeLateAfter(limits.Action, func() {
		if state.Load() != waiting {
			return
		}
		a.postUI(func() {
			if state.CompareAndSwap(waiting, late) {
				a.lateChanges++
			}
		})
	})
	ctx, cancel := context.WithCancel(context.Background())
	return ctx, func() {
		cancel()
		if state.Swap(answered) == late {
			a.postUI(func() { a.lateChanges-- })
		}
	}
}

func (a *app) stillWorking() bool { return a.lateChanges > 0 }

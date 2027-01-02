package main

import "github.com/egoist/mygo/ui"

// Business state stays on the main thread. A revision wakes derived bindings
// after a daemon reply or a UI action; inputs themselves retain their signals.
func (a *app) refreshUI() {
	for value, sig := range a.uiTexts {
		sig.Set(*value)
	}
	a.uiRevision.Update(func(v uint64) uint64 { return v + 1 })
	if a.launchConnectWaiting {
		a.maybeConnectOnLaunch()
	}
	// A list that lost its card is closed with no movement: the frames after this one
	// confirm the height of the page without it (confirmRest).
	closed := a.keepOpenListInItsCard()
	if a.frameLive && a.frameLoop != nil && (closed || a.willMove()) {
		a.frameLoop.Start()
	}
}

// bump wakes the bindings that read sig, and only them.
func bump(sig *ui.Signal[uint64]) { sig.Update(func(v uint64) uint64 { return v + 1 }) }

func (a *app) refreshStatus()   { bump(a.uiStatus) }
func (a *app) refreshClock()    { bump(a.uiClock) }
func (a *app) postUI(fn func()) { a.post(func() { fn(); a.refreshUI() }) }
func binding[T any](a *app, read func() T) func() T {
	return func() T { a.uiRevision.Get(); a.uiStatus.Get(); return read() }
}

// trackText makes sig the live text for value, so refreshUI can push an
// external change into the field; the entry goes when the field does.
func (a *app) trackText(value *string, sig *ui.Signal[string]) {
	a.uiTexts[value] = sig
	ui.OnCleanup(func() {
		if a.uiTexts[value] == sig {
			delete(a.uiTexts, value)
		}
	})
}

func (a *app) animateNext() {
	if a.frameLive && a.frameLoop != nil {
		a.frameLoop.Start()
	}
}
func frameBinding[T any](a *app, read func() T) func() T {
	return func() T { a.uiFrame.Get(); a.uiRevision.Get(); return read() }
}

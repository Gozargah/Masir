package main

// Business state stays on the main thread. A revision wakes derived bindings
// after a daemon reply or a UI action; inputs themselves retain their signals.
func (a *app) refreshUI() {
	for value, sig := range a.uiTexts {
		sig.Set(*value)
	}
	a.uiRevision.Update(func(v uint64) uint64 { return v + 1 })
	if a.frameLoop != nil && a.willMove() {
		a.frameLoop.Start()
	}
}
func (a *app) postUI(fn func()) { a.post(func() { fn(); a.refreshUI() }) }
func binding[T any](a *app, read func() T) func() T {
	return func() T { a.uiRevision.Get(); return read() }
}

func (a *app) animateNext() {
	if a.frameLoop != nil {
		a.frameLoop.Start()
	}
}
func frameBinding[T any](a *app, read func() T) func() T {
	return func() T { a.uiFrame.Get(); a.uiRevision.Get(); return read() }
}

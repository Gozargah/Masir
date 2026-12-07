package main

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// A rule accordion shares one progress value between its height, arrow, and
// reveal scrolling. Its input subtree lives until the closing animation ends.
type ruleAccordionPart struct {
	Trigger     ui.Element
	open        *ui.Signal[bool]
	progress    *ui.Animated
	host, inner ui.Element
	container   ui.Element
	key         string
}

func (a *app) ruleAccordion(acc *ui.AccordionParts, key string) *ruleAccordionPart {
	open := ui.NewSignal(a.rulePage.expanded == key)
	ui.Watch(binding(a, func() bool { return a.rulePage.expanded == key }), func(v, _ bool) { open.Set(v) })
	part := acc.Item(open)
	p := &ruleAccordionPart{Trigger: part.Trigger, open: open, key: key}
	target := func() float32 {
		if open.Get() {
			return 1
		}
		return 0
	}
	p.progress = ui.NewAnimated(ui.Untrack(target), ruleAccordionScrollAnim)
	ui.Watch(target, func(v, _ float32) {
		if a.motion.instant {
			p.progress.Jump(v)
		} else {
			p.progress.Set(v)
		}
	})
	part.Trigger.OnChange(func() {
		if !a.rulePage.busy {
			a.toggleRuleAccordion(key)
		}
		a.refreshUI()
	})
	return p
}
func (p *ruleAccordionPart) Progress() float32 { return p.progress.Get() }

// Settled reports whether the accordion has finished opening. It is for the
// build pass, which cannot subscribe, so it peeks; use Progress in a binding.
func (p *ruleAccordionPart) Settled() bool { return p.progress.Peek() >= 1 }
func (p *ruleAccordionPart) Panel(fn func()) ui.Element {
	host := ui.Column().Style(s.NoShrink(true), s.Overflow(s.ClipY))
	natural := ui.NewSignal(float32(0))
	host.Style(s.Height(func() float64 { return float64(natural.Get() * p.progress.Get()) }))
	host.Children(func() {
		ui.Show(func() bool { return p.open.Get() || p.progress.Get() > 0 }, func() {
			p.inner = ui.Column().Style(s.NoShrink(true))
			p.inner.Children(fn)
			size := p.inner.Size()
			ui.Watch(size.Get, func(v, _ ui.Size) { natural.Set(v.Height) })
		})
	})
	p.host = host
	return host
}

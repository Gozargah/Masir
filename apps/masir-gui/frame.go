package main

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"runtime"
)

func (a *app) view() {
	c := ui.Current()
	if a.motion.instant {
		a.router.Transition = ui.PageNone
	}
	c.Root().Style(s.Background(s.Transparent))
	a.keepOpenListInItsCard()
	a.aimMotion()
	a.noteRest()
	loop := ui.OnFrame(func(ui.Frame) bool {
		a.syncPage()
		a.keepOpenListInItsCard()
		a.confirmRest()
		a.aimMotion()
		a.noteRest()
		a.uiFrame.Notify()
		// One frame more at rest: the next one takes the heights this one lays out.
		return a.willMove() || a.holdPage || a.pinMotion || !a.restSure
	})
	prev, prevLive := a.frameLoop, a.frameLive
	a.frameLoop, a.frameLive = loop, true
	ui.OnCleanup(func() {
		// A rebuilt root makes a new loop before the old component is
		// disposed; leave that loop in place. A rebuild that aborts keeps the
		// old root, so put its loop back rather than leaving a live loop
		// unreachable behind a nil field.
		if a.frameLoop == loop {
			a.frameLoop, a.frameLive = prev, prevLive
		}
	})

	a.watchNotices()

	ui.DynamicOn(func() bool { return c.Theme().Dark }, func(bool) {
		p := paletteFor()
		a.palette = p

		root := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.TextColor(p.text), s.FontSize(sizeBody), s.FixedLineHeight(18), s.Overflow(s.Clip))
		root.Style(s.Dynamic(func() s.Attr {
			if c.Vibrancy().Get() {
				return s.Attr{}
			}
			st := s.Background(c.Theme().Surface)
			if runtime.GOOS == "darwin" {
				st = s.Of(st, s.Radius(panelRadius), s.BorderWidth(1), s.BorderColor(p.borderDefault))
			}
			return st
		}))
		theme := *c.Theme()
		theme.ScrollbarWidth = 4
		theme.Scrollbar = p.scrollbar
		root.Children(func() {
			ui.Themed(&theme).Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Transparent)).Children(func() {
				ui.DynamicOn(binding(a, func() *ui.Router { return a.router }), func(router *ui.Router) {
					ui.Watch(router.Path, func(string, string) { a.syncPage(); a.refreshUI() })
					router.View(func(r *ui.Route) {
						if pg, ok := pageAt(pagePath(r.Path())); ok {
							r.Title(pg.title)
							pg.build(a, p)
						}
					})
				})

				a.contextMenu(p)
			})
		})
		a.toastViewport(p)
	})
}
func panelBorderWidth() float32 {
	if !ui.Current().Vibrancy().Get() && runtime.GOOS == "darwin" {
		return 1
	}
	return 0
}

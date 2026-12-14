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
	a.aimMotion()
	loop := ui.OnFrame(func(ui.Frame) bool {
		a.syncPage()
		a.aimMotion()
		a.uiFrame.Notify()
		return a.willMove() || a.holdPage || a.pinMotion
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

	delivered := map[string]bool{}
	ui.Watch(a.uiNotices.Get, func(uint64, uint64) {
		for _, msg := range append([]string(nil), a.notices...) {
			if delivered[msg] {
				continue
			}
			delivered[msg] = true
			d := a.noticeDetails[msg]
			if d.title == "" {
				d.title = msg
			}
			c.AddToast(ui.Toast{ID: msg, Title: d.title, Description: d.hint, Action: d.action, OnAction: d.retry, Type: a.noticeTypes[msg], Timeout: noticeTimeout(a.noticeTypes[msg]), OnClose: func() {
				delete(delivered, msg)
				delete(a.noticeTypes, msg)
				delete(a.noticeDetails, msg)
				for i, v := range a.notices {
					if v == msg {
						a.notices = append(a.notices[:i], a.notices[i+1:]...)
						break
					}
				}
				bump(a.uiNotices)
			}})
		}
	})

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

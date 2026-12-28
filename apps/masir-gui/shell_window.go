//go:build !darwin

package main

import (
	"math"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// show opens the app's window, or brings it back: a normal window with a title bar and a
// taskbar entry, whose close button puts it away in the tray. It is not resizable by the
// user: its height follows the page and its lists.
func (s *shell) show() {
	if s.open {
		s.win.Focus()
		s.a.checkForUpdateOnForeground()
		return
	}
	height := int(math.Round(float64(s.start())))
	if s.win == nil {
		s.win = mygo.NewWindow(mygo.WindowOptions{
			Title:             "Masir",
			Width:             panelWidth,
			Height:            height,
			UseContentSize:    true,
			DisableResize:     true, // the content decides its height
			DisableMaximize:   true,
			DisableFullScreen: true,
			Hidden:            true,
			BackgroundColor:   "light-dark(#f5f5f7, #1e1e1e)",
			Content:           ui.View(s.a.view),
		})
		s.win.OnBlur(func() {
			s.a.closeMenu()
			s.a.leaveLatency()
		})
		s.win.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting { // quitting closes it for good
				return
			}
			if s.tray == nil {
				// Without a tray icon there is no way back to the window: quit, and leave
				// the daemon running.
				s.quitting = true
				mygo.App.Quit()
				return
			}
			e.PreventDefault()
			s.hide() // closing puts it away in the tray
		})
		// Coming back to the window is a moment to ask whether a new release is out, as
		// opening the panel is on macOS. The check never blocks the focus.
		s.win.OnFocus(func() {
			s.a.returnLatency()
			s.a.checkForUpdateOnForeground()
		})
	}
	s.wantHeight, s.lastHeight, s.sizeQueued = height, height, false
	s.a.askedHeight = float32(height)
	s.win.SetContentSize(panelWidth, height)
	s.open = true
	bump(s.a.uiNotices) // what went wrong while it was closed shows now
	s.win.Show()
	s.win.Focus()
	s.sync()
	s.a.checkForUpdateOnForeground()
}

func (s *shell) hide() {
	if s.win == nil || !s.open {
		return
	}
	s.win.Hide()
	s.open = false
	s.sizeQueued = false
	s.stop()
}

// beforeTrayMenu leaves the window alone: its menu is the tray's, not the window's.
func (s *shell) beforeTrayMenu() {}

// platformReady makes the window follow the content's height every frame: a window of its
// own has no popover resize animation to fight, and a big jump would stretch the old frame
// until the new one is drawn.
func (s *shell) platformReady() { s.frameSize = true }

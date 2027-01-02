package main

import (
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"

	"github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/invitation"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

const (
	repoURL          = invitation.Repository
	docsTelemetryURL = "https://github.com/Gozargah/Masir/blob/master/docs/telemetry.md"
)

// openLimit bounds handing a file or a settings page to the system. Tests shorten it.
var openLimit = limits.Local

// openTerminal and showLoginItems wait for the system off the UI thread.
func (a *app) openTerminal(cmd string) {
	open := openTerminalIn
	a.async(func() {
		if err := open(cmd); err != nil {
			a.postUI(func() { a.fail("Couldn't open a terminal: ", err) })
		}
	})
}

func (a *app) showLoginItems() {
	a.async(func() {
		if err := openLoginItems(); err != nil {
			a.postUI(func() { a.fail("Couldn't open Login Items: ", err) })
		}
	})
}

// System hooks the pages use; tests replace them.
var (
	readClipboard = func() string {
		b, err := mygo.Clipboard.ReadFormat(transfer.Text)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	writeClipboard = func(text string) { mygo.Clipboard.WriteText(text) }
	openAtLogin    = func() bool { return mygo.App.OpenAtLogin() }
	setOpenAtLogin = func(on bool) error { return mygo.App.SetOpenAtLogin(on) }
	quit           = func() { mygo.App.Quit() }
	openTerminalIn = openTerminalCommand
	openFileIn     = openFile
	openURL        = func(raw string) error { return mygo.Shell.OpenExternal(raw) }
	nowTime        = time.Now
	noticeShown    = func() bool {
		dir, err := paths.ConfigDirNoCreate()
		return err == nil && analytics.NoticeShown(dir)
	}
	// markNoticeShown leaves the marker the daemon waits for before sending anonymous
	// analytics, once the app has shown the notice.
	markNoticeShown = func() {
		dir, err := paths.ConfigDir()
		if err != nil || analytics.NoticeShown(dir) {
			return
		}
		_ = analytics.MarkNoticeShown(dir)
	}
)

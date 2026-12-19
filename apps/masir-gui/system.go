package main

import (
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"

	"github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/invitation"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

const (
	repoURL          = invitation.Repository
	docsTelemetryURL = "https://github.com/Gozargah/Masir/blob/master/docs/telemetry.md"
)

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

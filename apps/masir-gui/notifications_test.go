package main

import (
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestNotificationsDismissAndExpire(t *testing.T) {
	for _, dark := range []bool{false, true} {
		name := "light"
		if dark {
			name = "dark"
		}
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			tt := newTestUI(a.view, panelWidth, 240)
			tt.SetDark(dark)
			a.fail("Couldn't connect: ", errors.New("permission denied"))
			tt.Frame()
			_, isError := tt.Find("Notification: Error")
			if !(tt.HasText("Couldn't connect") && tt.HasText("Administrator permission is required.")) || !isError {
				t.Fatal("failure did not render as an error")
			}
			if err := tt.Click("Dismiss notification"); err != nil {
				t.Fatal(err)
			}
			if tt.HasText("Couldn't connect") && tt.HasText("Administrator permission is required.") {
				t.Fatal("dismiss left the error visible")
			}
			a.notifyWarning("Check your settings")
			tt.Frame()
			tt.MoveTo(ui.Point{X: 2, Y: 2})
			tt.Advance(3 * time.Second)
			if !tt.HasText("Check your settings") {
				t.Fatal("warning vanished too soon")
			}
			// Hovering pauses the engine's timeout.
			b, _ := tt.Find("Notification: Warning")
			tt.MoveTo(ui.Point{X: b.X + 4, Y: b.Y + 4})
			tt.Advance(4 * time.Second)
			if !tt.HasText("Check your settings") {
				t.Fatal("hover did not pause the notification")
			}
			tt.MoveTo(ui.Point{X: 2, Y: 2})
			tt.Advance(2 * time.Second)
			if tt.HasText("Check your settings") {
				t.Fatal("warning did not expire after leaving it")
			}
			a.notifySuccess("Settings saved")
			tt.Frame()
			tt.MoveTo(ui.Point{X: 2, Y: 2})
			tt.Advance(1900 * time.Millisecond)
			if !tt.HasText("Settings saved") {
				t.Fatal("success vanished too soon")
			}
			tt.Advance(200 * time.Millisecond)
			if tt.HasText("Settings saved") {
				t.Fatal("success did not expire")
			}
		})
	}
}

func TestNotificationsUseNewestAndPreserveEarlierNotice(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(a.view, panelWidth, 240)
	a.notifyError("First failure")
	a.notifyError("First failure")
	a.notifyWarning("Second warning")
	tt.Frame()
	if !tt.HasText("Second warning") || tt.HasText("First failure") {
		t.Fatal("newest notice is not shown on its own")
	}
	if err := tt.Click("Dismiss notification"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("First failure") {
		t.Fatal("dismiss lost the previous error")
	}
	if err := tt.Click("Dismiss notification"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("First failure") {
		t.Fatal("duplicate error remained")
	}
}

func TestLongNotificationScrollsWithinPanel(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(a.view, panelWidth, 240)
	a.notifyError(strings.Repeat("The provider could not be reached. ", 30) + "End of error.")
	tt.Frame()
	card, ok := tt.Find("Notification: Error")
	if !ok {
		t.Fatal("missing error")
	}
	if card.X != 12 || card.W != panelWidth-24 || card.Y < 12 || card.Y+card.H > 228.5 {
		t.Fatalf("toast outside panel insets: %v", card)
	}
	close, ok := tt.Find("Dismiss notification")
	if !ok || close.W < 24 || close.H < 24 {
		t.Fatalf("dismiss target too small: %v", close)
	}
	message, ok := tt.Find("Notification message")
	if !ok {
		t.Fatal("missing message")
	}
	tt.Scroll(ui.Point{X: message.X + message.W/2, Y: message.Y + message.H/2}, 0, 3000)
	tt.Advance(time.Second)
	if err := tt.Click("Dismiss notification"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("Notification: Error") {
		t.Fatal("long notification could not be dismissed")
	}
}

func TestNotificationKeyboardDismissal(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(a.view, panelWidth, 240)
	a.notifyError("Keyboard dismissal")
	tt.Frame()
	for i := 0; i < 40 && !tt.Focused("Dismiss notification"); i++ {
		tt.Key(0, ui.KeyTab)
	}
	if !tt.Focused("Dismiss notification") {
		t.Fatal("Tab cannot reach dismiss")
	}
	tt.Key(0, ui.KeyEscape)
	if tt.HasText("Keyboard dismissal") {
		t.Fatal("Escape did not dismiss the focused notification")
	}
}

func TestNotificationMotionSettles(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	a.refreshUI()
	tt := newTestUI(a.view, panelWidth, 240)
	a.notifyError("Connection failed")
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	if !tt.HasText("Connection failed") {
		t.Fatal("notification did not enter")
	}
	if err := tt.Click("Dismiss notification"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(250 * time.Millisecond)
	if tt.HasText("Connection failed") {
		t.Fatal("notification exit did not finish")
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	tt.Advance(time.Second)
	if tt.FrameRequested() {
		t.Fatal("dismissed notification keeps requesting frames")
	}
}

func TestSingleLineNotificationCentersItsContents(t *testing.T) {
	for _, messageText := range []string{"Settings saved", "Update available"} {
		for _, dark := range []bool{false, true} {
			name := "light"
			if dark {
				name = "dark"
			}
			t.Run(name+"/"+messageText, func(t *testing.T) {
				a := newTestApp(ukServers())
				tt := newTestUI(a.view, panelWidth, 240)
				tt.SetDark(dark)
				a.notify(messageText)
				tt.Frame()
				card, ok := tt.Find("Notification: Notice")
				if !ok {
					t.Fatal("missing toast")
				}
				icon, ok := tt.Find("Notification status icon")
				if !ok {
					t.Fatal("missing status icon")
				}
				message, ok := tt.Find(messageText)
				if !ok {
					t.Fatal("missing message")
				}
				if card.W > message.W+45 || card.H > 30 || abs32(card.X+card.W/2-panelWidth/2) > 0.5 {
					t.Fatalf("a confirmation is a centered pill as wide as its words: %v", card)
				}
				center := card.Y + card.H/2
				for name, r := range map[string]ui.Rect{"icon": icon, "message": message} {
					if abs32(r.Y+r.H/2-center) > 0.1 {
						t.Fatalf("%s is not centered: %v, toast %v", name, r, card)
					}
				}
				if gap := message.X - (icon.X + icon.W); abs32(gap-5) > 0.1 {
					t.Fatalf("icon-to-text gap is %.1f, want 5", gap)
				}
			})
		}
	}
}

func TestMultilineNotificationAlignsIconWithFirstLine(t *testing.T) {
	for _, dark := range []bool{false, true} {
		name := "light"
		if dark {
			name = "dark"
		}
		t.Run(name, func(t *testing.T) {
			a := newTestApp(ukServers())
			tt := newTestUI(a.view, panelWidth, 240)
			tt.SetDark(dark)
			a.notifyWarning("Adding rules")
			tt.Frame()
			firstLine, ok := tt.Find("Adding rules")
			if !ok {
				t.Fatal("missing first-line reference")
			}
			if err := tt.Click("Dismiss notification"); err != nil {
				t.Fatal(err)
			}
			text := "Adding rules from the panel isn't available yet"
			a.notifyWarning(text)
			tt.Frame()
			icon, ok := tt.Find("Notification status icon")
			if !ok {
				t.Fatal("missing icon")
			}
			message, ok := tt.Find(text)
			if !ok {
				t.Fatal("missing message")
			}
			if message.H < 24 {
				t.Fatalf("fixture did not wrap: %v", message)
			}
			if abs32(icon.Y+icon.H/2-(message.Y+firstLine.H/2)) > 0.1 {
				t.Fatalf("icon is not centered on first line: icon %v, message %v", icon, message)
			}
		})
	}
}

// The dismiss button takes room from the title only: a description uses the whole width.
func TestNotificationDescriptionUsesTheWholeWidth(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(a.view, panelWidth, 240)
	tt.Frame()
	const hint = "It combines several servers, and a share link holds only one."
	a.actionError("Couldn't copy a share link", hint)
	tt.Frame()
	tt.Frame()
	title, ok1 := tt.Find("Couldn't copy a share link")
	text, ok2 := tt.Find(hint)
	if !ok1 || !ok2 {
		t.Fatalf("missing toast text: %q", tt.Texts())
	}
	if text.X >= title.X || text.X+text.W < panelWidth-12-1-10-28 || text.Y < title.Y+title.H {
		t.Fatalf("description %+v, title %+v", text, title)
	}
	if dir := os.Getenv("MASIR_TOAST_SNAPSHOTS"); dir != "" {
		tt.Advance(time.Second)
		f, err := os.Create(filepath.Join(dir, "description.png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
}

// A confirmation replaces the one before it and is gone for good on a click.
func TestConfirmationsReplaceEachOther(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(a.view, panelWidth, 240)
	tt.Frame()
	a.notifySuccess("First done")
	tt.Frame()
	a.notifySuccess("Second done")
	tt.Frame()
	if !tt.HasText("Second done") || tt.HasText("First done") {
		t.Fatalf("texts = %q", tt.Texts())
	}
	if err := tt.Click("Notification: Done"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("First done") || tt.HasText("Second done") || len(a.notices) != 0 {
		t.Fatalf("a confirmation came back: %q", a.notices)
	}
}

// A confirmation shows beside a problem: covering it hid the error, and brought it back later.
func TestConfirmationNeverHidesAProblem(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(a.view, panelWidth, 240)
	tt.Frame()
	a.notifyError("It failed")
	tt.Frame()
	a.notifySuccess("It worked")
	tt.Frame()
	problem, ok1 := tt.Find("Notification: Error")
	done, ok2 := tt.Find("Notification: Done")
	if !ok1 || !ok2 || done.Y < problem.Y+problem.H {
		t.Fatalf("error %v %v, confirmation %v %v", problem, ok1, done, ok2)
	}
}

func TestRepeatedNoticeShowsForItsWholeTimeAgain(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(a.view, panelWidth, 240)
	tt.Frame()
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	for range 3 {
		a.notifySuccess("Share link copied")
		tt.Frame()
		tt.Advance(1500 * time.Millisecond)
		if !tt.HasText("Share link copied") {
			t.Fatal("a repeat kept the first one's time")
		}
	}
	tt.Advance(time.Second)
	if tt.HasText("Share link copied") {
		t.Fatal("the repeat never expired")
	}
}

// A toast is about the page it came up on, and goes with it. One raised after the page changed
// is for the page that opened, and one that nobody has seen stays.
func TestToastsDontFollowToAnotherPage(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	a.notifyError("It failed")
	a.notifyError("It failed again")
	a.notifySuccess("It worked")
	tt.Frame()
	a.openPage(subscriptionsPath)
	tt.Frame()
	if len(a.notices) != 0 || tt.HasText("It failed") || tt.HasText("It failed again") || tt.HasText("It worked") {
		t.Fatalf("after opening a page: %q", a.notices)
	}
	a.notifyError("It failed")
	a.goBack()
	a.notifyError("Said after it")
	tt.Frame()
	if len(a.notices) != 1 || tt.HasText("It failed") || !tt.HasText("Said after it") {
		t.Fatalf("after going back: %q", a.notices)
	}
	a.notices, a.noticeByID = nil, nil
	hidden := true
	a.panelHidden = func() bool { return hidden }
	a.notifyError("Failed while closed")
	a.openPage(subscriptionsPath)
	hidden = false
	bump(a.uiNotices)
	tt.Frame()
	if !tt.HasText("Failed while closed") {
		t.Fatalf("a problem nobody saw is gone: %q", a.notices)
	}
}

// macOS makes a new window for each open, and Windows and Linux hide the one they have.
func TestClosingThePanelForgetsWhatWasShown(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		a := newTestApp(ukServers())
		s := &shell{a: a, open: true}
		a.panelHidden = func() bool { return !s.open }
		tt := newTestUI(a.view, panelWidth, 240)
		tt.Frame()
		a.notifyError("Seen error")
		a.notifySuccess("Seen success")
		tt.Frame()

		s.open = false
		s.stop()
		tt.Frame()
		a.notifySuccess("Finished while closed")
		a.notifyError("Failed while closed")
		if persistent {
			tt.Advance(time.Minute) // nobody is looking: the error's time must not pass
		} else {
			tt = newTestUI(a.view, panelWidth, 240)
		}

		s.open = true
		bump(a.uiNotices)
		tt.Frame()
		tt.Frame()
		if tt.HasText("Seen error") || tt.HasText("Seen success") || tt.HasText("Finished while closed") {
			t.Fatalf("persistent=%v: replayed %q", persistent, a.notices)
		}
		if !tt.HasText("Failed while closed") {
			t.Fatalf("persistent=%v: lost the error raised while closed: %q", persistent, a.notices)
		}
		tt.MoveTo(ui.Point{X: 2, Y: 2})
		tt.Advance(6100 * time.Millisecond)
		if tt.HasText("Failed while closed") || len(a.notices) != 0 {
			t.Fatalf("persistent=%v: the error never expired: %q", persistent, a.notices)
		}
	}
}

// The footer holds the update button and Settings. A toast must not cover either, nor take
// clicks beside a pill.
func TestToastsLeaveTheFooterUsable(t *testing.T) {
	a := newTestApp(ukServers())
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	tt := newTestUI(a.view, panelWidth, 900)
	tt.Frame()
	tt.Frame()
	tt.Resize(panelWidth, a.restHeight())
	tt.Frame()
	a.notifyError(strings.Repeat("The provider could not be reached. ", 30))
	a.notifySuccess("Share link copied")
	tt.Frame()
	pill, ok := tt.Find("Notification: Done")
	if !ok {
		t.Fatal("missing confirmation")
	}
	for _, name := range []string{a.updateLabel(), "Settings"} {
		b, ok := tt.Find(name)
		if !ok || pill.Y+pill.H > b.Y {
			t.Fatalf("%s %v is under the toast %v", name, b, pill)
		}
	}
	if err := tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	if a.path != settingsPath {
		t.Fatalf("the toasts took the click on Settings, path = %q", a.path)
	}
}

func TestFooterFollowsAManualUpdateCheck(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }
	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.1.0")
	a := newTestApp(f)
	a.version = "0.1.0"
	a.applyRelease(f.release)
	tt := tester(a)
	release := held(a)
	a.checkForUpdatesManual()
	a.refreshUI()
	tt.Frame()
	if !tt.HasText("Checking for updates…") || tt.HasText("Masir v0.1.0") {
		t.Fatalf("texts = %q", tt.Texts())
	}
	release()
	tt.Frame()
	if !tt.HasText("Masir is up to date") || len(a.notices) != 0 {
		t.Fatalf("texts = %q", tt.Texts())
	}
	tt.Advance(upToDateFor + 100*time.Millisecond)
	if !tt.HasText("Masir v0.1.0") || a.updates.state.upToDate {
		t.Fatalf("the version didn't come back: %q", tt.Texts())
	}
}

// A check asked for while the channel is changing answers for the new channel by itself.
func TestManualCheckRunsOnceTheChannelIsSaved(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }
	for _, fail := range []bool{false, true} {
		f := ukServers()
		f.release = releaseInfo("0.1.0", "0.1.0")
		a := newTestApp(f)
		a.applyRelease(f.release)
		if fail {
			f.failSettings = errors.New("refused")
		}
		release := held(a)
		a.setBetaUpdates(true)
		a.checkForUpdatesManual()
		if f.called("check update force") || !a.updates.state.manualQueued {
			t.Fatal("the check didn't wait for the channel")
		}
		release()
		if f.count("check update force") != 1 || a.updates.state.manualQueued || a.updates.state.manualActive {
			t.Fatalf("fail=%v: want one finished check: %+v", fail, f.calls)
		}
	}
}

// The form is gone by then, so its own error line can't say it. Closing the panel leaves an
// import running, unlike leaving the page, which cancels it.
func TestImportFailureAfterThePageIsGoneIsTold(t *testing.T) {
	f := ukServers()
	f.failAdd = errors.New("network timeout")
	a := newTestApp(f)
	release := held(a)
	a.openPage(addSubscriptionPath)
	a.subURL = "https://example.com/sub"
	a.addSubscription()
	a.resetForOpen()
	release()
	if len(a.notices) != 1 || !strings.HasPrefix(a.notices[0], "Couldn't add the subscription") {
		t.Fatalf("notices = %q", a.notices)
	}

	b, _, _ := newLocalApp(t)
	release = held(b)
	b.openPage(addSubscriptionPath)
	b.importServers("{")
	b.goBack()
	release()
	if len(b.notices) != 1 || !strings.HasPrefix(b.notices[0], "Couldn't import the servers") {
		t.Fatalf("notices = %q", b.notices)
	}
}

// A second click changes nothing while a check runs: queued behind it, nothing would run it.
func TestSecondManualCheckDuringAFailedChannelSaveIsNotStuck(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }
	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.1.0")
	a := newTestApp(f)
	a.applyRelease(f.release)
	f.failSettings = errors.New("refused")
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.checkForUpdatesManual()
	a.setBetaUpdates(true)
	a.checkForUpdatesManual()
	if len(work) != 2 {
		t.Fatalf("tasks = %d, want the check and the save", len(work))
	}
	work[1]() // the save fails while the check still runs
	work[0]()
	if st := &a.updates.state; st.manualQueued || st.manualActive || !st.upToDate {
		t.Fatalf("queued=%v active=%v upToDate=%v", st.manualQueued, st.manualActive, st.upToDate)
	}
}

// The words belong to the footer that said them: neither a visit to another page nor the
// update button taking its place brings them back.
func TestUpToDateIsNotSaidAgain(t *testing.T) {
	for _, instant := range []bool{true, false} {
		a := newTestApp(ukServers())
		a.version = "0.1.0"
		a.motion.instant = instant
		tt := tester(a)
		say := func() {
			a.updates.state.upToDate = true
			a.refreshUI()
			tt.Frame()
			if !tt.HasText("Masir is up to date") {
				t.Fatalf("instant=%v: texts = %q", instant, tt.Texts())
			}
		}
		gone := func(after string) {
			a.refreshUI()
			tt.Frame()
			tt.Advance(time.Second)
			if tt.HasText("Masir is up to date") || !tt.HasText("Masir v0.1.0") {
				t.Fatalf("instant=%v, after %s: texts = %q", instant, after, tt.Texts())
			}
		}
		say()
		a.openPage(settingsPath)
		a.refreshUI()
		tt.Frame()
		tt.Advance(time.Minute)
		a.goBack()
		gone("Settings")

		say()
		a.updates.state.phase = updateAvailable
		a.refreshUI()
		tt.Frame()
		tt.Advance(time.Minute)
		a.updates.state.phase = updateIdle
		gone("the update button")
	}
}

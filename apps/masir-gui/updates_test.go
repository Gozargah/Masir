package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func releaseInfo(current, latest string) *pb.ReleaseInfo {
	return &pb.ReleaseInfo{
		CurrentVersion: current,
		LatestVersion:  latest,
		Available:      latest != current,
		CheckedAtMs:    time.Now().UnixMilli(),
	}
}

func TestUpdateButtonAppearsForANewerRelease(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	tt := tester(a)
	if !tt.HasText("New Update") {
		t.Fatalf("no update button: %q", tt.Texts())
	}
	if !tt.HasText("Ignore this update") {
		t.Fatal("the ignore action is missing")
	}
}

func TestIgnoringAnUpdateHidesTheButton(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	tt := tester(a)
	if err := tt.Click("Ignore this update"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("Masir v0.1.0") || tt.HasText("New Update") {
		t.Fatalf("after ignoring: %q", tt.Texts())
	}
	if !f.called("ignore v0.2.0") {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestUpdatePercentAndLabels(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	a.updates.state.parts = 1
	a.refreshUI()
	a.updates.state.phase = updateDownloading
	a.refreshUI()
	a.updates.state.job = &pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesDone: 42, BytesTotal: 100}
	a.refreshUI()
	if got := a.updatePercent(); got != 42 {
		t.Fatalf("percent = %d", got)
	}
	// One download (a bundled daemon, or an app that is current): no part marker.
	if got := a.updateLabel(); got != "Downloading 42%" {
		t.Fatalf("label = %q", got)
	}
	a.updates.state.phase = updatePaused
	a.refreshUI()
	if got := a.updateLabel(); got != "Paused · 42%" {
		t.Fatalf("paused label = %q", got)
	}
}

// An update with a service installed downloads twice: the daemon and command line, then
// the app. The label says which part, since the footer is too narrow for the names.
func TestTwoPartUpdateLabels(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	a.updates.state.parts = 2
	a.refreshUI()
	a.updates.state.phase = updateDownloading
	a.refreshUI()
	a.updates.state.job = &pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesDone: 42, BytesTotal: 100}
	a.refreshUI()
	if got := a.updateLabel(); got != "Part 1/2 · 42%" {
		t.Fatalf("part 1 label = %q", got)
	}
	if got := a.updateTooltip(); got != "Part 1 of 2: the daemon and the masir command" {
		t.Fatalf("part 1 tooltip = %q", got)
	}
	a.updates.state.phase = updatePaused
	a.refreshUI()
	if got := a.updateLabel(); got != "Paused 1/2 · 42%" {
		t.Fatalf("part 1 paused = %q", got)
	}
	// The app's share is its own progress, reported by the app updater.
	a.updates.state.phase = updateAppDownloading
	a.refreshUI()
	a.updates.state.progress, a.updates.state.total = 74, 100
	a.refreshUI()
	a.updates.state.job = nil
	a.refreshUI()
	if got := a.updateLabel(); got != "Part 2/2 · 74%" {
		t.Fatalf("part 2 label = %q", got)
	}
	if got := a.updateTooltip(); got != "Part 2 of 2: the Masir app" {
		t.Fatalf("part 2 tooltip = %q", got)
	}
	a.updates.state.phase = updateAppPaused
	a.refreshUI()
	if got := a.updateLabel(); got != "Paused 2/2 · 74%" {
		t.Fatalf("part 2 paused = %q", got)
	}
	// The other phases name themselves; only the downloads are numbered.
	for phase, want := range map[updatePhase]string{
		updateAvailable:     "New Update",
		updateVerifying:     "Verifying...",
		updateInstalling:    "Installing...",
		updateRestarting:    "Restarting...",
		updateAppInstalling: "Installing...",
	} {
		a.updates.state.phase = phase
		a.refreshUI()
		if got := a.updateLabel(); got != want {
			t.Errorf("phase %v label = %q, want %q", phase, got, want)
		}
		if tip := a.updateTooltip(); tip != "" {
			t.Errorf("phase %v has tooltip %q", phase, tip)
		}
	}
}

// The number of downloads decides the label: a daemon running from the app bundle is
// updated by the app alone, and an app that is current leaves only the daemon.
func TestTheUpdateCountsItsDownloads(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.refreshUI()
	if got := a.updatePartCount(); got != 2 {
		t.Fatalf("service daemon and app: %d parts", got)
	}
	a.updates.state.app = nil
	a.refreshUI()
	if got := a.updatePartCount(); got != 1 {
		t.Fatalf("daemon only: %d parts", got)
	}
	// A bundled daemon belongs to the app updater.
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.refreshUI()
	a.binary = "/Applications/Masir.app/Contents/MacOS/Masir"
	a.refreshUI()
	if got := a.updatePartCount(); got != 1 {
		t.Fatalf("bundled daemon: %d parts", got)
	}
}

func TestDaemonUpdatePauseResumeAndStop(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	f.updateJob = &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_PAUSED, BytesDone: 30, BytesTotal: 100}
	a := newTestApp(f)
	a.updates.state.phase = updateDownloading
	a.refreshUI()
	a.updates.state.job = &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesDone: 30, BytesTotal: 100}
	a.refreshUI()

	a.pauseUpdate()
	if a.updates.state.phase != updatePaused || !f.called("pause update") {
		t.Fatalf("phase=%v calls=%v", a.updates.state.phase, f.calls)
	}
	f.updateJob = &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesDone: 30, BytesTotal: 100}
	a.updates.state.watchCancel = func() {}
	a.refreshUI() // the watch from the start of the job is still open
	a.resumeUpdate()
	if a.updates.state.phase != updateDownloading || !f.called("resume update") {
		t.Fatalf("phase=%v calls=%v", a.updates.state.phase, f.calls)
	}
	f.updateJob = &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_STOPPED}
	a.cancelUpdate()
	if a.updates.state.phase != updateAvailable || !f.called("stop update") {
		t.Fatalf("phase=%v calls=%v", a.updates.state.phase, f.calls)
	}
}

func TestDaemonUpdateThenAppUpdateRelaunches(t *testing.T) {
	f := ukServers()
	f.status.Version = "0.2.0" // the RESTARTING job's daemon has come back
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	f.updateJob = &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_RESTARTING, Version: "v0.2.0"}
	f.updateStream = &fakeUpdateStream{jobs: []*pb.UpdateJob{f.updateJob}}
	a.updates.state.rel = releaseInfo("0.1.0", "v0.2.0")
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	app := &mygo.Update{Version: "0.2.0"}
	a.updates.state.app = app
	a.refreshUI()
	installed, relaunched := false, false
	oldInstall, oldRelaunch := installAppUpdate, relaunchApp
	installAppUpdate = func(_ context.Context, u *mygo.Update, progress func(int64, int64)) error {
		if u != app {
			t.Fatalf("installed %v, want the checked app update", u.Version)
		}
		installed = true
		progress(50, 100)
		return nil
	}
	relaunchApp = func() {
		if !a.updates.state.relaunching {
			t.Error("the app relaunched without being marked as an update relaunch")
		}
		relaunched = true
	}
	t.Cleanup(func() { installAppUpdate, relaunchApp = oldInstall, oldRelaunch })

	a.startUpdate()
	if !f.called("start update") || !f.called("watch update") {
		t.Fatalf("calls = %v", f.calls)
	}
	if !installed || !relaunched {
		t.Fatalf("installed=%v relaunched=%v", installed, relaunched)
	}
	if a.updates.state.phase != updateIdle {
		t.Fatalf("phase = %v", a.updates.state.phase)
	}
}

func TestAppUpdatePauseAndResume(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.1.0") // the daemon is current; only the app is newer
	a := newTestApp(f)
	app := &mygo.Update{Version: "0.2.0"}
	a.updates.state.app = app
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	installs := 0
	oldInstall := installAppUpdate
	installAppUpdate = func(context.Context, *mygo.Update, func(int64, int64)) error {
		installs++
		return context.Canceled
	}
	oldRelaunch := relaunchApp
	relaunchApp = func() { t.Fatal("a cancelled app download relaunched") }
	t.Cleanup(func() { installAppUpdate, relaunchApp = oldInstall, oldRelaunch })

	a.startAppUpdate()
	// The inline async install returned context.Canceled, but it was not paused: a real
	// error becomes the failed state.
	if a.updates.state.phase != updateFailed {
		t.Fatalf("phase = %v", a.updates.state.phase)
	}
	a.updates.state.phase = updateAppDownloading
	a.refreshUI()
	a.updates.state.progress, a.updates.state.total = 40, 100
	a.refreshUI()
	a.updates.state.appPaused = false
	a.refreshUI()
	cancelled := false
	a.updates.state.appCancel = func() { cancelled = true }
	a.refreshUI()
	a.pauseUpdate()
	if !cancelled || a.updates.state.phase != updateAppPaused {
		t.Fatalf("paused: cancelled=%v phase=%v", cancelled, a.updates.state.phase)
	}
	a.resumeUpdate()
	if installs < 2 {
		t.Fatalf("resume did not start the installer again: %d", installs)
	}
}

func TestCheckUsesTheDaemonsOneDayCache(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	if !f.called("check update") {
		t.Fatal("the first status did not check")
	}
	calls := len(f.calls)
	a.applyStatus(f.status)
	if len(f.calls) != calls {
		t.Fatalf("a cached release checked again: %v", f.calls)
	}
}

func TestDaemonStartForgetsAnIgnoredPrompt(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	a.updates.state.rel = &pb.ReleaseInfo{CurrentVersion: "0.1.0", LatestVersion: "v0.2.0", Available: true, IgnoredVersion: "v0.2.0", CheckedAtMs: time.Now().UnixMilli()}
	a.refreshUI()
	a.updates.state.phase = updateIdle
	a.refreshUI()
	a.updates.state.lastStart = 123
	a.refreshUI()
	a.updates.state.lastAttempt = time.Now()
	a.refreshUI()
	calls := len(f.calls)

	a.applyStatus(&pb.Status{
		Version: "0.1.0", StartedAtMs: 456, Revision: f.status.Revision,
		Settings: f.status.Settings,
	})
	if len(f.calls) == calls {
		t.Fatal("a new daemon did not trigger a fresh release check")
	}
	if a.updates.state.phase != updateAvailable || a.ignored("v0.2.0") {
		t.Fatalf("after the daemon restarted: phase=%v ignored=%q", a.updates.state.phase, a.updates.state.rel.GetIgnoredVersion())
	}
}

// A version gap must force a fresh daemon check: the daemon's one-day cache can still
// claim the old version is current. When the app is already past the daemon, finish the
// app-only update by updating the service too.
func TestAVersionGapCatchesTheDaemonUp(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	f.status.Version = "0.4.0"
	f.release = releaseInfo("0.4.0", "v0.4.1")
	a.version = "0.4.1"
	a.refreshUI()
	calls := len(f.calls)
	a.applyStatus(f.status)
	if !f.called("check update force") {
		t.Fatalf("the cached release was used instead of a forced check: %v", f.calls)
	}
	if f.called("start update") {
		t.Fatalf("a version gap updated the daemon without a click: %v", f.calls)
	}
	if len(f.calls) == calls {
		t.Fatal("a version gap did not ask for a fresh release")
	}
	// The same gap is not asked for again on every status.
	calls = len(f.calls)
	a.applyStatus(f.status)
	if len(f.calls) != calls {
		t.Fatalf("the same gap checked again: %v", f.calls)
	}
}

func TestAWatchedRestartWaitsForTheNewVersion(t *testing.T) {
	f := ukServers()
	f.status.Version = "0.4.3"
	a := newTestApp(f)
	a.updates.state.phase = updateRestarting
	a.refreshUI()
	a.updates.state.job = &pb.UpdateJob{
		Target:  pb.UpdateTarget_UPDATE_TARGET_MASIR,
		State:   pb.UpdateState_UPDATE_STATE_RESTARTING,
		Version: "v0.4.3",
	}
	a.refreshUI()

	a.daemonWatchEnded()
	if a.updates.state.phase != updateIdle {
		t.Fatalf("phase=%v", a.updates.state.phase)
	}
}

func TestADaemonUpdateWithoutAnAppUpdateFinishes(t *testing.T) {
	f := ukServers()
	f.status.Version = "0.2.0"
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	f.updateJob = &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_RESTARTING, Version: "v0.2.0"}
	f.updateStream = &fakeUpdateStream{jobs: []*pb.UpdateJob{f.updateJob}}
	a.updates.state.rel = releaseInfo("0.1.0", "v0.2.0")
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()

	a.startUpdate()
	if !f.called("start update") {
		t.Fatalf("a daemon update did not start: %v", f.calls)
	}
	if a.updates.state.phase != updateIdle {
		t.Fatalf("phase=%v", a.updates.state.phase)
	}
}

// A daemon that runs from the app bundle is replaced by the app update, never by the
// daemon's own updater.
func TestABundledDaemonIsUpdatedByTheAppOnly(t *testing.T) {
	f := ukServers()
	f.status.Bundled = true
	f.restartVersion = "0.2.0"
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	if a.daemonUpdateAvailable() {
		t.Fatal("the bundled daemon offered a daemon update")
	}
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	installed, relaunched := false, false
	oldInstall, oldRelaunch := installAppUpdate, relaunchApp
	installAppUpdate = func(context.Context, *mygo.Update, func(int64, int64)) error { installed = true; return nil }
	relaunchApp = func() {
		if !a.updates.state.relaunching {
			t.Error("the app relaunched without being marked as an update relaunch")
		}
		relaunched = true
	}
	t.Cleanup(func() { installAppUpdate, relaunchApp = oldInstall, oldRelaunch })

	a.startUpdate()
	if f.called("start update") {
		t.Fatalf("the bundled daemon started a daemon update: %v", f.calls)
	}
	if !f.called("restart") {
		t.Fatalf("the daemon was not restarted into the new bundle: %v", f.calls)
	}
	if !installed || !relaunched {
		t.Fatalf("installed=%v relaunched=%v", installed, relaunched)
	}
}

// A daemon that comes back without the tunnel is a failed update, not a success.
func TestADaemonWithoutTheTunnelIsAFailedUpdate(t *testing.T) {
	f := ukServers()
	f.status.TunRunning = false
	f.status.Version = "0.2.0"
	f.restartVersion = "0.2.0"
	a := newTestApp(f)
	a.updates.state.tunWasOn = true
	a.refreshUI()
	old := daemonWaitTimeout
	daemonWaitTimeout = 60 * time.Millisecond
	t.Cleanup(func() { daemonWaitTimeout = old })

	a.restartDaemon("0.2.0")
	if a.updates.state.phase != updateFailed {
		t.Fatalf("phase=%v err=%q", a.updates.state.phase, a.updates.state.err)
	}
	if !strings.Contains(a.updates.state.err, "tunnel") {
		t.Fatalf("err = %q", a.updates.state.err)
	}
}

// An older daemon doesn't report that it is bundled; the path still protects it.
func TestABundledDaemonPathIsNotOfferedADaemonUpdate(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	a.status.Bundled = false
	a.refreshUI() // a daemon built before the field existed
	a.binary = "/Applications/Masir.app/Contents/Resources/bin/masir"
	a.refreshUI()
	if a.daemonUpdateAvailable() {
		t.Fatal("a daemon inside the app bundle was offered a daemon update")
	}
	if !a.appUpdateCoversDaemon() {
		t.Fatal("the app update should carry a bundled daemon")
	}
}

// waitCalls waits for n calls like s: checks run off the main thread.
func waitCalls(t *testing.T, f *fakeDaemon, s string, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.count(s) >= n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("wanted %d %q calls, have %d", n, s, f.count(s))
}

// Opening the panel is the moment a new release can be seen, so it asks for an answer
// newer than ten minutes, and never more often than that.
func TestOpeningThePanelAsksForAReleaseEveryTenMinutes(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.1.0")
	a := newTestApp(f)
	if got := f.ageAsked(); got != updateCheckEvery {
		t.Fatalf("the status check asked for %v, want the daily one", got)
	}
	// The release is a day old: the next open must ask again.
	a.updates.state.rel.CheckedAtMs = time.Now().Add(-11 * time.Minute).UnixMilli()
	a.refreshUI()
	a.checkForUpdateOnForeground()
	waitCalls(t, f, "check update", 2)
	if got := f.ageAsked(); got != updateForegroundEvery {
		t.Fatalf("an open asked for %v, want %v", got, updateForegroundEvery)
	}
	// The same open twice, and a second one a moment later: nothing new is asked.
	for _, age := range []time.Duration{0, 5 * time.Minute} {
		a.updates.state.lastForeground = time.Now().Add(-age)
		a.refreshUI()
		a.updates.state.rel.CheckedAtMs = time.Now().Add(-11 * time.Minute).UnixMilli()
		a.refreshUI()
		a.checkForUpdateOnForeground()
	}
	time.Sleep(50 * time.Millisecond)
	if n := f.count("check update"); n != 2 {
		t.Fatalf("opens inside ten minutes brought the checks to %d, want 2", n)
	}
}

// The app feed answers for one release: a UI checking every few minutes must not ask it
// again until that release changes, or six hours pass.
func TestTheAppFeedIsAskedOncePerRelease(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.1.0")
	enabled, check := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = enabled, check })
	appUpdatesEnabled = func() bool { return true }
	asked := 0
	var mu sync.Mutex
	checkAppUpdate = func(context.Context) (*mygo.Update, error) {
		mu.Lock()
		asked++
		mu.Unlock()
		return nil, nil
	}
	a := newTestApp(f)
	waitFeed := func(n int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			got := asked
			mu.Unlock()
			if got >= n {
				return
			}
			time.Sleep(time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("wanted %d app feed checks, have %d", n, asked)
	}
	waitFeed(1)
	// A release the feed has answered for: a new foreground check doesn't ask again.
	a.updates.state.rel.CheckedAtMs = time.Now().Add(-11 * time.Minute).UnixMilli()
	a.refreshUI()
	a.updates.state.lastForeground = time.Time{}
	a.refreshUI()
	a.checkForUpdateOnForeground()
	a.updates.state.lastForeground = time.Time{}
	a.refreshUI()
	a.checkForUpdateOnForeground()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if asked != 1 {
		mu.Unlock()
		t.Fatalf("the feed was asked %d times for one release", asked)
	}
	mu.Unlock()
	// Six hours on, it is asked again: the app may be released apart from the daemon.
	a.updates.state.appCheckedAt = time.Now().Add(-updateFeedEvery - time.Minute)
	a.refreshUI()
	a.updates.state.appAttempt = time.Time{}
	a.refreshUI()
	a.updates.state.lastForeground = time.Time{}
	a.refreshUI()
	a.checkForUpdateOnForeground()
	waitFeed(2)
}

// A daemon that isn't running can't be updated, but the app carries one: the app feed is
// still asked, so a broken daemon doesn't hide the app that fixes it.
func TestTheAppFeedIsAskedWithoutADaemon(t *testing.T) {
	f := ukServers()
	f.release, f.releaseErr = nil, errors.New("no daemon")
	enabled, check := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = enabled, check })
	appUpdatesEnabled = func() bool { return true }
	asked := 0
	var mu sync.Mutex
	checkAppUpdate = func(context.Context) (*mygo.Update, error) {
		mu.Lock()
		asked++
		mu.Unlock()
		return nil, nil
	}
	a := newTestApp(f)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := asked
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	mu.Lock()
	first := asked
	mu.Unlock()
	if first == 0 {
		t.Fatal("no release and no app feed check: a stopped daemon hides the app update")
	}
	// And not again on the next open, since the feed answered moments ago.
	a.updates.state.lastForeground = time.Time{}
	a.refreshUI()
	a.updates.state.lastAttempt = time.Time{}
	a.refreshUI()
	a.checkForUpdateOnForeground()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if asked > 1 {
		t.Fatalf("the feed was asked %d times inside six hours", asked)
	}
}

// A hidden prompt stays hidden while the release doesn't change, however often the GUI
// asks.
func TestAnIgnoredUpdateStaysHiddenAcrossChecks(t *testing.T) {
	f := ukServers()
	rel := releaseInfo("0.1.0", "v0.2.0")
	rel.IgnoredVersion = "v0.2.0"
	f.release = rel
	a := newTestApp(f)
	if a.updates.state.phase == updateAvailable {
		t.Fatal("an ignored update was offered")
	}
	a.updates.state.rel.CheckedAtMs = time.Now().Add(-11 * time.Minute).UnixMilli()
	a.refreshUI()
	a.checkForUpdateOnForeground()
	time.Sleep(20 * time.Millisecond)
	if !a.ignored("v0.2.0") || a.updates.state.phase == updateAvailable {
		t.Fatalf("a check brought an ignored update back: phase=%v", a.updates.state.phase)
	}
}

// An explicit check brings a dismissed update back, and dismissing it again hides it
// until the next explicit check.
func TestManualCheckRevealsDismissedUpdateUntilDismissedAgain(t *testing.T) {
	oldEnabled := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = oldEnabled })
	appUpdatesEnabled = func() bool { return false }
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)

	a.ignoreUpdate()
	if a.hasUpdate() || a.updates.state.phase != updateIdle || !a.ignored("v0.2.0") {
		t.Fatalf("after dismiss: hasUpdate=%v phase=%v ignored=%v", a.hasUpdate(), a.updates.state.phase, a.ignored("v0.2.0"))
	}
	a.updates.state.rel.CheckedAtMs = time.Now().Add(-11 * time.Minute).UnixMilli()
	a.refreshUI()
	a.checkForUpdateOnForeground()
	time.Sleep(20 * time.Millisecond)
	if a.hasUpdate() || a.updates.state.phase == updateAvailable {
		t.Fatalf("automatic check revealed dismissed update: phase=%v", a.updates.state.phase)
	}

	a.checkForUpdatesManual()
	if !a.hasUpdate() || a.updates.state.phase != updateAvailable || a.ignored("v0.2.0") {
		t.Fatalf("manual check did not reveal: hasUpdate=%v phase=%v ignored=%v", a.hasUpdate(), a.updates.state.phase, a.ignored("v0.2.0"))
	}

	a.ignoreUpdate()
	if a.hasUpdate() || a.updates.state.phase != updateIdle {
		t.Fatalf("second dismiss did not hide: hasUpdate=%v phase=%v", a.hasUpdate(), a.updates.state.phase)
	}
	a.checkForUpdatesManual()
	if !a.hasUpdate() || a.updates.state.phase != updateAvailable {
		t.Fatalf("later manual check did not reveal again: hasUpdate=%v phase=%v", a.hasUpdate(), a.updates.state.phase)
	}
}

// A dismissal made while a manual check is in flight wins over that older check.
func TestPendingManualCheckDoesNotRevealNewDismissal(t *testing.T) {
	oldEnabled := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = oldEnabled })
	appUpdatesEnabled = func() bool { return false }
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }

	a.checkForUpdatesManual()
	if len(work) != 1 {
		t.Fatalf("manual check work = %d, want 1", len(work))
	}
	a.ignoreUpdate()
	if len(work) != 2 {
		t.Fatalf("dismiss work = %d, want 2", len(work))
	}
	work[1]() // dismissal completes while the manual check is still pending
	if !a.ignored("v0.2.0") || a.hasUpdate() {
		t.Fatalf("dismissal did not take effect: ignored=%v hasUpdate=%v", a.ignored("v0.2.0"), a.hasUpdate())
	}
	work[0]() // older manual check now answers with the preserved dismissal
	if !a.ignored("v0.2.0") || a.hasUpdate() || a.updates.state.phase != updateIdle {
		t.Fatalf("older manual check undid dismissal: ignored=%v hasUpdate=%v phase=%v", a.ignored("v0.2.0"), a.hasUpdate(), a.updates.state.phase)
	}
}

func TestPendingManualCheckPreservesDismissalMadeDuringAppFeed(t *testing.T) {
	oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck })
	appUpdatesEnabled = func() bool { return true }
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)

	started := make(chan struct{})
	release := make(chan struct{})
	checkAppUpdate = func(context.Context) (*mygo.Update, error) {
		close(started)
		<-release
		return nil, nil
	}
	done := make(chan struct{})
	a.async = func(fn func()) {
		go func() {
			defer close(done)
			fn()
		}()
	}
	a.checkForUpdatesManual()
	a.async = func(fn func()) { fn() }
	<-started // the daemon answered before the dismissal, the app feed is pending

	a.ignoreUpdate()
	if !a.ignored("v0.2.0") || a.hasUpdate() {
		t.Fatalf("dismissal did not take effect: ignored=%v hasUpdate=%v", a.ignored("v0.2.0"), a.hasUpdate())
	}
	close(release)
	<-done
	if !a.ignored("v0.2.0") || a.hasUpdate() || a.updates.state.rel.GetIgnoredVersion() != "v0.2.0" || a.updates.state.phase != updateIdle {
		t.Fatalf("older manual check undid dismissal: ignored=%v hasUpdate=%v rel=%+v phase=%v", a.ignored("v0.2.0"), a.hasUpdate(), a.updates.state.rel, a.updates.state.phase)
	}
}

func TestPendingManualCheckDoesNotAutoRetryAfterNewerDismissal(t *testing.T) {
	oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck })
	appUpdatesEnabled = func() bool { return true }
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)

	started := make(chan struct{})
	release := make(chan struct{})
	checkAppUpdate = func(context.Context) (*mygo.Update, error) {
		close(started)
		<-release
		return nil, nil
	}
	done := make(chan struct{})
	a.async = func(fn func()) {
		go func() {
			defer close(done)
			fn()
		}()
	}
	a.checkForUpdatesManual()
	a.async = func(fn func()) { fn() }
	<-started

	v2 := releaseInfo("0.1.0", "v0.3.0")
	a.applyRelease(v2)
	f.release = v2
	a.ignoreUpdate()
	if !a.ignored("v0.3.0") || a.hasUpdate() {
		t.Fatalf("dismissal did not take effect: ignored=%v hasUpdate=%v", a.ignored("v0.3.0"), a.hasUpdate())
	}
	checks := f.count("check update force")
	close(release)
	<-done
	if got := f.count("check update force"); got != checks {
		t.Fatalf("stale manual check retried after dismissal: %d -> %d", checks, got)
	}
	if !a.ignored("v0.3.0") || a.hasUpdate() || a.updates.state.phase != updateIdle {
		t.Fatalf("auto-retry undid newer dismissal: ignored=%v hasUpdate=%v phase=%v", a.ignored("v0.3.0"), a.hasUpdate(), a.updates.state.phase)
	}
}

func TestManualCheckOffersAvailableUpdateWhenAppFeedFails(t *testing.T) {
	oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck })
	appUpdatesEnabled = func() bool { return true }
	f := ukServers()
	rel := releaseInfo("0.1.0", "v0.2.0")
	rel.IgnoredVersion = "v0.2.0"
	f.release = rel
	a := newTestApp(f)
	checkAppUpdate = func(context.Context) (*mygo.Update, error) { return nil, errors.New("feed unavailable") }

	a.checkForUpdatesManual()
	if !a.hasUpdate() || a.ignored("v0.2.0") || a.updates.state.phase != updateAvailable {
		t.Fatalf("available daemon update stayed hidden on app feed error: hasUpdate=%v ignored=%v phase=%v", a.hasUpdate(), a.ignored("v0.2.0"), a.updates.state.phase)
	}
	if len(a.notices) == 0 || !strings.Contains(a.notices[len(a.notices)-1], "Couldn't check for updates") {
		t.Fatalf("app feed error was not reported: %v", a.notices)
	}
}

// The control is 42 tw wide and the footer has no room to grow it, so a numbered label
// must stay within what it already draws: "Paused 1/2 · 100%" is the longest label the
// shipped control holds, at 100% of a download. The numbers are narrow, the words are
// not, which is why the part is "1/2" and not "part 1 of 2".
func TestThePartLabelsFitTheUpdateControl(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	a.updates.state.parts = 2
	a.refreshUI()
	a.updates.state.job = &pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesDone: 100, BytesTotal: 100}
	a.refreshUI()
	room := utf8.RuneCountInString("Paused 1/2 · 100%")
	for phase, part := range map[updatePhase]int{
		updateDownloading: 1, updatePaused: 1, updateAppDownloading: 2, updateAppPaused: 2,
	} {
		a.updates.state.phase = phase
		a.refreshUI()
		a.updates.state.progress, a.updates.state.total = 100, 100
		a.refreshUI()
		got := a.updateLabel()
		if n := utf8.RuneCountInString(got); n > room {
			t.Errorf("phase %v label %q is %d characters, more than %q (%d)", phase, got, n, "Paused 1/2 · 100%", room)
		}
		if part == 2 && !strings.Contains(got, "2/2") && strings.Contains(got, "/") {
			t.Errorf("phase %v label %q names the wrong part", phase, got)
		}
	}
}

func TestPasswordAndFinishLabelsFitTheUpdateControl(t *testing.T) {
	a := newTestApp(ukServers())
	a.updates.state.phase = updateAuthorizing
	a.refreshUI()
	for _, got := range []string{a.updateLabel(), "Finish Update"} {
		if n := utf8.RuneCountInString(got); n > 17 {
			t.Errorf("label %q is %d characters", got, n)
		}
	}
}

func TestSharedDesktopUpdateUsesOneDownloadAndImportsBeforeCommit(t *testing.T) {
	f := ukServers()
	f.status.Privileged = true
	f.status.Version = "0.2.0"
	a := newTestApp(f)
	a.updates.state.rel = releaseInfo("0.1.0", "v0.2.0")
	a.refreshUI()
	a.updates.state.rel.DesktopImportSupported = true
	a.refreshUI()
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	oldEnabled, oldInstall, oldImport, oldRelaunch := preparedUpdatesEnabled, installPreparedAppUpdate, importSharedComponents, relaunchApp
	defer func() {
		preparedUpdatesEnabled, installPreparedAppUpdate, importSharedComponents, relaunchApp = oldEnabled, oldInstall, oldImport, oldRelaunch
	}()
	preparedUpdatesEnabled = func() bool { return true }
	imported, committed, relaunched := false, false, false
	installPreparedAppUpdate = func(_ context.Context, _ *mygo.Update, _ func(int64, int64), prepare func(string) error) error {
		if err := prepare("verified staged app"); err != nil {
			return err
		}
		if !imported {
			t.Error("committed app before service import")
		}
		committed = true
		return nil
	}
	importSharedComponents = func(_ context.Context, _ pb.DaemonServiceClient, dir, version string) error {
		if dir != "verified staged app" || version != "0.2.0" {
			t.Errorf("unexpected import %s %s", dir, version)
		}
		imported = true
		return nil
	}
	relaunchApp = func() { relaunched = true }
	if a.updatePartCount() != 1 {
		t.Fatal("shared update still has two downloads")
	}
	a.startUpdate()
	if !imported || !committed || !relaunched {
		t.Fatalf("imported=%v committed=%v relaunched=%v", imported, committed, relaunched)
	}
	if f.called("start update") {
		t.Fatal("downloaded a separate CLI archive")
	}
}

func TestSharedDesktopUpdateRequiresCapabilityOrServiceAndMatchingRelease(t *testing.T) {
	f := ukServers()
	f.status.Privileged = true
	a := newTestApp(f)
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.refreshUI()
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.refreshUI()
	old := preparedUpdatesEnabled
	defer func() { preparedUpdatesEnabled = old }()
	preparedUpdatesEnabled = func() bool { return true }
	if a.canShareDesktopUpdate() {
		t.Fatal("old daemon accepted shared update")
	}
	a.updates.state.rel.DesktopImportSupported = true
	a.refreshUI()
	if !a.canShareDesktopUpdate() {
		t.Fatal("matching release cannot share")
	}
	a.updates.state.app.Version = "0.3.0"
	a.refreshUI()
	if a.canShareDesktopUpdate() {
		t.Fatal("shared different releases")
	}
}

func TestSharedDesktopImportFailureStopsAppCommit(t *testing.T) {
	f := ukServers()
	f.status.Privileged = true
	a := newTestApp(f)
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.refreshUI()
	a.updates.state.rel.DesktopImportSupported = true
	a.refreshUI()
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	oldEnabled, oldInstall, oldImport, oldRelaunch := preparedUpdatesEnabled, installPreparedAppUpdate, importSharedComponents, relaunchApp
	defer func() {
		preparedUpdatesEnabled, installPreparedAppUpdate, importSharedComponents, relaunchApp = oldEnabled, oldInstall, oldImport, oldRelaunch
	}()
	preparedUpdatesEnabled = func() bool { return true }
	committed := false
	installPreparedAppUpdate = func(_ context.Context, _ *mygo.Update, _ func(int64, int64), prepare func(string) error) error {
		if err := prepare("staged"); err != nil {
			return err
		}
		committed = true
		return nil
	}
	importSharedComponents = func(context.Context, pb.DaemonServiceClient, string, string) error {
		return errors.New("signature refused")
	}
	relaunchApp = func() { t.Error("relaunched after refused import") }
	a.startUpdate()
	if committed || a.updates.state.phase != updateFailed || !strings.Contains(a.updates.state.err, "couldn't verify") {
		t.Fatalf("committed=%v phase=%v err=%s", committed, a.updates.state.phase, a.updates.state.err)
	}
	if f.called("start update") {
		t.Fatal("silently fell back to another installer")
	}
}

func TestSingleDesktopDownloadUsesUnnumberedLabels(t *testing.T) {
	a := newTestApp(ukServers())
	a.updates.state.parts = 1
	a.refreshUI()
	a.updates.state.progress = 42
	a.refreshUI()
	a.updates.state.total = 100
	a.refreshUI()
	a.updates.state.phase = updateAppDownloading
	a.refreshUI()
	if got := a.updateLabel(); got != "Downloading 42%" {
		t.Fatalf("label=%s", got)
	}
	a.updates.state.phase = updateAppPaused
	a.refreshUI()
	if got := a.updateLabel(); got != "Paused · 42%" {
		t.Fatalf("label=%s", got)
	}
}

func TestPreparedDesktopUpdateWaitsForInstall(t *testing.T) {
	for _, confirm := range []bool{false, true} {
		a := newTestApp(ukServers())
		a.updates.state.app = &mygo.Update{Version: "0.2.0"}
		a.refreshUI()
		posts := make(chan func(), 4)
		a.post = func(fn func()) { posts <- fn }
		a.refreshUI()
		a.async = func(fn func()) { go fn() }
		a.refreshUI()

		oldConfirm, oldInstall, oldRelaunch := confirmPreparedUpdates, installPreparedAppUpdate, relaunchApp
		confirmPreparedUpdates = func() bool { return true }
		committed := make(chan struct{})
		installPreparedAppUpdate = func(_ context.Context, _ *mygo.Update, progress func(int64, int64), prepare func(string) error) error {
			progress(100, 100)
			if err := prepare("verified app"); err != nil {
				return err
			}
			close(committed)
			return nil
		}
		relaunched := false
		relaunchApp = func() { relaunched = true }

		a.startAppUpdate()
		(<-posts)() // download progress
		(<-posts)() // verified payload
		a.applyJob(&pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_INSTALLING})
		a.daemonWatchEnded()
		if label := a.updateLabel(); label != "Install Update" {
			t.Errorf("ready label %q", label)
		}
		select {
		case <-committed:
			t.Error("the installer committed before confirmation")
		default:
		}

		if confirm {
			a.confirmInstall()
		} else {
			a.cancelUpdate()
			a.applyJob(&pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_DOWNLOADING})
		}
		(<-posts)() // installer result
		if !confirm && a.updates.state.phase != updateDownloading {
			t.Errorf("late app result displaced the daemon download")
		}
		confirmPreparedUpdates, installPreparedAppUpdate, relaunchApp = oldConfirm, oldInstall, oldRelaunch

		if relaunched != confirm {
			t.Errorf("confirmed %v, relaunched %v", confirm, relaunched)
		}
		select {
		case <-committed:
			if !confirm {
				t.Error("the installer committed after cancellation")
			}
		default:
			if confirm {
				t.Error("the installer did not commit")
			}
		}
	}
}

func TestUpdateWaitsForDesktopFeedBeforeStartingDaemon(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	defer func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck }()
	appUpdatesEnabled = func() bool { return true }
	checked := false
	checkAppUpdate = func(context.Context) (*mygo.Update, error) {
		checked = true
		return nil, errors.New("feed unavailable")
	}
	a.startUpdate()
	if f.called("start update") {
		t.Fatal("installed daemon before the desktop feed answered")
	}
	if !checked || a.updates.state.phase != updateFailed {
		t.Fatalf("checked=%v phase=%v; failed feed must keep the update retryable", checked, a.updates.state.phase)
	}
}

func TestOlderServiceCanPrepareDesktopComponentsBeforeInstalling(t *testing.T) {
	f := ukServers()
	f.status.Privileged = true
	f.status.ServiceInstalled = true
	a := newTestApp(f)
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.refreshUI()
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.refreshUI()
	old := preparedUpdatesEnabled
	defer func() { preparedUpdatesEnabled = old }()
	preparedUpdatesEnabled = func() bool { return true }
	if !a.canShareDesktopUpdate() {
		t.Fatal("older service uses immediate daemon install instead of the prepared desktop payload")
	}
}

func TestUpdateClickJoinsPendingDesktopCheck(t *testing.T) {
	a := newTestApp(ukServers())
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	defer func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck }()
	appUpdatesEnabled = func() bool { return true }
	queued := []func(){}
	a.async = func(fn func()) { queued = append(queued, fn) }
	a.refreshUI()
	checks := 0
	checkAppUpdate = func(context.Context) (*mygo.Update, error) {
		checks++
		return nil, errors.New("feed unavailable")
	}
	a.checkAppRelease()
	a.startUpdate()
	if len(queued) != 1 || !a.updates.state.wantUpdate || a.updates.state.phase != updateStarting {
		t.Fatalf("queued=%d state=%+v", len(queued), a.updates.state)
	}
	queued[0]()
	if checks != 1 || a.updates.state.phase != updateFailed || a.updates.state.wantUpdate {
		t.Fatalf("checks=%d phase=%v pending=%v", checks, a.updates.state.phase, a.updates.state.wantUpdate)
	}
}

func TestLegacyDesktopUpdateWaitsForInstallBeforeChangingEitherCopy(t *testing.T) {
	f := ukServers()
	f.status.Privileged = true
	f.status.ServiceInstalled = true
	f.status.Version = "0.2.0"
	f.status.TunRunning = true
	a := newTestApp(f)
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "Masir.app"), 0700); err != nil {
		t.Fatal(err)
	}
	components, err := desktopComponents(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeTestComponentDescriptor(t, components, "0.2.0")
	oldEnabled, oldConfirm, oldInstall := preparedUpdatesEnabled, confirmPreparedUpdates, installPreparedAppUpdate
	oldLegacy, oldRelaunch := installBundledDaemon, relaunchApp
	oldReconcile := reconcileUpdatedService
	oldAppEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	defer func() {
		preparedUpdatesEnabled, confirmPreparedUpdates, installPreparedAppUpdate = oldEnabled, oldConfirm, oldInstall
		installBundledDaemon, relaunchApp = oldLegacy, oldRelaunch
		reconcileUpdatedService = oldReconcile
		appUpdatesEnabled, checkAppUpdate = oldAppEnabled, oldCheck
	}()
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) {
		return &mygo.Update{Version: "0.2.0"}, nil
	}
	preparedUpdatesEnabled = func() bool { return true }
	reconcileUpdatedService = func() error { return nil }
	confirmPreparedUpdates = func() bool { return true }
	posts := make(chan func(), 8)
	a.post = func(fn func()) { posts <- fn }
	a.refreshUI()
	a.async = func(fn func()) { go fn() }
	a.refreshUI()
	imported, committed, relaunched := false, false, false
	installPreparedAppUpdate = func(ctx context.Context, _ *mygo.Update, progress func(int64, int64), prepare func(string) error) error {
		progress(100, 100)
		if err := prepare(dir); err != nil {
			return err
		}
		if !imported {
			t.Error("app committed before daemon and CLI import")
		}
		committed = true
		return nil
	}
	installBundledDaemon = func(got string, authorized func()) error {
		if got != components {
			t.Errorf("components=%s want %s", got, components)
		}
		imported = true
		authorized()
		return nil
	}
	relaunchApp = func() { relaunched = true }
	next := func() {
		t.Helper()
		select {
		case fn := <-posts:
			fn()
		case <-time.After(5 * time.Second):
			t.Fatal("update did not advance")
		}
	}
	a.startUpdate()
	next() // desktop feed answered after the update click
	next() // download complete
	next() // prepared and waiting for confirmation
	a.applyJob(&pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_DONE})
	a.daemonWatchEnded()
	if a.updates.state.phase != updateReady || imported || committed || relaunched || f.called("start update") {
		t.Fatalf("phase=%v imported=%v committed=%v relaunched=%v calls=%v", a.updates.state.phase, imported, committed, relaunched, f.calls)
	}
	// Masir turned off while the update waited: the install must not wait for the tunnel.
	f.status = proto.Clone(f.status).(*pb.Status)
	f.status.TunRunning = false
	a.applyStatus(f.status)
	a.confirmInstall()
	next() // requesting helper authorization
	next() // helper authorized
	next() // committed; starts fresh daemon verification
	next() // daemon verified and app relaunched
	if !imported || !committed || !relaunched {
		t.Fatalf("imported=%v committed=%v relaunched=%v", imported, committed, relaunched)
	}
}

func TestLegacyUpdateAlwaysVerifiesDaemonBeforeRelaunch(t *testing.T) {
	for _, sample := range []string{"matching cache", "unreachable", "missing status"} {
		t.Run(sample, func(t *testing.T) {
			f := ukServers()
			f.status.Privileged, f.status.ServiceInstalled = true, true
			f.status.Version = "0.1.0"
			a := newTestApp(f)
			a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
			a.refreshUI()
			a.updates.state.app = &mygo.Update{Version: "0.2.0"}
			a.refreshUI()
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "Masir.app"), 0700); err != nil {
				t.Fatal(err)
			}
			components, err := desktopComponents(dir)
			if err != nil {
				t.Fatal(err)
			}
			writeTestComponentDescriptor(t, components, "0.2.0")
			oldEnabled, oldConfirm, oldInstall := preparedUpdatesEnabled, confirmPreparedUpdates, installPreparedAppUpdate
			oldLegacy, oldRelaunch, oldTimeout := installBundledDaemon, relaunchApp, daemonWaitTimeout
			defer func() {
				preparedUpdatesEnabled, confirmPreparedUpdates, installPreparedAppUpdate = oldEnabled, oldConfirm, oldInstall
				installBundledDaemon, relaunchApp, daemonWaitTimeout = oldLegacy, oldRelaunch, oldTimeout
			}()
			preparedUpdatesEnabled = func() bool { return true }
			confirmPreparedUpdates = func() bool { return false }
			daemonWaitTimeout = time.Millisecond
			installBundledDaemon = func(string, func()) error { return nil }
			installPreparedAppUpdate = func(_ context.Context, _ *mygo.Update, _ func(int64, int64), prepare func(string) error) error {
				if err := prepare(dir); err != nil {
					return err
				}
				switch sample {
				case "matching cache":
					a.status = &pb.Status{Version: "0.2.0"}
				case "unreachable":
					a.reachable = false
				case "missing status":
					a.status = nil
				}
				return nil
			}
			relaunchApp = func() { t.Error("relaunched without confirming the new daemon") }
			a.startAppUpdate()
			if a.updates.state.phase != updateFailed || !strings.Contains(a.updates.state.err, "last reported") || f.called("restart") {
				t.Fatalf("phase=%v err=%s calls=%v", a.updates.state.phase, a.updates.state.err, f.calls)
			}
		})
	}
}

func TestAppUpdatePreservesPreInstallTunnelRequirement(t *testing.T) {
	for _, bundled := range []bool{false, true} {
		t.Run(fmt.Sprint("bundled=", bundled), func(t *testing.T) {
			f := ukServers()
			f.status.Version = "0.2.0"
			f.status.TunRunning = false
			a := newTestApp(f)
			a.status = &pb.Status{Version: "0.1.0", TunRunning: true, Privileged: true, Bundled: bundled}
			a.refreshUI()
			a.reachable = true
			a.refreshUI()
			a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
			a.refreshUI()
			a.updates.state.rel.DesktopImportSupported = true
			a.refreshUI()
			a.updates.state.app = &mygo.Update{Version: "0.2.0"}
			a.refreshUI()
			oldEnabled, oldConfirm, oldPrepared := preparedUpdatesEnabled, confirmPreparedUpdates, installPreparedAppUpdate
			oldInstall, oldImport, oldRelaunch, oldTimeout := installAppUpdate, importSharedComponents, relaunchApp, daemonWaitTimeout
			defer func() {
				preparedUpdatesEnabled, confirmPreparedUpdates, installPreparedAppUpdate = oldEnabled, oldConfirm, oldPrepared
				installAppUpdate, importSharedComponents, relaunchApp, daemonWaitTimeout = oldInstall, oldImport, oldRelaunch, oldTimeout
			}()
			preparedUpdatesEnabled = func() bool { return true }
			confirmPreparedUpdates = func() bool { return false }
			daemonWaitTimeout = time.Millisecond
			importSharedComponents = func(context.Context, pb.DaemonServiceClient, string, string) error { return nil }
			finish := func() {
				a.status = &pb.Status{Version: "0.1.0", Bundled: bundled, TunRunning: false}
				a.refreshUI()
			}
			installPreparedAppUpdate = func(_ context.Context, _ *mygo.Update, _ func(int64, int64), prepare func(string) error) error {
				if err := prepare("staged"); err != nil {
					return err
				}
				finish()
				return nil
			}
			installAppUpdate = func(context.Context, *mygo.Update, func(int64, int64)) error { finish(); return nil }
			relaunchApp = func() { t.Error("relaunched with the tunnel still down") }
			a.startAppUpdate()
			if !a.updates.state.tunWasOn || a.updates.state.phase != updateFailed || !strings.Contains(a.updates.state.err, "without the tunnel") {
				t.Fatalf("tunWasOn=%v phase=%v err=%s", a.updates.state.tunWasOn, a.updates.state.phase, a.updates.state.err)
			}
		})
	}
}

func TestPendingDesktopFeedDoesNotDisplaceAnExternalJob(t *testing.T) {
	a := newTestApp(ukServers())
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.refreshUI()
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	defer func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck }()
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) { return &mygo.Update{Version: "0.2.0"}, nil }
	var pending func()
	a.async = func(fn func()) { pending = fn }
	a.refreshUI()
	a.startUpdate()
	a.applyJob(&pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_DOWNLOADING})
	pending()
	if a.updates.state.phase != updateDownloading || a.updates.state.wantUpdate {
		t.Fatalf("phase=%v pending=%v", a.updates.state.phase, a.updates.state.wantUpdate)
	}
}

func TestCancelledExternalJobDoesNotRevivePendingDesktopRequest(t *testing.T) {
	a := newTestApp(ukServers())
	a.updates.state.wantUpdate = true
	a.refreshUI()
	a.applyJob(&pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_DOWNLOADING})
	a.applyJob(&pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_STOPPED})
	if a.updates.state.wantUpdate {
		t.Fatal("external job retained a request that could restart after cancellation")
	}
}

func TestSwitchingToStableClearsBetaOffer(t *testing.T) {
	f := ukServers()
	f.status.Settings.UpdateChannel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
	betaRel := releaseInfo("0.1.0", "v0.2.0-beta.1")
	betaRel.Channel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
	f.release = betaRel
	a := newTestApp(f)
	a.updates.state.app = &mygo.Update{Version: "0.2.0-beta.1"}
	a.updates.state.phase = updateAvailable
	a.refreshUI()

	var prereleases []bool
	oldPrereleases, oldEnabled, oldCheck := setAppPrereleases, appUpdatesEnabled, checkAppUpdate
	setAppPrereleases = func(on bool) { prereleases = append(prereleases, on) }
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) { return nil, nil }
	t.Cleanup(func() {
		setAppPrereleases, appUpdatesEnabled, checkAppUpdate = oldPrereleases, oldEnabled, oldCheck
	})

	stableRel := releaseInfo("0.1.0", "0.1.0")
	stableRel.Channel = pb.UpdateChannel_UPDATE_CHANNEL_STABLE
	f.release = stableRel

	a.setUpdateChannel("stable")
	if len(prereleases) == 0 || prereleases[len(prereleases)-1] {
		t.Fatalf("setAppPrereleases = %v, want false", prereleases)
	}
	if a.updates.state.app != nil {
		t.Fatalf("stale beta app update lingered: %+v", a.updates.state.app)
	}
	if a.updates.state.phase != updateIdle {
		t.Fatalf("phase = %v, want updateIdle", a.updates.state.phase)
	}
	if !f.called("update channel stable") || !f.called("check update force") {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestExternalChannelSwitchSyncsPrereleasesAndClearsStaleApp(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.1.0")
	a := newTestApp(f)
	a.updates.state.app = &mygo.Update{Version: "0.1.1"}
	a.updates.state.phase = updateAvailable
	a.refreshUI()

	var prereleases []bool
	checkedApp := false
	oldPrereleases, oldEnabled, oldCheck := setAppPrereleases, appUpdatesEnabled, checkAppUpdate
	setAppPrereleases = func(on bool) { prereleases = append(prereleases, on) }
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) {
		checkedApp = true
		return nil, nil
	}
	t.Cleanup(func() {
		setAppPrereleases, appUpdatesEnabled, checkAppUpdate = oldPrereleases, oldEnabled, oldCheck
	})

	betaRel := releaseInfo("0.1.0", "v0.2.0-beta.1")
	betaRel.Channel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
	f.release = betaRel
	f.status.Settings.UpdateChannel = pb.UpdateChannel_UPDATE_CHANNEL_BETA

	a.applyStatus(&pb.Status{
		Version:  f.status.Version,
		Revision: f.status.Revision,
		Settings: &pb.Settings{
			Fallback:      f.status.Settings.Fallback,
			RulesEnabled:  f.status.Settings.RulesEnabled,
			ProxyPort:     f.status.Settings.ProxyPort,
			UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_BETA,
		},
		LatestRelease: betaRel,
	})
	if len(prereleases) == 0 || !prereleases[len(prereleases)-1] {
		t.Fatalf("setAppPrereleases = %v, want true", prereleases)
	}
	if !checkedApp {
		t.Fatal("external channel switch did not recheck app feed")
	}
	if a.updates.state.app != nil {
		t.Fatalf("stale app update remained: %+v", a.updates.state.app)
	}
}

func TestInFlightAppCheckDiscardedOnChannelChange(t *testing.T) {
	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.1.0")
	a := newTestApp(f)

	var prereleases []bool
	var checkRes *mygo.Update
	oldPrereleases, oldEnabled, oldCheck := setAppPrereleases, appUpdatesEnabled, checkAppUpdate
	setAppPrereleases = func(on bool) { prereleases = append(prereleases, on) }
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) { return checkRes, nil }
	t.Cleanup(func() {
		setAppPrereleases, appUpdatesEnabled, checkAppUpdate = oldPrereleases, oldEnabled, oldCheck
	})

	var asyncs []func()
	a.async = func(fn func()) { asyncs = append(asyncs, fn) }
	a.refreshUI()

	a.checkAppRelease()
	if len(asyncs) != 1 {
		t.Fatalf("queued asyncs = %d, want 1", len(asyncs))
	}

	a.applyStatus(&pb.Status{
		Version:  f.status.Version,
		Revision: f.status.Revision,
		Settings: &pb.Settings{UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_BETA},
	})
	if len(prereleases) == 0 || !prereleases[len(prereleases)-1] {
		t.Fatalf("setAppPrereleases = %v, want true", prereleases)
	}

	checkRes = &mygo.Update{Version: "0.1.1"}
	asyncs[0]()
	if a.updates.state.app != nil {
		t.Fatalf("in-flight old-channel app check polluted state: %+v", a.updates.state.app)
	}
}

func TestUpdateChannelChangeIgnoredWhileBusy(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.updates.state.phase = updateDownloading
	a.refreshUI()

	a.setUpdateChannel("beta")
	if f.called("update channel beta") {
		t.Fatalf("channel changed while update was busy: %v", f.calls)
	}
	if a.updateChannel() != "stable" {
		t.Fatalf("channel = %q, want stable", a.updateChannel())
	}
}

func TestPreSyncAppCheckInvalidatedOnFirstBetaStatus(t *testing.T) {
	f := ukServers()
	var prereleases []bool
	oldPrereleases, oldEnabled, oldCheck := setAppPrereleases, appUpdatesEnabled, checkAppUpdate
	setAppPrereleases = func(on bool) { prereleases = append(prereleases, on) }
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) { return &mygo.Update{Version: "0.2.0"}, nil }
	t.Cleanup(func() {
		setAppPrereleases, appUpdatesEnabled, checkAppUpdate = oldPrereleases, oldEnabled, oldCheck
	})

	a := newApp(f, "")
	a.motion.instant = true
	a.version = "0.1.0"
	var asyncs []func()
	a.async = func(fn func()) { asyncs = append(asyncs, fn) }

	// Start an app-feed check before the first status syncs the channel.
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.checkAppRelease()
	if len(asyncs) != 1 {
		t.Fatalf("queued asyncs = %d, want 1", len(asyncs))
	}

	// First status reveals the daemon is on Beta.
	betaRel := releaseInfo("0.1.0", "0.2.0")
	betaRel.Channel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
	a.applyStatus(&pb.Status{
		Version:       f.status.Version,
		Revision:      f.status.Revision,
		Settings:      &pb.Settings{UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_BETA},
		LatestRelease: betaRel,
	})
	if len(prereleases) == 0 || !prereleases[len(prereleases)-1] {
		t.Fatalf("setAppPrereleases = %v, want true", prereleases)
	}

	// Completing the pre-sync Stable feed check must be ignored and must not mark
	// the Beta feed answered.
	asyncs[0]()
	if a.updates.state.app != nil || a.appFeedAnswered() {
		t.Fatalf("pre-sync check survived first beta sync: app=%+v answered=%v", a.updates.state.app, a.appFeedAnswered())
	}
}

func TestStartUpdateWaitingOnAppFeedSettlesOnChannelChange(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.updates.state.phase = updateAvailable
	a.refreshUI()

	oldPrereleases, oldEnabled, oldCheck := setAppPrereleases, appUpdatesEnabled, checkAppUpdate
	setAppPrereleases = func(bool) {}
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) { return nil, errors.New("stale error") }
	t.Cleanup(func() {
		setAppPrereleases, appUpdatesEnabled, checkAppUpdate = oldPrereleases, oldEnabled, oldCheck
	})

	var asyncs []func()
	a.async = func(fn func()) { asyncs = append(asyncs, fn) }
	a.startUpdate()
	if a.updates.state.phase != updateStarting || !a.updates.state.wantUpdate || len(asyncs) != 1 {
		t.Fatalf("phase=%v wantUpdate=%v asyncs=%d", a.updates.state.phase, a.updates.state.wantUpdate, len(asyncs))
	}

	// External switch to Beta settles the invalidated discovery waiter instead of
	// stranding the UI in updateStarting.
	a.applyStatus(&pb.Status{
		Version:  f.status.Version,
		Revision: f.status.Revision,
		Settings: &pb.Settings{UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_BETA},
	})
	if a.updates.state.phase == updateStarting || a.updates.state.wantUpdate || a.updates.state.wantApp {
		t.Fatalf("waiter stayed stuck: phase=%v wantUpdate=%v wantApp=%v", a.updates.state.phase, a.updates.state.wantUpdate, a.updates.state.wantApp)
	}

	// Completing the invalidated feed call must not fail or re-enter updateStarting.
	asyncs[0]()
	if a.updates.state.phase == updateFailed || a.updates.state.phase == updateStarting {
		t.Fatalf("stale callback changed phase to %v (%s)", a.updates.state.phase, a.updates.state.err)
	}
}

func TestDeferredInvalidationAppliesAfterCancelAndDaemonFinish(t *testing.T) {
	t.Run("cancel app download flushes deferred channel invalidation", func(t *testing.T) {
		f := ukServers()
		f.status.Settings.UpdateChannel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
		betaRel := releaseInfo("0.1.0", "v0.2.0-beta.1")
		betaRel.Channel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
		f.release = betaRel
		a := newTestApp(f)
		a.updates.state.app = &mygo.Update{Version: "0.2.0-beta.1"}
		a.updates.state.appCheckedVersion = "v0.2.0-beta.1"
		a.updates.state.appCheckedAt = time.Now()
		a.updates.state.phase = updateAppDownloading
		a.updates.state.appSync = true
		a.refreshUI()

		oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
		appUpdatesEnabled = func() bool { return true }
		appChecks := 0
		checkAppUpdate = func(context.Context) (*mygo.Update, error) {
			appChecks++
			return nil, nil
		}
		t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck })

		// External switch to Stable during active download preserves the download
		// and marks channelDirty.
		a.applyStatus(&pb.Status{
			Version:  f.status.Version,
			Revision: f.status.Revision,
			Settings: &pb.Settings{UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_STABLE},
		})
		if a.updates.state.phase != updateAppDownloading || !a.updates.state.channelDirty || a.updates.state.app == nil {
			t.Fatalf("phase=%v dirty=%v app=%v", a.updates.state.phase, a.updates.state.channelDirty, a.updates.state.app)
		}

		stableRel := releaseInfo("0.1.0", "0.1.0")
		stableRel.Channel = pb.UpdateChannel_UPDATE_CHANNEL_STABLE
		f.release = stableRel

		a.cancelUpdate()
		if a.updates.state.channelDirty || a.updates.state.app != nil || a.updates.state.appCheckedVersion != "0.1.0" || appChecks != 1 {
			t.Fatalf("stale state survived cancel: dirty=%v app=%v checkedVersion=%q appChecks=%d", a.updates.state.channelDirty, a.updates.state.app, a.updates.state.appCheckedVersion, appChecks)
		}
		if a.updates.state.phase != updateIdle || !f.called("check update force") {
			t.Fatalf("phase=%v calls=%v", a.updates.state.phase, f.calls)
		}
	})

	t.Run("daemon finished with deferred channel invalidation skips stale app update", func(t *testing.T) {
		f := ukServers()
		f.status.Settings.UpdateChannel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
		a := newTestApp(f)
		a.updates.state.app = &mygo.Update{Version: "0.2.0-beta.1"}
		a.updates.state.phase = updateInstalling
		a.refreshUI()

		a.applyStatus(&pb.Status{
			Version:  f.status.Version,
			Revision: f.status.Revision,
			Settings: &pb.Settings{UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_STABLE},
		})
		if !a.updates.state.channelDirty {
			t.Fatal("expected channelDirty after channel change during install")
		}

		oldInstall := installAppUpdate
		installed := false
		installAppUpdate = func(context.Context, *mygo.Update, func(int64, int64)) error {
			installed = true
			return nil
		}
		t.Cleanup(func() { installAppUpdate = oldInstall })

		stableRel := releaseInfo("0.1.0", "0.1.0")
		stableRel.Channel = pb.UpdateChannel_UPDATE_CHANNEL_STABLE
		f.release = stableRel

		a.daemonFinished()
		if installed || a.updates.state.app != nil || a.updates.state.channelDirty || a.updates.state.phase != updateIdle {
			t.Fatalf("installed=%v app=%v dirty=%v phase=%v", installed, a.updates.state.app, a.updates.state.channelDirty, a.updates.state.phase)
		}
	})
}

func TestIgnoreCapturesOfferChannel(t *testing.T) {
	f := ukServers()
	f.status.Settings.UpdateChannel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
	a := newTestApp(f)
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a.updates.state.rel = f.release
	a.updates.state.phase = updateAvailable
	var work func()
	a.async = func(fn func()) { work = fn }
	a.ignoreUpdate()
	if work == nil {
		t.Fatal("ignore not queued")
	}
	a.updates.state.channel = pb.UpdateChannel_UPDATE_CHANNEL_STABLE
	work()
	if !f.called("ignore channel beta") || a.updates.state.phase != updateAvailable {
		t.Fatalf("calls=%v phase=%v", f.calls, a.updates.state.phase)
	}
}

func TestManualCheckDuringForegroundCheck(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }
	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.1.0")
	a := newTestApp(f)
	a.updates.state.rel.CheckedAtMs = time.Now().Add(-11 * time.Minute).UnixMilli()
	a.updates.state.attached = true // isolate the check queue from the idle watch reattach
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.checkForUpdateOnForeground()
	a.checkForUpdatesManual()
	a.checkForUpdatesManual()
	if len(work) != 1 {
		t.Fatalf("concurrent checks: %d", len(work))
	}
	work[0]()
	if len(work) != 2 {
		t.Fatalf("missing forced check after foreground result: %d", len(work))
	}
	work[1]()
	if f.count("check update force") != 1 || !a.updates.state.upToDate || len(a.notices) != 0 {
		t.Fatalf("calls=%v notices=%v", f.calls, a.notices)
	}
}

func TestManualCheckCompletesWaitingInstall(t *testing.T) {
	enabled, check := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = enabled, check })
	f := ukServers()
	a := newTestApp(f)
	f.release = releaseInfo("0.1.0", "0.2.0")
	a.applyRelease(f.release)
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) { return nil, errors.New("feed unavailable") }
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.checkForUpdatesManual()
	a.startUpdate()
	if len(work) != 1 || !a.updates.state.wantUpdate {
		t.Fatal("install did not join the pending manual check")
	}
	work[0]()
	if a.updates.state.phase != updateFailed || a.updates.state.wantUpdate || a.busyUpdate() || f.called("start update") {
		t.Fatal("failed feed must leave a retryable update")
	}
}

func TestManualCheckReportsPartialFailure(t *testing.T) {
	enabled, check := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = enabled, check })
	for _, failed := range []string{"desktop", "daemon"} {
		t.Run(failed, func(t *testing.T) {
			appUpdatesEnabled = func() bool { return false }
			f := ukServers()
			f.release = releaseInfo("0.1.0", "0.1.0")
			a := newTestApp(f)
			appUpdatesEnabled = func() bool { return true }
			if failed == "daemon" {
				f.releaseErr = errors.New("daemon unavailable")
			}
			checkAppUpdate = func(context.Context) (*mygo.Update, error) {
				if failed == "desktop" {
					return nil, errors.New("feed unavailable")
				}
				return nil, nil
			}
			a.checkForUpdatesManual()
			if len(a.notices) == 0 || !strings.Contains(a.notices[len(a.notices)-1], "Couldn't check for updates") {
				t.Fatalf("partial failure reported as success: %v", a.notices)
			}
		})
	}
}

func TestManualCheckPreservesLaterInstallFailure(t *testing.T) {
	enabled, check := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = enabled, check })
	appUpdatesEnabled = func() bool { return false }

	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.2.0")
	f.startUpdateErr = errors.New("permission denied")
	a := newTestApp(f)
	a.applyRelease(f.release)

	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.checkForUpdatesManual()
	if len(work) != 1 {
		t.Fatalf("expected 1 check task, got %d", len(work))
	}
	// Click Update while the manual check is still in flight; install fails.
	a.startUpdate()
	if len(work) != 2 {
		t.Fatalf("expected install task queued, got %d", len(work))
	}
	work[1]()
	if a.updates.state.phase != updateFailed || a.updates.state.err == "" {
		t.Fatalf("expected updateFailed before check completes, got phase=%v err=%q", a.updates.state.phase, a.updates.state.err)
	}
	savedErr := a.updates.state.err
	// Now the older manual check finishes. It must not clear the failure.
	work[0]()
	if a.updates.state.phase != updateFailed || a.updates.state.err != savedErr {
		t.Fatalf("older check overwrote install failure: phase=%v err=%q (want %q)", a.updates.state.phase, a.updates.state.err, savedErr)
	}
}

func TestManualCheckDoesNotReportUpToDateAfterDaemonRestart(t *testing.T) {
	enabled, check := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = enabled, check })
	appUpdatesEnabled = func() bool { return true }
	checkAppUpdate = func(context.Context) (*mygo.Update, error) { return nil, nil }

	f := ukServers()
	f.status.StartedAtMs = 1000
	a := newTestApp(f)
	a.applyRelease(releaseInfo("0.1.0", "0.1.0"))
	f.release = releaseInfo("0.1.0", "0.2.0")

	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.checkForUpdatesManual()
	if len(work) != 1 {
		t.Fatalf("expected 1 check task, got %d", len(work))
	}
	// Standalone daemon restarts before the desktop feed finishes, clearing st.rel.
	restarted := proto.Clone(f.status).(*pb.Status)
	restarted.StartedAtMs = 2000
	restarted.LatestRelease = nil
	a.applyStatus(restarted)

	// Completing the first check detects the stale release cache and retries once
	// against the new daemon instead of falsely reporting "Masir is up to date".
	beforeRetry := len(work)
	work[0]()
	if a.updates.state.upToDate {
		t.Fatal("falsely reported up to date after daemon restart")
	}
	if len(work) <= beforeRetry {
		t.Fatalf("expected retry check after invalidated release, tasks=%d notices=%v", len(work), a.notices)
	}
	for _, fn := range work[beforeRetry:] {
		fn()
	}
	if a.updates.state.phase != updateAvailable || a.updates.state.rel.GetLatestVersion() != "0.2.0" {
		t.Fatalf("retry did not apply available release: phase=%v rel=%v notices=%v", a.updates.state.phase, a.updates.state.rel, a.notices)
	}
}

func TestManualCheckCannotRestoreInstalledRelease(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }
	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.2.0")
	a := newTestApp(f)
	a.applyRelease(f.release)
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.checkForUpdatesManual()
	a.startUpdate()
	a.daemonFinished()
	work[0]()
	if a.updates.state.rel.GetAvailable() || a.updates.state.phase != updateIdle {
		t.Fatal("manual check restored an installed release")
	}
}

func TestBundledInstallOwnsPendingManualCheck(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }
	a := newTestApp(ukServers())
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.checkForUpdatesManual()
	st := &a.updates.state
	st.bundleOffer, st.phase = true, updateAvailable
	a.startUpdate()
	if !st.bundleSync || len(work) != 2 {
		t.Fatal("bundled install did not start")
	}
	st.phase, st.err = updateFailed, "installation failed"
	work[0]()
	if st.phase != updateFailed || st.err != "installation failed" || st.manualActive || st.checking {
		t.Fatal("manual check displaced bundled failure")
	}
}

// A daemon restart reported during an update's own restart phase must not be consumed
// without clearing the cached release; the reset happens once the update settles, and
// the restart success path also drops any stale offer immediately.
func TestDaemonRestartDuringBusyUpdateClearsStaleOffer(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }

	f := ukServers()
	f.status.StartedAtMs = 1000
	f.status.Version = "0.1.0"
	a := newTestApp(f)
	a.version = "0.2.0"
	a.updates.state.rel = &pb.ReleaseInfo{
		CurrentVersion: "0.1.0",
		LatestVersion:  "v0.2.0",
		Available:      true,
		CheckedAtMs:    time.Now().UnixMilli(),
	}
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.updates.state.phase = updateRestarting
	a.updates.state.restarting = true
	a.updates.state.lastStart = 1000

	restarted := proto.Clone(f.status).(*pb.Status)
	restarted.StartedAtMs = 2000
	restarted.Version = "0.2.0"
	restarted.LatestRelease = nil
	a.applyStatus(restarted)
	if a.updates.state.lastStart != 1000 {
		t.Fatalf("lastStart = %d, want the busy restart deferred", a.updates.state.lastStart)
	}
	if a.updates.state.rel == nil || !a.updates.state.rel.GetAvailable() {
		t.Fatal("busy restart cleared the offer before the update settled")
	}

	// The restart verification finishes; the next status applies the deferred reset.
	a.updates.state.restarting = false
	a.updates.state.phase = updateIdle
	a.applyStatus(restarted)
	if a.updates.state.lastStart != 2000 {
		t.Fatalf("lastStart = %d, want 2000", a.updates.state.lastStart)
	}
	if a.updates.state.rel != nil || a.updates.state.app != nil || a.updates.state.attached {
		t.Fatalf("deferred reset left cached state: rel=%v app=%v attached=%v", a.updates.state.rel, a.updates.state.app, a.updates.state.attached)
	}
	a.completeAppCheck("v0.2.0", nil, nil)
	if a.updates.state.phase == updateAvailable || a.showUpdateControl() {
		t.Fatalf("stale offer returned after reset: phase=%v control=%v", a.updates.state.phase, a.showUpdateControl())
	}
}

// A daemon-only restart success clears the old daemon's cached release even when
// bundleSync is false.
func TestFollowDaemonRestartClearsStaleRelease(t *testing.T) {
	old := appUpdatesEnabled
	oldReconcile := reconcileUpdatedService
	t.Cleanup(func() { appUpdatesEnabled, reconcileUpdatedService = old, oldReconcile })
	appUpdatesEnabled = func() bool { return false }
	reconcileUpdatedService = func() error { return nil }

	f := ukServers()
	f.status.Version = "0.2.0"
	a := newTestApp(f)
	a.version = "0.2.0"
	a.updates.state.rel = releaseInfo("0.1.0", "0.2.0")
	a.updates.state.phase = updateAvailable
	a.updates.state.lastAttempt = time.Now()
	a.followDaemonRestart("0.2.0", false)
	if a.updates.state.restarting || a.updates.state.phase != updateIdle {
		t.Fatalf("restart state=%+v", a.updates.state)
	}
	if a.updates.state.rel != nil || a.updates.state.bundleSync {
		t.Fatalf("stale release survived daemon restart: rel=%+v bundleSync=%v", a.updates.state.rel, a.updates.state.bundleSync)
	}
}

// An idle WatchUpdate stream must leave the app detached so a later status revision
// reattaches and follows an external job started by the CLI.
func TestIdleUpdateWatchReattachesForExternalJob(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }

	f := ukServers()
	f.updateStream = &fakeUpdateStream{jobs: []*pb.UpdateJob{{State: pb.UpdateState_UPDATE_STATE_UNSPECIFIED}}}
	a := newTestApp(f)
	if a.updates.state.attached || a.updates.state.attaching || a.updates.state.sawJob {
		t.Fatalf("idle attach stranded flags: attached=%v attaching=%v sawJob=%v",
			a.updates.state.attached, a.updates.state.attaching, a.updates.state.sawJob)
	}
	watches := f.count("watch update")
	if watches != 1 {
		t.Fatalf("watch update calls = %d, want 1", watches)
	}

	// Repeating the same status does not reopen the idle stream.
	a.applyStatus(f.status)
	if got := f.count("watch update"); got != watches {
		t.Fatalf("identical status reopened the watch: calls=%d", got)
	}

	// An external CLI job starts; the next status revision reattaches and follows it.
	f.updateStream = &fakeUpdateStream{jobs: []*pb.UpdateJob{
		{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesTotal: 100},
		{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_FAILED, Error: "external job failed"},
	}}
	st := proto.Clone(f.status).(*pb.Status)
	st.Revision++
	a.applyStatus(st)
	if got := f.count("watch update"); got != watches+1 {
		t.Fatalf("status revision did not reattach: calls=%d", got)
	}
	if a.updates.state.phase != updateFailed || a.updates.state.job.GetState() != pb.UpdateState_UPDATE_STATE_FAILED || a.updates.state.job.GetError() != "external job failed" {
		t.Fatalf("external job was not followed: phase=%v job=%+v", a.updates.state.phase, a.updates.state.job)
	}
	if a.updates.state.attached {
		t.Fatal("finished stream left attached set")
	}
}

// Opening the panel or focusing the window also reattaches an idle stream even when no
// status revision arrived.
func TestForegroundOpenReattachesIdleUpdateWatch(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }

	f := ukServers()
	f.updateStream = &fakeUpdateStream{}
	a := newTestApp(f)
	if a.updates.state.attached {
		t.Fatal("setup: idle stream stayed attached")
	}
	f.updateStream = &fakeUpdateStream{jobs: []*pb.UpdateJob{
		{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesTotal: 100},
		{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_FAILED, Error: "foreground external job"},
	}}
	watches := f.count("watch update")
	a.checkForUpdateOnForeground()
	if got := f.count("watch update"); got != watches+1 {
		t.Fatalf("foreground open did not reattach: calls=%d", got)
	}
	if a.updates.state.phase != updateFailed || a.updates.state.job.GetState() != pb.UpdateState_UPDATE_STATE_FAILED || a.updates.state.job.GetError() != "foreground external job" {
		t.Fatalf("foreground reattach did not follow job: phase=%v job=%+v", a.updates.state.phase, a.updates.state.job)
	}
}

type watchErrorDaemon struct {
	*fakeDaemon
	err error
}

func (d watchErrorDaemon) WatchUpdate(context.Context, *pb.WatchUpdateRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[pb.WatchUpdateResponse], error) {
	d.log("watch update")
	return nil, d.err
}

// An attach-time WatchUpdate RPC error must clear attached without failing the update
// control, and a later status revision can still attach.
func TestUpdateWatchAttachErrorClearsAttached(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }

	f := ukServers()
	a := newTestApp(f)
	if a.updates.state.attached {
		t.Fatal("setup: idle stream stayed attached")
	}
	a.d = watchErrorDaemon{fakeDaemon: f, err: errors.New("watch failed")}
	rev := proto.Clone(f.status).(*pb.Status)
	rev.Revision++
	a.applyStatus(rev)
	if a.updates.state.attached || a.updates.state.attaching || a.updates.state.sawJob {
		t.Fatalf("attach error left flags set: attached=%v attaching=%v sawJob=%v",
			a.updates.state.attached, a.updates.state.attaching, a.updates.state.sawJob)
	}
	if a.updates.state.phase == updateFailed || a.busyUpdate() {
		t.Fatalf("attach error failed the control: phase=%v", a.updates.state.phase)
	}

	a.d = f
	f.updateStream = &fakeUpdateStream{jobs: []*pb.UpdateJob{
		{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesTotal: 100},
		{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_FAILED, Error: "later external job"},
	}}
	next := proto.Clone(rev).(*pb.Status)
	next.Revision++
	a.applyStatus(next)
	if a.updates.state.phase != updateFailed || a.updates.state.job.GetState() != pb.UpdateState_UPDATE_STATE_FAILED || a.updates.state.job.GetError() != "later external job" {
		t.Fatalf("later job not followed after attach error: phase=%v job=%+v", a.updates.state.phase, a.updates.state.job)
	}
}

// A daemon that doesn't implement WatchUpdate is not retried on every status; a
// foreground open retries it once.
func TestUnsupportedUpdateWatchDoesNotSpamStatuses(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }

	f := ukServers()
	a := newTestApp(f)
	a.d = watchErrorDaemon{fakeDaemon: f, err: status.Error(codes.Unimplemented, "unsupported")}
	rev := proto.Clone(f.status).(*pb.Status)
	rev.Revision++
	a.applyStatus(rev)
	if !a.updateWatchIsUnsupported() || a.updates.state.attached {
		t.Fatalf("unsupported stream flags: unsupported=%v attached=%v", a.updateWatchIsUnsupported(), a.updates.state.attached)
	}
	calls := f.count("watch update")
	for i := 0; i < 3; i++ {
		next := proto.Clone(rev).(*pb.Status)
		next.Revision++
		a.applyStatus(next)
		rev = next
	}
	if got := f.count("watch update"); got != calls {
		t.Fatalf("unsupported stream retried on statuses: calls=%d want %d", got, calls)
	}
	a.checkForUpdateOnForeground()
	if got := f.count("watch update"); got != calls+1 {
		t.Fatalf("foreground retry did not try once: calls=%d want %d", got, calls+1)
	}
}

// A server-streaming daemon that lacks WatchUpdate reports Unimplemented on the
// first Recv after WatchUpdate returned a stream. That must also stop status spam.
func TestUnsupportedUpdateWatchFromStreamRecvDoesNotSpamStatuses(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }

	f := ukServers()
	f.updateStream = &fakeUpdateStream{err: status.Error(codes.Unimplemented, "unsupported")}
	a := newTestApp(f)
	if !a.updateWatchIsUnsupported() || a.updates.state.attached {
		t.Fatalf("unimplemented Recv flags: unsupported=%v attached=%v", a.updateWatchIsUnsupported(), a.updates.state.attached)
	}
	calls := f.count("watch update")
	for i := 0; i < 3; i++ {
		next := proto.Clone(f.status).(*pb.Status)
		next.Revision++
		a.applyStatus(next)
	}
	if got := f.count("watch update"); got != calls {
		t.Fatalf("unimplemented Recv stream retried on statuses: calls=%d want %d", got, calls)
	}
	a.checkForUpdateOnForeground()
	if got := f.count("watch update"); got != calls+1 {
		t.Fatalf("foreground retry did not try once: calls=%d want %d", got, calls+1)
	}
}

// Update starts are blocked while a service action is in progress.
func TestUpdateStartsRespectServiceBusy(t *testing.T) {
	old := appUpdatesEnabled
	t.Cleanup(func() { appUpdatesEnabled = old })
	appUpdatesEnabled = func() bool { return false }

	f := ukServers()
	f.release = releaseInfo("0.1.0", "v0.2.0")
	a := newTestApp(f)
	a.updates.state.rel = releaseInfo("0.1.0", "v0.2.0")
	a.updates.state.phase = updateAvailable
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	f.calls = nil
	a.serviceBusy = true

	a.startUpdate()
	if a.updates.state.phase != updateAvailable || len(work) != 0 || f.called("start update") {
		t.Fatalf("startUpdate ran during service action: phase=%v work=%d calls=%v", a.updates.state.phase, len(work), f.calls)
	}
	a.updates.state.bundleOffer = true
	a.startBundledDaemonUpdate()
	if a.updates.state.phase != updateAvailable || len(work) != 0 {
		t.Fatalf("bundled update ran during service action: phase=%v work=%d", a.updates.state.phase, len(work))
	}
	a.updates.state.bundleOffer = false
	a.updates.state.app = &mygo.Update{Version: "0.2.0"}
	a.startAppUpdate()
	if a.updates.state.phase != updateAvailable || len(work) != 0 {
		t.Fatalf("app update ran during service action: phase=%v work=%d", a.updates.state.phase, len(work))
	}
	a.followDaemonRestart("0.2.0", true)
	if a.updates.state.restarting || len(work) != 0 || f.called("restart") {
		t.Fatalf("restart ran during service action: restarting=%v work=%d calls=%v", a.updates.state.restarting, len(work), f.calls)
	}

	a.serviceBusy = false
	a.startUpdate()
	if a.updates.state.phase != updateStarting || len(work) != 1 {
		t.Fatalf("update did not start after service action: phase=%v work=%d", a.updates.state.phase, len(work))
	}
}

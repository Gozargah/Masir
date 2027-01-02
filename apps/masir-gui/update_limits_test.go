package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// silentCheckDaemon never answers an update check: only the app's own limit ends it.
type silentCheckDaemon struct{ *fakeDaemon }

func (d silentCheckDaemon) CheckUpdate(ctx context.Context, r *pb.CheckUpdateRequest, opts ...grpc.CallOption) (*pb.CheckUpdateResponse, error) {
	d.fakeDaemon.CheckUpdate(ctx, r, opts...)
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

func shortCheck(t *testing.T) {
	t.Helper()
	wait, enabled, check := updateCheckWait, appUpdatesEnabled, checkAppUpdate
	updateCheckWait = 50 * time.Millisecond
	appUpdatesEnabled = func() bool { return false }
	t.Cleanup(func() { updateCheckWait, appUpdatesEnabled, checkAppUpdate = wait, enabled, check })
}

// ends fails the test when fn still runs after five seconds.
func ends(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for an answer that never comes")
	}
}

func checkGaveUp(t *testing.T, a *app) {
	t.Helper()
	st := &a.updates.state
	if st.checking || st.appChecking || st.manualActive || st.manualQueued || st.phase != updateIdle || a.showUpdateControl() {
		t.Fatalf("the check is over, and the app still shows it: %+v", st)
	}
	if len(a.notices) != 1 || !strings.Contains(a.notices[0], "Couldn't check for updates") || !strings.Contains(a.notices[0], "Try again later.") {
		t.Fatalf("notices = %q", a.notices)
	}
}

func TestACheckWithoutAnAnswerGoesBackToTheVersion(t *testing.T) {
	t.Run("the daemon is silent", func(t *testing.T) {
		shortCheck(t)
		f := ukServers()
		a := newTestApp(f)
		a.d = silentCheckDaemon{f}
		ends(t, a.checkForUpdatesManual)
		checkGaveUp(t, a)
	})
	t.Run("the daemon reached its own limit", func(t *testing.T) {
		shortCheck(t)
		f := ukServers()
		f.releaseErr = status.Error(codes.Unknown, failure.CheckTimedOut)
		a := newTestApp(f)
		a.checkForUpdatesManual()
		checkGaveUp(t, a)
	})
	t.Run("the app feed is silent", func(t *testing.T) {
		shortCheck(t)
		f := ukServers()
		f.release = releaseInfo("0.1.0", "0.1.0")
		a := newTestApp(f)
		appUpdatesEnabled = func() bool { return true }
		checkAppUpdate = func(ctx context.Context) (*mygo.Update, error) { <-ctx.Done(); return nil, ctx.Err() }
		ends(t, a.checkForUpdatesManual)
		checkGaveUp(t, a)
	})
}

// A click that waited for an automatic check has waited long enough when that one times out.
func TestAClickDuringACheckThatTimesOutGetsItsAnswer(t *testing.T) {
	shortCheck(t)
	f := ukServers()
	f.release = releaseInfo("0.1.0", "0.1.0")
	a := newTestApp(f)
	a.updates.state.rel.CheckedAtMs = time.Now().Add(-11 * time.Minute).UnixMilli()
	a.updates.state.attached = true
	f.releaseErr = status.Error(codes.Unknown, failure.CheckTimedOut)
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.checkForUpdateOnForeground()
	a.checkForUpdatesManual()
	work[0]()
	if len(work) != 1 || f.count("check update force") != 0 {
		t.Fatalf("the click began to wait again: %v", f.calls)
	}
	checkGaveUp(t, a)
}

// Nobody asked for an automatic check, so its failure is for the log alone.
func TestAnAutomaticCheckThatTimesOutSaysNothing(t *testing.T) {
	shortCheck(t)
	f := ukServers()
	a := newTestApp(f)
	a.d = silentCheckDaemon{f}
	ends(t, a.checkDaemonReleaseForce)
	if a.updates.state.checking || a.updates.state.phase != updateIdle || len(a.notices) != 0 {
		t.Fatalf("checking %v, phase %v, notices %q", a.updates.state.checking, a.updates.state.phase, a.notices)
	}
}

func TestAStoppedDaemonDownloadCanBeRetried(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.applyRelease(releaseInfo("0.1.0", "0.2.0"))
	a.applyJob(&pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesDone: 10, BytesTotal: 100})
	a.applyJob(&pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_FAILED, Error: failure.DownloadStopped})
	if a.updates.state.phase != updateFailed || a.updates.state.err != "The download stopped. Try again." || a.busyUpdate() {
		t.Fatalf("phase %v, err %q", a.updates.state.phase, a.updates.state.err)
	}
	f.calls = nil
	a.retryUpdate()
	if !f.called("start update") {
		t.Fatalf("calls = %v", f.calls)
	}
}

// What waits behind a package download that stopped must still run, and what arrived must
// still be there for the retry.
func TestAStoppedPackageDownloadLetsTheQueueGoOn(t *testing.T) {
	a, _, p := packageApp(t, blockPackageDeb)
	p.fetchErr = elevationExit(pkgExitStalled)
	a.startUpdate()
	if a.updates.state.phase != updateFailed || a.updates.state.pkgSync {
		t.Fatalf("phase %v", a.updates.state.phase)
	}
	ran := false
	a.pkgSerial(func() func() { ran = true; return nil })
	if !ran {
		t.Fatal("the next step still waits for the stopped download")
	}
	if _, err := os.Stat(p.files.pkg); err != nil {
		t.Fatalf("what arrived is gone: %v", err)
	}
	p.fetchErr = nil
	a.retryUpdate()
	if a.updates.state.phase != updateReady || len(p.fetches) != 2 || filepath.Clean(p.fetches[0].dir) != p.fetches[1].dir {
		t.Fatalf("phase %v, fetches %+v", a.updates.state.phase, p.fetches)
	}
}

func TestUpdateCheckErrorKeepsOtherFailures(t *testing.T) {
	err := errors.New("feed unavailable")
	if got := updateCheckError(err); got != err || updateCheckTimedOut(got) || updateCheckTimedOut(nil) {
		t.Fatalf("got %v", got)
	}
	if !updateCheckTimedOut(updateCheckError(context.DeadlineExceeded)) {
		t.Fatal("a deadline isn't a timed out check")
	}
}

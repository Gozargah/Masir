package main

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// A service command that ended at its limit leaves the app free, with the state read again.
func TestServiceActionsAfterAManagerThatDidNotAnswer(t *testing.T) {
	oldInstall, oldStart, oldRemove, oldRead := installServiceFn, startServiceFn, removeServiceFn, readService
	t.Cleanup(func() {
		installServiceFn, startServiceFn, removeServiceFn, readService = oldInstall, oldStart, oldRemove, oldRead
	})
	// What the app gets back: the command line's words inside those of the permission prompt.
	silent := func(string) error {
		return errors.New("exit status 1: 0:93: execution error: The system's service manager didn't answer. (1)")
	}
	installServiceFn, startServiceFn, removeServiceFn = silent, silent, silent
	for name, action := range map[string]struct {
		do     func(*app)
		notice string
	}{
		"install": {(*app).installDaemonService, "Couldn't install the background service. The system's service manager didn't answer."},
		"start":   {(*app).startDaemonService, "Couldn't start the background service. The system's service manager didn't answer."},
		"remove":  {(*app).removeDaemonService, "Couldn't remove the background service. The system's service manager didn't answer."},
	} {
		a := newTestApp(ukServers())
		a.binary = "/opt/masir/masir"
		read := 0
		readService = func() service.Info { read++; return service.Info{Installed: true} }
		a.serviceChecked = time.Time{}
		action.do(a)
		if a.serviceBusy || read == 0 {
			t.Errorf("%s: busy %v, state read %d times", name, a.serviceBusy, read)
		}
		if !hasNotice(a, action.notice) {
			t.Errorf("%s: notices = %q", name, a.notices)
		}
	}
}

// The application picker shows what it has when the system stops answering.
func TestListingApplicationsEndsAtItsLimit(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the installed applications come from another source here")
	}
	installed, running := installedApps, runningApps
	never := make(chan struct{})
	t.Cleanup(func() { close(never); installedApps, runningApps = installed, running })
	list := func(ctx context.Context) []ruleApp {
		t.Helper()
		type result struct {
			apps []ruleApp
			err  error
		}
		done := make(chan result, 1)
		go func() {
			apps, err := listRuleApps(ctx)
			done <- result{apps, err}
		}()
		select {
		case r := <-done:
			if !errors.Is(r.err, errNotAllApps) {
				t.Errorf("err = %v", r.err)
			}
			return r.apps
		case <-time.After(10 * time.Second):
			t.Fatal("still listing")
			return nil
		}
	}
	short := func() context.Context {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}

	installedApps = func() ([]mygo.InstalledApp, error) {
		return []mygo.InstalledApp{{Name: "Notes", Path: "/Applications/Notes.app"}}, nil
	}
	runningApps = func(context.Context) ([]ruleApp, error) { <-never; return nil, nil }
	if apps := list(short()); len(apps) != 1 || apps[0].Name != "Notes" {
		t.Errorf("apps = %+v, want the installed one", apps)
	}
	installedApps = func() ([]mygo.InstalledApp, error) { <-never; return nil, nil }
	if apps := list(short()); len(apps) != 0 {
		t.Errorf("apps = %+v", apps)
	}
}

// A login item the system says nothing about is unknown, not off: nothing is turned off for
// it, Connect on Launch goes on, and a late answer still counts.
func TestALoginStateThatNeverComesIsUnknown(t *testing.T) {
	limit := loginStateLimit
	t.Cleanup(func() { loginStateLimit = limit })
	loginStateLimit = 100 * time.Millisecond
	f := ukServers()
	activateService(f)
	a := newTestApp(f)
	a.applyStatus(f.status)
	resetLaunchConnect(a, true)
	a.listsLoaded = true
	a.loginChecked, a.loginOn = false, false
	answer := make(chan bool)
	openAtLogin = func() bool { return <-answer }
	posts := make(chan func(), 16)
	a.post = func(fn func()) { posts <- fn }
	run := func() {
		t.Helper()
		select {
		case fn := <-posts:
			fn()
		case <-time.After(10 * time.Second):
			t.Fatal("nothing came back")
		}
	}

	a.maybeConnectOnLaunch() // at startup it waits for the login state
	if !a.launchConnectWaiting {
		t.Fatal("connect on launch didn't wait for the login state")
	}
	a.refreshLoginState() // tests run background work inline, so this returns at the limit
	run()
	if a.loginChecking || !a.loginUnknown || !a.connectOnLaunch {
		t.Fatalf("checking %v, unknown %v, connect on launch %v", a.loginChecking, a.loginUnknown, a.connectOnLaunch)
	}
	if !a.launchConnectDone || !a.chosenPower() {
		t.Errorf("connect on launch still waits: done %v, on %v", a.launchConnectDone, a.chosenPower())
	}
	if got := a.connectOnLaunchHint(); got != "Couldn't check whether Masir opens at login." {
		t.Errorf("hint = %q", got)
	}
	a.loginEnabled() // a frame asks nothing more while the first call is out
	a.askAgainWhatWasUnknown()
	if a.loginChecking {
		t.Error("a second call was made beside the one that hasn't returned")
	}

	answer <- true
	for a.loginAsking {
		run()
	}
	if a.loginUnknown || !a.loginOn || !a.loginChecked || a.loginAsking {
		t.Errorf("after the answer: unknown %v, on %v, asking %v", a.loginUnknown, a.loginOn, a.loginAsking)
	}
}

// What a package manager didn't say is asked again at the next look, and until then the app
// doesn't take it for "no package".
func TestAnUnknownPackageInstallIsAskedAgain(t *testing.T) {
	detect, enabled := detectInstallBlock, appUpdatesEnabled
	t.Cleanup(func() { detectInstallBlock, appUpdatesEnabled = detect, enabled })
	appUpdatesEnabled = func() bool { return false }
	asked := 0
	detectInstallBlock = func() (installBlock, bool) {
		if asked++; asked == 1 {
			return blockReadOnly, false
		}
		return blockPackageRpm, true
	}
	a := newTestApp(ukServers())
	a.detectPackageInstall()
	if !a.installUnknown || a.updates.state.block != blockReadOnly {
		t.Fatalf("unknown %v, block %d", a.installUnknown, a.updates.state.block)
	}
	a.askAgainWhatWasUnknown()
	a.askAgainWhatWasUnknown() // once it is known, it isn't asked again
	if a.installUnknown || a.updates.state.block != blockPackageRpm || asked != 2 {
		t.Errorf("unknown %v, block %d, asked %d times", a.installUnknown, a.updates.state.block, asked)
	}
}

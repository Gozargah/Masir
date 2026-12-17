package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func activateService(f *fakeDaemon) {
	f.status.ServiceInstalled = true
	f.status.ServiceRunning = true
	f.status.ServiceEnabled = true
	f.status.Privileged = true
}

// resetLaunchConnect makes the app look as if it just started, before the first status
// and list load, so the one-shot Connect on Launch decision runs again.
func resetLaunchConnect(a *app, on bool) {
	a.connectOnLaunch = on
	a.launchConnectDone = false
	a.launchConnectWaiting = false
	a.listsLoaded = false
	a.refreshRev = 0
	a.busy = ""
	a.serviceBusy = false
	a.updates.state.phase = updateIdle
	a.updates.state.restarting = false
	a.loginChecked = true
	a.loginOn = true
}

// Connect on Launch is disabled with a hint until the background service is installed
// and Open at Login is on, then it becomes enabled.
func TestConnectOnLaunchRequiresServiceAndOpenAtLogin(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.refreshUI()
	tt := openSettings(t, a)

	if !tt.HasText("Connect on Launch") {
		t.Fatalf("no Connect on Launch row: %q", tt.Texts())
	}
	if !tt.HasText("Install the Background Service below to connect automatically when Masir opens.") {
		t.Fatalf("missing install hint: %q", tt.Texts())
	}
	// Disabled: a click on the switch must not turn it on.
	clickSwitch(t, tt, "Connect on Launch")
	if a.connectOnLaunchEnabled() {
		t.Fatal("Connect on Launch turned on without the background service")
	}

	activateService(f)
	a.applyStatus(f.status)
	a.refreshUI()
	tt.Frame()
	if !tt.HasText("Turn on Open at Login above to connect automatically when Masir opens.") {
		t.Fatalf("missing Open at Login hint: %q", tt.Texts())
	}
	clickSwitch(t, tt, "Connect on Launch")
	if a.connectOnLaunchEnabled() {
		t.Fatal("Connect on Launch turned on with Open at Login off")
	}

	clickSwitch(t, tt, "Open at Login")
	tt.Frame()
	if !a.loginOn {
		t.Fatal("Open at Login did not turn on")
	}
	if a.connectOnLaunchEnabled() {
		t.Fatal("Open at Login toggled Connect on Launch automatically")
	}
	if !tt.HasText("Reconnect to your last selected server when Masir opens.") {
		t.Fatalf("missing default hint: %q", tt.Texts())
	}
	clickSwitch(t, tt, "Connect on Launch")
	if !a.connectOnLaunchEnabled() {
		t.Fatal("Connect on Launch did not turn on after Open at Login and service were ready")
	}
	// Changing the setting in a running session never connects immediately.
	if f.called("power on") {
		t.Fatalf("Connect on Launch connected during the session: %v", f.calls)
	}

	// Persisted in gui-settings.json.
	a2 := newTestApp(f)
	a2.guiSettingsFile = a.guiSettingsFile
	a2.loadGUISettings()
	if !a2.connectOnLaunchEnabled() {
		t.Fatal("Connect on Launch did not persist")
	}
}

func TestConnectOnLaunchServiceHints(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	cases := []struct {
		name                   string
		installed, running, on bool
		privileged, login      bool
		want                   string
	}{
		{"not installed", false, false, false, false, false, "Install the Background Service below to connect automatically when Masir opens."},
		{"not installed with open at login", false, false, false, false, true, "Install the Background Service below to connect automatically when Masir opens."},
		{"active without open at login", true, true, true, true, false, "Turn on Open at Login above to connect automatically when Masir opens."},
		{"stopped without open at login", true, false, true, true, false, "Turn on Open at Login above to connect automatically when Masir opens."},
		{"stopped with open at login", true, false, true, true, true, "Start the Background Service below to connect automatically when Masir opens."},
		{"disabled with open at login", true, true, false, true, true, "Enable the Background Service below to connect automatically when Masir opens."},
		{"active with open at login", true, true, true, true, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a.status = &pb.Status{
				ServiceInstalled: tc.installed,
				ServiceRunning:   tc.running,
				ServiceEnabled:   tc.on,
				Privileged:       tc.privileged,
			}
			a.loginOn, a.loginChecked = tc.login, true
			if got := a.connectOnLaunchHint(); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
			if got, want := a.connectOnLaunchAvailable(), tc.want == ""; got != want {
				t.Fatalf("available = %v, want %v", got, want)
			}
		})
	}
}

// Nothing turns Connect on Launch on automatically, but turning off Open at Login or
// removing the background service turns it off.
func TestConnectOnLaunchOnlyTogglesOffAutomatically(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")

	a.setLoginEnabled(true)
	if a.connectOnLaunchEnabled() {
		t.Fatal("Open at Login turned Connect on Launch on")
	}
	activateService(f)
	a.applyStatus(f.status)
	if a.connectOnLaunchEnabled() {
		t.Fatal("installing the service turned Connect on Launch on")
	}
	if !a.connectOnLaunchAvailable() {
		t.Fatal("Connect on Launch unavailable with Open at Login and service ready")
	}

	a.setConnectOnLaunch(true)
	a.setLoginEnabled(false)
	if a.connectOnLaunchEnabled() {
		t.Fatal("turning off Open at Login did not turn Connect on Launch off")
	}
	if a.connectOnLaunchAvailable() {
		t.Fatal("Connect on Launch stayed available with Open at Login off")
	}
	a.setLoginEnabled(true)
	if a.connectOnLaunchEnabled() {
		t.Fatal("turning on Open at Login turned Connect on Launch on")
	}

	a.setConnectOnLaunch(true)
	f.status.ServiceRunning = false
	a.applyStatus(f.status)
	if !a.connectOnLaunchEnabled() {
		t.Fatal("stopping the service toggled Connect on Launch")
	}
	if a.connectOnLaunchAvailable() {
		t.Fatal("Connect on Launch stayed available while the service was stopped")
	}
	f.status.ServiceRunning = true
	a.applyStatus(f.status)
	oldRead := readService
	readService = func() service.Info { return service.Info{} }
	t.Cleanup(func() { readService = oldRead })
	a.loginOn, a.loginChecked = true, true
	a.serviceChecked = time.Time{}
	a.refreshServiceState()
	if a.connectOnLaunchEnabled() {
		t.Fatal("uninstalling the service did not turn Connect on Launch off")
	}
	if a.connectOnLaunchAvailable() {
		t.Fatal("Connect on Launch stayed available without the service")
	}
}

// Discovering Open at Login on startup never turns Connect on Launch on, and turns it
// off when Open at Login is off.
func TestStartupDoesNotToggleConnectOnLaunch(t *testing.T) {
	f := ukServers()
	f.status.ServiceInstalled = true
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.connectOnLaunch = false
	oldLogin := openAtLogin
	t.Cleanup(func() { openAtLogin = oldLogin })

	openAtLogin = func() bool { return true }
	a.loginChecked = false
	a.refreshLoginState()
	if a.connectOnLaunchEnabled() {
		t.Fatal("Open at Login turned Connect on Launch on at startup")
	}

	b := newTestApp(f)
	b.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	b.connectOnLaunch = true
	openAtLogin = func() bool { return false }
	b.loginChecked = false
	b.refreshLoginState()
	if b.connectOnLaunchEnabled() {
		t.Fatal("Open at Login off did not turn Connect on Launch off at startup")
	}
}

// The first eligible status with loaded lists, Open at Login on and the service
// installed connects once, using the daemon's remembered server.
func TestConnectOnLaunchConnectsOnce(t *testing.T) {
	f := ukServers()
	activateService(f)
	a := newTestApp(f)
	resetLaunchConnect(a, true)

	a.applyStatus(f.status)

	if got := f.count("power on"); got != 1 {
		t.Fatalf("power on calls = %d, want 1 (calls: %v)", got, f.calls)
	}
	if !f.called("tun") {
		t.Fatalf("Connect on Launch did not enable the tunnel: %v", f.calls)
	}
	if !a.launchConnectDone {
		t.Fatal("the launch decision was not marked done")
	}

	// Later status updates and a list refresh do not connect a second time.
	a.applyStatus(f.status)
	a.refreshLists()
	if got := f.count("power on"); got != 1 {
		t.Fatalf("power on calls after refresh = %d, want 1 (calls: %v)", got, f.calls)
	}
}

func TestConnectOnLaunchSkipsWhenItShouldNotConnect(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeDaemon, *app)
		on    bool
	}{
		{"setting off", func(*fakeDaemon, *app) {}, false},
		{"service not installed", func(f *fakeDaemon, _ *app) {
			f.status.ServiceInstalled = false
		}, true},
		{"open at login off", func(f *fakeDaemon, a *app) {
			activateService(f)
			a.loginOn = false
		}, true},
		{"already on", func(f *fakeDaemon, _ *app) {
			activateService(f)
			f.status.Settings.Power = true
		}, true},
		{"no active config", func(f *fakeDaemon, _ *app) {
			activateService(f)
			f.status.ActiveConfigId = ""
		}, true},
		{"no servers", func(f *fakeDaemon, _ *app) {
			activateService(f)
			f.subs = nil
			f.configs = nil
		}, true},
		{"onboarding", func(f *fakeDaemon, a *app) {
			activateService(f)
			a.onboardingDone = false
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := ukServers()
			a := newTestApp(f)
			resetLaunchConnect(a, tc.on)
			tc.setup(f, a)

			a.applyStatus(f.status)

			if f.called("power on") || f.called("tun") {
				t.Fatalf("unexpected connection: %v", f.calls)
			}
			if !a.launchConnectDone || a.launchConnectWaiting {
				t.Fatalf("launch decision done=%v waiting=%v, want done", a.launchConnectDone, a.launchConnectWaiting)
			}
		})
	}
}

// A Launch decision deferred by a busy action fires once the action clears, without
// losing the once-only guarantee.
func TestConnectOnLaunchDefersWhileBusy(t *testing.T) {
	cases := []struct {
		name  string
		set   func(*app)
		clear func(*app)
	}{
		{"service action", func(a *app) { a.serviceBusy = true }, func(a *app) { a.serviceBusy = false }},
		{"update", func(a *app) { a.updates.state.phase = updateDownloading }, func(a *app) { a.updates.state.phase = updateIdle }},
		{"update attach", func(a *app) { a.updates.state.attaching = true }, func(a *app) { a.updates.state.attaching = false }},
		{"restart", func(a *app) { a.updates.state.restarting = true }, func(a *app) { a.updates.state.restarting = false }},
		{"lists not loaded", func(a *app) { a.listsLoaded = false }, func(a *app) { a.listsLoaded = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := ukServers()
			activateService(f)
			a := newTestApp(f)
			resetLaunchConnect(a, true)
			a.listsLoaded = true
			tc.set(a)

			a.maybeConnectOnLaunch()
			if f.called("power on") {
				t.Fatalf("connected while %s was busy: %v", tc.name, f.calls)
			}
			if a.launchConnectDone || !a.launchConnectWaiting {
				t.Fatalf("done=%v waiting=%v, want deferred", a.launchConnectDone, a.launchConnectWaiting)
			}

			tc.clear(a)
			a.refreshUI()
			if got := f.count("power on"); got != 1 {
				t.Fatalf("power on calls = %d, want 1 (calls: %v)", got, f.calls)
			}
			if !a.launchConnectDone || a.launchConnectWaiting {
				t.Fatalf("done=%v waiting=%v, want completed", a.launchConnectDone, a.launchConnectWaiting)
			}
		})
	}
}

// Removing the service cancels a pending launch decision before the asynchronous
// service-state refresh can disable the setting.
func TestRemovingServiceCancelsPendingLaunchConnect(t *testing.T) {
	oldRemove, oldWait := removeServiceFn, daemonPortWait
	t.Cleanup(func() { removeServiceFn, daemonPortWait = oldRemove, oldWait })

	f := ukServers()
	activateService(f)
	a := newTestApp(f)
	a.binary = "masir"
	resetLaunchConnect(a, true)
	a.listsLoaded = true

	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	removeServiceFn = func(string) error { return nil }
	daemonPortWait = func() error { return nil }

	a.removeDaemonService()
	if !a.serviceBusy || len(work) != 1 {
		t.Fatalf("removal busy=%v queued=%d, want busy with one worker", a.serviceBusy, len(work))
	}
	a.maybeConnectOnLaunch()
	if !a.launchConnectWaiting {
		t.Fatal("launch decision did not wait for the service removal")
	}

	work[0]()
	if a.connectOnLaunchEnabled() {
		t.Fatal("removing the service left Connect on Launch on")
	}
	if f.called("power on") || f.called("tun") {
		t.Fatalf("removing the service still started a connection: %v", f.calls)
	}
	if a.serviceBusy {
		t.Fatal("the app stayed busy after the removal finished")
	}
}

// A stale Open at Login read must not undo a newer manual change or clear the
// Connect on Launch choice made after it.
func TestStaleLoginRefreshDoesNotClearConnectOnLaunch(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.loginChecked, a.loginOn = true, false

	oldOpen, oldSet := openAtLogin, setOpenAtLogin
	t.Cleanup(func() { openAtLogin, setOpenAtLogin = oldOpen, oldSet })
	openAtLogin = func() bool { return false }
	setOpenAtLogin = func(bool) error { return nil }

	var workers, posts []func()
	a.async = func(fn func()) { workers = append(workers, fn) }
	a.post = func(fn func()) { posts = append(posts, fn) }

	a.refreshLoginState()
	if len(workers) != 1 {
		t.Fatalf("login workers = %d, want 1", len(workers))
	}
	workers[0]() // reads false, then waits to post its result
	if len(posts) != 1 {
		t.Fatalf("login posts = %d, want 1", len(posts))
	}

	a.setLoginEnabled(true)
	a.setConnectOnLaunch(true)
	posts[0]()

	if !a.loginOn || !a.connectOnLaunchEnabled() {
		t.Fatalf("stale login read left loginOn=%v Connect on Launch=%v, want both true", a.loginOn, a.connectOnLaunchEnabled())
	}
}

// A manual connect before the launch check ends the pending decision.
func TestManualPowerCancelsPendingLaunchConnect(t *testing.T) {
	f := ukServers()
	activateService(f)
	a := newTestApp(f)
	resetLaunchConnect(a, true)
	a.listsLoaded = false

	a.setPower(true)
	if got := f.count("power on"); got != 1 {
		t.Fatalf("manual power on calls = %d, want 1", got)
	}

	// The status that arrives afterwards must not send a second power-on.
	a.applyStatus(f.status)
	if got := f.count("power on"); got != 1 {
		t.Fatalf("power on calls after status = %d, want 1 (calls: %v)", got, f.calls)
	}
}

// Toggling the setting on ends a deferred launch decision instead of connecting later.
func TestTogglingConnectOnLaunchDoesNotFirePendingLaunch(t *testing.T) {
	f := ukServers()
	activateService(f)
	a := newTestApp(f)
	resetLaunchConnect(a, false)
	a.listsLoaded = true
	a.serviceBusy = true

	a.maybeConnectOnLaunch()
	if !a.launchConnectWaiting {
		t.Fatal("expected the launch decision to wait")
	}
	a.setConnectOnLaunch(true)
	a.serviceBusy = false
	a.refreshUI()
	if f.called("power on") {
		t.Fatalf("toggling Connect on Launch connected this session: %v", f.calls)
	}
	if !a.launchConnectDone || a.launchConnectWaiting {
		t.Fatalf("done=%v waiting=%v, want finished", a.launchConnectDone, a.launchConnectWaiting)
	}
}

// A saved setting connects the next time the app starts with Open at Login on and the
// service installed.
func TestSavedConnectOnLaunchConnectsOnNextLaunch(t *testing.T) {
	f := ukServers()
	activateService(f)
	settingsPath := filepath.Join(t.TempDir(), "gui-settings.json")

	a := newTestApp(f)
	a.guiSettingsFile = settingsPath
	a.setConnectOnLaunch(true)

	// newTestApp prepares the test stubs; build a second app that loads the setting
	// before its first status, as a real launch does.
	b := newApp(f, "")
	b.onboardingDone = true
	b.motion.instant = true
	b.async = func(fn func()) { fn() }
	b.post = func(fn func()) { fn() }
	b.guiSettingsFile = settingsPath
	b.loginChecked, b.loginOn = true, true
	b.loadGUISettings()
	b.refreshUI()
	b.applyStatus(f.status)

	if got := f.count("power on"); got != 1 {
		t.Fatalf("power on calls = %d, want 1 (calls: %v)", got, f.calls)
	}
	if !b.connectOnLaunchEnabled() {
		t.Fatal("loaded setting is off")
	}
}

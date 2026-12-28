package main

import (
	"context"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
)

// A broken daemon makes the watch retry for as long as the app runs, so the backoff
// has to stay bounded: the shift is capped before it can overflow a time.Duration to
// a negative value, which sleep would treat as no wait at all.
func TestDaemonRetryDelayStaysBounded(t *testing.T) {
	want := []time.Duration{
		3 * time.Second,
		6 * time.Second,
		12 * time.Second,
		24 * time.Second,
		30 * time.Second,
	}
	for i, w := range want {
		if got := retryDelay(i + 1); got != w {
			t.Errorf("retryDelay(%d) = %v, want %v", i+1, got, w)
		}
	}
	for _, failed := range []int{6, 10, 33, 64, 1000, 1 << 20} {
		got := retryDelay(failed)
		if got != 30*time.Second {
			t.Errorf("retryDelay(%d) = %v, want the 30s cap", failed, got)
		}
	}
}

// A service action or update starting after the guard sample must not be followed by
// the watch starting its own daemon. The guard check, service-definition check and
// spawn belong to one lifecycle-owned step.
func TestDaemonStartGuardAndSpawnAreAtomic(t *testing.T) {
	oldStart := startDaemonClient
	t.Cleanup(func() { startDaemonClient = oldStart })

	f := ukServers()
	a := newTestApp(f)
	a.binary = "/opt/masir/masir"
	starts := 0
	startDaemonClient = func(context.Context, string, bool) error {
		starts++
		return nil
	}
	defined := 0
	serviceDefined = func() bool {
		defined++
		if defined == 1 {
			// A main-thread lifecycle transition begins after a busy sample would
			// have been taken, while the service definition is read.
			a.post(func() { a.serviceBusy = true })
		}
		return false
	}
	out := a.startDaemonIfIdle(context.Background())
	if starts != 0 {
		t.Fatalf("started a daemon beside a lifecycle transition: %d starts", starts)
	}
	if out.step != daemonWait || out.err != nil || out.noBinary {
		t.Fatalf("outcome = %+v, want daemonWait", out)
	}
	if a.daemonStartInProgress() {
		t.Fatal("start permission was not released after the wait")
	}
	a.serviceBusy = false
}

// While the watch owns the start permission, lifecycle actions defer until client.Start
// returns instead of racing it.
func TestDaemonStartPermissionDefersLifecycleActions(t *testing.T) {
	oldInstall := installServiceFn
	t.Cleanup(func() { installServiceFn = oldInstall })

	f := ukServers()
	a := newTestApp(f)
	a.binary = "/opt/masir/masir"
	installs := 0
	installServiceFn = func(string) error { installs++; return nil }
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }

	if !a.tryAcquireDaemonStart() {
		t.Fatal("could not acquire an idle daemon start")
	}
	a.installDaemonService()
	a.updates.state.rel = releaseInfo("0.1.0", "v0.2.0")
	a.updates.state.phase = updateAvailable
	a.startUpdate()
	if a.serviceBusy || len(work) != 0 || installs != 0 {
		t.Fatalf("lifecycle action ran during daemon start: busy=%v work=%d installs=%d", a.serviceBusy, len(work), installs)
	}
	if a.updates.state.phase != updateAvailable {
		t.Fatalf("update started during daemon start: phase=%v", a.updates.state.phase)
	}
	a.finishDaemonStart()
	if !a.serviceBusy || len(work) != 1 || installs != 0 {
		t.Fatalf("deferred service action did not start: busy=%v work=%d installs=%d", a.serviceBusy, len(work), installs)
	}
	work[0]()
	if installs != 1 || a.serviceBusy {
		t.Fatalf("service action did not finish: installs=%d busy=%v", installs, a.serviceBusy)
	}
	if a.updates.state.phase != updateAvailable {
		t.Fatalf("update displaced the service action: phase=%v", a.updates.state.phase)
	}
}

// The permission remains effective for the whole client.Start call, including its wait
// for the daemon to answer, not just the decision to call it.
func TestDaemonStartPermissionCoversClientStartOutcome(t *testing.T) {
	oldStart, oldInstall := startDaemonClient, installServiceFn
	t.Cleanup(func() { startDaemonClient, installServiceFn = oldStart, oldInstall })

	f := ukServers()
	a := newTestApp(f)
	a.binary = "/opt/masir/masir"
	installs := 0
	installServiceFn = func(string) error { installs++; return nil }
	serviceDefined = func() bool { return false }
	started, release := make(chan struct{}), make(chan struct{})
	startDaemonClient = func(context.Context, string, bool) error {
		close(started)
		<-release
		return nil
	}
	done := make(chan daemonStartOutcome, 1)
	go func() { done <- a.startDaemonIfIdle(context.Background()) }()
	<-started
	if !a.daemonStartInProgress() {
		t.Fatal("start permission was not held during client.Start")
	}
	a.installDaemonService()
	if a.serviceBusy || installs != 0 {
		t.Fatalf("service action ran during client.Start: busy=%v installs=%d", a.serviceBusy, installs)
	}
	close(release)
	if out := <-done; out.step != daemonStart || out.err != nil {
		t.Fatalf("outcome = %+v, want started", out)
	}
	if installs != 1 || a.serviceBusy {
		t.Fatalf("deferred service action after start: installs=%d busy=%v", installs, a.serviceBusy)
	}
	if a.daemonStartInProgress() {
		t.Fatal("start permission was not released after outcome")
	}
}

// A service start keeps serviceBusy set before the off-main start work begins and
// through waitForRoot and its refresh.
func TestRunServiceActionHoldsBusyThroughWait(t *testing.T) {
	oldAlive, oldStart, oldRead := daemonAlive, startServiceNow, readService
	t.Cleanup(func() {
		daemonAlive, startServiceNow, readService = oldAlive, oldStart, oldRead
	})

	f := ukServers()
	a := newTestApp(f)
	a.binary = "/opt/masir/masir"
	readService = func() service.Info { return service.Info{Installed: true, Running: false, Enabled: true} }
	daemonAlive = func() bool { return false }
	startedBusy := false
	startServiceNow = func(string) error {
		startedBusy = a.serviceBusy
		return nil
	}
	waitBusy := false
	a.d = &serviceWaitProbe{fakeDaemon: f, a: a, busy: &waitBusy}
	if err := a.startDaemon(); err != nil {
		t.Fatal(err)
	}
	if !startedBusy {
		t.Fatal("serviceBusy was not set before startServiceNow")
	}
	if !waitBusy {
		t.Fatal("serviceBusy was cleared before waitForRoot finished")
	}
	if a.serviceBusy {
		t.Fatal("serviceBusy stayed set after the service action finished")
	}
}

type serviceWaitProbe struct {
	*fakeDaemon
	a    *app
	busy *bool
}

func (d *serviceWaitProbe) GetStatus(ctx context.Context, req *pb.GetStatusRequest, opts ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	*d.busy = d.a.serviceBusy
	return d.fakeDaemon.GetStatus(ctx, req, opts...)
}

// A service start does not overlap an update or restart.
func TestRunServiceActionWaitsForUpdates(t *testing.T) {
	oldAlive, oldStart, oldRead := daemonAlive, startServiceNow, readService
	t.Cleanup(func() { daemonAlive, startServiceNow, readService = oldAlive, oldStart, oldRead })

	for name, setup := range map[string]func(*app){
		"update busy": func(a *app) { a.updates.state.phase = updateDownloading },
		"restarting":  func(a *app) { a.updates.state.restarting = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := ukServers()
			a := newTestApp(f)
			a.binary = "/opt/masir/masir"
			readService = func() service.Info { return service.Info{Installed: true, Running: false, Enabled: true} }
			daemonAlive = func() bool { return false }
			calls := 0
			startServiceNow = func(string) error { calls++; return nil }
			setup(a)
			if err := a.startDaemon(); err == nil {
				t.Fatal("service action ran while an update was active")
			}
			if calls != 0 || a.serviceBusy {
				t.Fatalf("calls=%d busy=%v", calls, a.serviceBusy)
			}
		})
	}
}

// Settings' service actions are blocked while an update or restart is active.
func TestServiceActionsRespectUpdateLifecycle(t *testing.T) {
	oldInstall, oldRemove, oldWait := installServiceFn, removeServiceFn, daemonPortWait
	t.Cleanup(func() { installServiceFn, removeServiceFn, daemonPortWait = oldInstall, oldRemove, oldWait })
	for name, setup := range map[string]func(*app){
		"update busy": func(a *app) { a.updates.state.phase = updateDownloading },
		"restarting":  func(a *app) { a.updates.state.restarting = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := ukServers()
			a := newTestApp(f)
			a.binary = "/opt/masir/masir"
			var work []func()
			a.async = func(fn func()) { work = append(work, fn) }
			installs, removes, waits := 0, 0, 0
			installServiceFn = func(string) error { installs++; return nil }
			removeServiceFn = func(string) error { removes++; return nil }
			daemonPortWait = func() error { waits++; return nil }
			setup(a)
			a.installDaemonService()
			a.startDaemonService()
			a.removeDaemonService()
			if len(work) != 0 || installs+removes+waits != 0 || a.serviceBusy {
				t.Fatalf("service actions ran during %s: work=%d installs=%d removes=%d waits=%d busy=%v", name, len(work), installs, removes, waits, a.serviceBusy)
			}
		})
	}
}

// A daemon that can't start leaves the reason on the page: a toast is gone in six seconds,
// and nobody may have been looking.
func TestAFailedDaemonStartStaysOnThePage(t *testing.T) {
	a := newTestApp(ukServers())
	var height float32
	a.onHeight = func(h float32) { height = h }
	tt := tester(a)
	a.setUnreachable()
	tt.Frame()
	if !tt.HasText("Starting…") {
		t.Fatalf("while starting: %q", tt.Texts())
	}
	const why = "This app ships no masir executable. Install Masir again."
	for range 3 { // the watch keeps trying
		a.startFailed(why)
		tt.Advance(20 * time.Second)
	}
	if !tt.HasText("Couldn't start Masir") || !tt.HasText(why) || tt.HasText("Starting…") {
		t.Fatalf("a minute later: %q", tt.Texts())
	}
	if _, _, _, pulse := a.statusText(); pulse || a.trayFooterState().state != "Couldn't start Masir" {
		t.Fatalf("pulse=%v tray=%q", pulse, a.trayFooterState().state)
	}
	if len(a.notices) != 0 { // the page says it
		t.Fatalf("notices %q", a.notices)
	}
	settled := func() {
		t.Helper()
		if abs32(height-a.mainHeight) > 0.5 {
			t.Fatalf("window %.1f, content %.1f", height, a.mainHeight)
		}
	}
	settled()
	with := height

	a.applyStatus(a.status)
	tt.Advance(time.Second)
	if tt.HasText("Couldn't start Masir") || tt.HasText(why) || height >= with {
		t.Fatalf("after a status: %q, height %.1f", tt.Texts(), height)
	}
	settled()

	// Gone again: a new start is under way, and the old failure isn't its.
	a.setUnreachable()
	tt.Frame()
	if !tt.HasText("Starting…") {
		t.Fatalf("restarting: %q", tt.Texts())
	}
}

// Someone on another page doesn't see the main one, so they are told once.
func TestAFailedDaemonStartIsToldOnceOnOtherPages(t *testing.T) {
	a := newTestApp(ukServers())
	a.setUnreachable()
	a.openPage(settingsPath)
	a.startFailed("Restart the app and try again.")
	if len(a.notices) != 1 {
		t.Fatalf("notices %q", a.notices)
	}
	a.dropNotice(a.notices[0])
	a.startFailed("Restart the app and try again.")
	if len(a.notices) != 0 {
		t.Fatal("told again")
	}
}

// The watch reports a real failure, and none while the start isn't its to make.
func TestOnlyARealStartFailureIsKept(t *testing.T) {
	oldStart := startDaemonClient
	t.Cleanup(func() { startDaemonClient = oldStart })
	for _, tc := range []struct {
		name  string
		setup func(*app)
		want  bool
	}{
		{"no binary", func(a *app) { a.binary = "" }, true},
		{"start fails", func(a *app) {}, true},
		{"service action", func(a *app) { a.serviceBusy = true }, false},
		{"update", func(a *app) { a.updates.state.phase = updateInstalling }, false},
		{"service installed", func(a *app) { serviceDefined = func() bool { return true } }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(ukServers())
			a.setUnreachable()
			a.binary = "/opt/masir/masir"
			startDaemonClient = func(context.Context, string, bool) error { return errFake }
			tc.setup(a)
			a.noteStart(a.startDaemonIfIdle(context.Background()))
			if (a.startError != "") != tc.want {
				t.Fatalf("startError = %q", a.startError)
			}
		})
	}
}

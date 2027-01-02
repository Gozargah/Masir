package main

import (
	"context"
	"errors"
	"sync"
	"time"

	coreanalytics "github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo"
	"google.golang.org/grpc"
)

// powerGrace is how long a power choice may take before the header says what it waits for.
const powerGrace = 500 * time.Millisecond

// powerSlowAfter schedules that; tests replace it.
var powerSlowAfter = func(d time.Duration, fn func()) { time.AfterFunc(d, fn) }

func (a *app) setPower(on bool) { a.setPowerThen(on, nil, nil) }

// setPowerThen changes the connection state and runs success on the UI
// completion path only if this request still owns the pending choice when the
// daemon accepts it.
//
// The switch never waits for the daemon. A choice made while an earlier one is still
// being applied replaces it, and goes out when the earlier call returns.
func (a *app) setPowerThen(on bool, success func(), failed func(title string, err error)) {
	// A manual choice, including the tray and the switch, ends any pending launch
	// decision: Connect on Launch must never act on top of it.
	a.launchConnectDone = true
	a.launchConnectWaiting = false
	if a.updateBlocksPower() {
		a.warnPower("Wait for the update to finish")
		return
	}
	if a.serviceBusy {
		return
	}
	if on && a.selectionGone() && a.fallback() != pb.Fallback_FALLBACK_DIRECT {
		// The daemon would connect to its copy of a server the person no longer has.
		if a.open != sectionServers {
			a.toggle(sectionServers)
		}
		a.warnPower("Select a server to connect")
		return
	}
	a.connection.checked = false
	a.connection.generation++
	a.stopFastest() // it was looking for the connection as it stood
	a.busy = map[bool]string{true: "Connecting…", false: "Disconnecting…"}[on]
	token := a.pend.power.set(on)
	a.powerSlow = false
	powerSlowAfter(powerGrace, func() {
		a.postUI(func() {
			if a.pend.power.gen == token && a.pend.power.inFlight() {
				a.powerSlow = true
				a.syncTrayMenu()
			}
		})
	})
	a.powerDone, a.powerFailed = success, failed
	a.syncTrayMenu()
	if !a.powerSending {
		a.powerSending = true
		a.sendPower()
	}
}

// warnPower says why a power choice was not taken, where the person made it: the tray's
// menu has no toasts.
func (a *app) warnPower(message string) {
	if a.isPanelHidden() {
		showTrayNotification(message)
		return
	}
	a.notifyWarning(message)
}

// sendPower sends the person's latest choice, one call at a time, until the daemon has
// answered for the last one they made. An answer to an older choice is not theirs any
// more: neither its error nor its success is shown.
func (a *app) sendPower() {
	on, token := a.pend.power.v, a.pend.power.gen
	a.async(func() {
		err := a.power(on)
		a.postUI(func() {
			if a.powerClosed.Load() {
				return // the quit's Off is the last word, and nobody is left to tell
			}
			if a.pend.power.gen != token && (err != nil || a.pend.power.v != on) {
				a.sendPower()
				return
			}
			success, failed := a.powerDone, a.powerFailed
			a.busy, a.powerSending, a.powerDone, a.powerFailed = "", false, nil, nil
			if err != nil {
				a.pend.power.revert()
			} else {
				a.pend.power.done()
				if success != nil {
					success()
				}
			}
			a.syncTrayMenu()
			if err != nil {
				title := "Couldn't connect"
				if !on {
					title = "Couldn't disconnect"
				}
				a.fail(title, err)
				if failed != nil {
					failed(title, err)
				}
			}
		})
	})
}

// maybeConnectOnLaunch makes the one-shot decision for this process: when the person
// chose Connect on Launch, Open at Login is on, the background service is installed, the
// lists have loaded, and the action isn't busy, reconnect to the daemon's remembered
// server. A busy action defers the decision; every other outcome ends it for this launch.
func (a *app) maybeConnectOnLaunch() {
	if a.launchConnectDone {
		return
	}
	st := a.status
	if st == nil || !a.reachable {
		return
	}
	if !a.onboardingDone || a.onboardingDemo {
		a.launchConnectDone = true
		return
	}
	if !a.listsLoaded || a.busy != "" || a.serviceBusy || a.busyUpdate() || a.updates.state.restarting || a.updates.state.attaching {
		a.launchConnectWaiting = true
		return
	}
	// Open at Login is checked off the main thread and can enable Connect on Launch
	// when the service is installed; wait for that answer before deciding.
	if st.GetServiceInstalled() && !a.loginChecked && !a.loginUnknown {
		a.launchConnectWaiting = true
		return
	}
	a.launchConnectWaiting = false
	a.launchConnectDone = true
	if !a.connectOnLaunch || a.wantsOn() {
		return
	}
	// The setting is saved only while Open at Login is on, and turned off when that is seen
	// off, so it holds when the system doesn't say.
	if !a.connectOnLaunchAvailable() && !(a.loginUnknown && a.serviceReady()) {
		return
	}
	if st.GetActiveConfigId() == "" || a.selectionGone() || len(a.subscriptions.servers) == 0 {
		return
	}
	a.setPower(true)
}

// The socket check and the permission-prompting commands, replaceable in tests so they
// never touch the machine they run on.
var (
	daemonAlive       = client.Alive
	startDaemonClient = client.Start
	startRootDaemon   = elevateDaemon
	startServiceNow   = startService
)

// errQuitting ends a power change that had not reached the daemon when the app quit.
var errQuitting = errors.New("masir is quitting")

func (a *app) power(on bool) error {
	if on && !a.connectable() {
		if err := a.startDaemon(); err != nil {
			return err
		}
	}
	// Nothing below needs the main thread, which a quit holds while it waits for this.
	a.powerRPC.Lock()
	defer a.powerRPC.Unlock()
	ctx, cancel := rpc()
	defer cancel()
	if a.powerClosed.Load() {
		return errQuitting
	}
	if on {
		// Both default routes use TUN so per-app and other routing rules apply.
		// Check TUN before turning power on, so a refusal doesn't leave power on.
		if _, err := a.d.SetTunEnabled(ctx, &pb.SetTunEnabledRequest{Enabled: true}); err != nil {
			return err
		}
		if a.powerClosed.Load() {
			return errQuitting
		}
	}
	if _, err := a.d.SetPower(ctx, &pb.SetPowerRequest{On: on}); err != nil {
		return err
	}
	return nil
}

// disconnectOnQuit turns masir off as `masir disconnect` does when the app is really
// going away. Hiding the window in the tray is not a quit, and an update's relaunch is
// not one either: the app comes back, so neither turns masir off.
func (a *app) disconnectOnQuit() {
	a.stopFastest() // nothing may be selected behind a quit
	if !a.disconnectQuit {
		return
	}
	// A development build leaves masir as it is: the next `go run` or
	// `mygo dev` should find the daemon it was using, not a stopped one.
	// Packaged builds (mygo build sets production) still disconnect.
	if mygo.IsDev() {
		return
	}
	if a.updates.state.relaunching || !a.wantsOn() && !a.switchOn() && !a.powerSending {
		return
	}
	// Off has to be the last thing the daemon hears. From here no other change is sent, and
	// one already on its way is let through first. One still starting the daemon isn't
	// waited for: that can need this thread, and it will find the door closed.
	a.powerClosed.Store(true)
	sent := make(chan struct{})
	go func() {
		a.powerRPC.Lock()
		defer a.powerRPC.Unlock()
		close(sent)
	}()
	select {
	case <-sent:
	case <-time.After(quitTimeout):
	}
	// Only power, so Always-on Proxy keeps its port up. A daemon failure here must not
	// hold the quit (it may already be gone). One that a power change is starting right now
	// gets that long to answer: it comes up with the power it saved, which can be on.
	ctx, cancel := context.WithTimeout(context.Background(), quitTimeout)
	defer cancel()
	if _, err := a.d.SetPower(ctx, &pb.SetPowerRequest{On: false}, grpc.WaitForReady(a.powerSending)); err != nil {
		recordFailure("Disconnect on quit", err.Error())
	}
}

func (a *app) privileged() bool { return a.status != nil && a.status.Privileged }

// connectable reports whether a privileged daemon answers right now. The socket check
// catches a daemon that stopped since the last status; the status itself is main-thread
// only, hence the hop.
func (a *app) connectable() bool {
	if !daemonAlive() {
		return false
	}
	var ok bool
	a.post(func() { ok = a.privileged() })
	return ok
}

// startDaemon brings up a privileged daemon to connect through. An installed service is
// the supervisor, so it is started (asking for permission) instead of a second,
// unsupervised daemon. Without a service, this session gets a root daemon that takes over
// from the one running as the user.
func (a *app) startDaemon() error {
	if readService().Installed {
		// Ask the service manager rather than trust its cached state: the service may
		// have stopped a moment ago, and a kickstart is harmless when it is up.
		if !daemonAlive() {
			return a.runServiceAction()
		}
		return a.runServiceWait()
	}
	return a.becomePrivileged()
}

// runServiceAction starts the installed service and waits for its privileged daemon,
// keeping the watch from starting one of its own and updates from touching the service
// until the whole action has settled.
func (a *app) runServiceAction() error {
	return a.withServiceBusy(func() error {
		if err := startServiceNow(a.daemonPath()); err != nil {
			return err
		}
		return a.waitForRoot("the background service didn't start with root permission")
	})
}

// runServiceWait waits for an already-running service to answer as root, holding the
// same busy guard for the wait as runServiceAction holds across a start.
func (a *app) runServiceWait() error {
	return a.withServiceBusy(func() error {
		return a.waitForRoot("the background service didn't start with root permission")
	})
}

// withServiceBusy runs a service start/wait with serviceBusy set synchronously on the
// main thread before fn begins and cleared only after the wait and service refresh. An
// update or another lifecycle action owns the state in the meantime.
func (a *app) withServiceBusy(fn func() error) error {
	var acquired bool
	a.postUI(func() {
		if a.serviceBusy || a.updateBlocksPower() || a.daemonStartInProgress() {
			return
		}
		a.serviceBusy = true
		acquired = true
	})
	if !acquired {
		return errors.New("another Masir action is already in progress")
	}
	err := fn()
	a.postUI(func() {
		a.serviceChecked = time.Time{}
		a.refreshServiceState()
		a.serviceBusy = false
	})
	return err
}

// becomePrivileged restarts the daemon as root for this session (see elevate), and waits
// for it to take over.
func (a *app) becomePrivileged() error {
	if err := startRootDaemon(a.daemonPath()); err != nil {
		return err
	}
	return a.waitForRoot(rootStartFailure(sessionLogPath))
}

// rootStartFailure says where the daemon's own words are, on systems that keep them.
func rootStartFailure(log string) string {
	msg := "the daemon didn't start with root permission"
	if log != "" {
		msg += "; see " + log
	}
	return msg
}

// waitForRoot waits until the daemon answers and reports that it runs as root.
func (a *app) waitForRoot(failure string) error {
	return client.WaitFor(context.Background(), func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		res, err := a.d.GetStatus(ctx, &pb.GetStatusRequest{}, grpc.WaitForReady(true))
		return err == nil && res.Status.Privileged
	}, 30*time.Second, failure)
}

// ---- daemon lifecycle ownership ----
//
// The daemon watch asks the main thread for permission to start a daemon before it
// calls client.Start. The permission stays held until that call returns, and every
// main-thread lifecycle transition (service install/start/remove, update start/restart)
// either observes the busy state before asking for permission or defers behind an
// active start. This makes the guard check and the spawn one serialized step with
// respect to lifecycle changes without blocking the UI thread inside client.Start.

type daemonLifecycle struct {
	starting bool
	pending  []func()
}

var (
	daemonLifecycleMu sync.Mutex
	daemonLifecycles  sync.Map // map[*app]*daemonLifecycle
)

func lifecycleFor(a *app) *daemonLifecycle {
	if v, ok := daemonLifecycles.Load(a); ok {
		return v.(*daemonLifecycle)
	}
	st := &daemonLifecycle{}
	actual, _ := daemonLifecycles.LoadOrStore(a, st)
	return actual.(*daemonLifecycle)
}

// daemonStartInProgress reports whether the watch holds permission to start a daemon.
// The permission covers the whole client.Start call, including its wait for the daemon
// to answer.
func (a *app) daemonStartInProgress() bool {
	daemonLifecycleMu.Lock()
	defer daemonLifecycleMu.Unlock()
	return lifecycleFor(a).starting
}

// tryAcquireDaemonStart is called on the main thread. It atomically checks the update
// and service guards and marks the watch's start as in flight.
func (a *app) tryAcquireDaemonStart() bool {
	daemonLifecycleMu.Lock()
	defer daemonLifecycleMu.Unlock()
	st := lifecycleFor(a)
	if st.starting || a.busyUpdate() || a.updates.state.restarting || a.serviceBusy {
		return false
	}
	st.starting = true
	return true
}

// finishDaemonStart releases the watch's start permission and runs lifecycle actions
// that arrived meanwhile, in click order.
func (a *app) finishDaemonStart() {
	daemonLifecycleMu.Lock()
	st := lifecycleFor(a)
	st.starting = false
	pending := st.pending
	st.pending = nil
	daemonLifecycleMu.Unlock()
	for _, fn := range pending {
		fn()
	}
}

// readyForLifecycle gates a main-thread lifecycle transition. If the watch is starting
// a daemon, retry is deferred until that start settles and false is returned; otherwise
// the caller may perform its transition now.
func (a *app) readyForLifecycle(retry func()) bool {
	daemonLifecycleMu.Lock()
	defer daemonLifecycleMu.Unlock()
	st := lifecycleFor(a)
	if st.starting {
		if retry != nil {
			st.pending = append(st.pending, retry)
		}
		return false
	}
	return true
}

// ---- the daemon's lifecycle ----

// daemonStep is what the daemon watch does when nothing answers.
type daemonStep int

const (
	// daemonWait: an update or a service action is in flight. Its daemon is expected to
	// be down for a moment, and starting another would race it for the socket.
	daemonWait daemonStep = iota
	// daemonLeaveToService: a service definition exists. It is the supervisor, not this
	// app, so the daemon is left to it; connecting starts a stopped service.
	daemonLeaveToService
	// daemonStart: no service and no daemon, so the app starts one.
	daemonStart
)

// daemonStep answers the watch from another goroutine. The update and service state is
// main-thread only, so the question is asked there and the answer carried back; the
// service definition is read where it stands, so no OS query runs in a frame.
func (a *app) daemonStep() daemonStep {
	var busy bool
	a.post(func() {
		busy = a.busyUpdate() || a.updates.state.restarting || a.serviceBusy || a.daemonStartInProgress()
	})
	switch {
	case busy:
		return daemonWait
	case serviceDefined():
		return daemonLeaveToService
	}
	return daemonStart
}

// daemonStartOutcome is what one guarded watch attempt produced.
type daemonStartOutcome struct {
	step     daemonStep
	noBinary bool
	err      error
}

// startDaemonIfIdle performs the watch's guard check, service-definition check and
// client.Start as one lifecycle-owned operation. Once permission is acquired on the
// main thread, lifecycle transitions defer until client.Start has returned, so no
// service action or update can begin between the guard being sampled and the daemon
// being started.
func (a *app) startDaemonIfIdle(ctx context.Context) daemonStartOutcome {
	if serviceDefined() {
		return daemonStartOutcome{step: daemonLeaveToService}
	}
	var acquired bool
	a.post(func() { acquired = a.tryAcquireDaemonStart() })
	if !acquired {
		return daemonStartOutcome{step: daemonWait}
	}
	defer a.post(a.finishDaemonStart)

	// Reading the definition again while the permission is held closes the race with
	// a service that was installed between the first check and the permission request.
	if serviceDefined() {
		return daemonStartOutcome{step: daemonLeaveToService}
	}
	var bin string
	var busy bool
	a.post(func() {
		if a.busyUpdate() || a.updates.state.restarting || a.serviceBusy {
			busy = true
			return
		}
		bin = a.binary
	})
	if busy {
		return daemonStartOutcome{step: daemonWait}
	}
	if bin == "" {
		return daemonStartOutcome{noBinary: true}
	}
	// Normal mode, not idle: the daemon honors the saved power and tunnel
	// settings, so an app restart doesn't silently turn masir off.
	if err := startDaemonClient(ctx, bin, false); err != nil {
		return daemonStartOutcome{err: err}
	}
	return daemonStartOutcome{step: daemonStart}
}

// startFailed keeps why the app couldn't start a daemon, for the main page to show until
// one answers. The page is where the person looks; anywhere else they are told once.
func (a *app) startFailed(why string) {
	first := !a.startFailedTold
	a.startFailedTold = true
	if first && (a.path != mainPath || !a.onboardingDone) {
		a.actionError("Couldn't start Masir", why)
	}
	if a.startError == why {
		return
	}
	a.startError = why
	a.refreshStatus()
	a.syncTrayMenu()
}

// noteStart takes what one attempt of the watch came to. Waiting for an update isn't a
// failure, and a daemon left to its service is no longer this app's to start.
func (a *app) noteStart(out daemonStartOutcome) {
	switch {
	case out.noBinary:
		a.startFailed("This app ships no masir executable. Install Masir again.")
	case out.err != nil:
		a.startFailed(reportError("Start daemon", out.err, "restart the app and try again"))
	case out.step == daemonLeaveToService:
		a.clearStartError()
	}
}

func (a *app) clearStartError() {
	a.startFailedTold = false
	if a.startError == "" {
		return
	}
	a.startError = ""
	a.refreshStatus()
}

// watch keeps a status stream open for as long as ctx lives: it starts the daemon when
// none answers, and dials again when the daemon goes away or is replaced (an update, or
// a root daemon taking over).
func (a *app) watch(ctx context.Context) {
	var failed int // consecutive failed starts
	for ctx.Err() == nil {
		if !client.Alive() {
			a.post(a.setUnreachable)
			out := a.startDaemonIfIdle(ctx)
			a.post(func() { a.noteStart(out) })
			if out.err == nil && !out.noBinary && out.step == daemonWait {
				// An update or a service action is restarting the daemon. Starting
				// another one here would race it for the socket, and an idle start
				// would look like the person turned masir off.
				sleep(ctx, time.Second)
				continue
			}
			if out.err == nil && out.step == daemonLeaveToService {
				// A service exists: it is the supervisor, not this app. Starting a
				// second, unsupervised daemon would fight it for the socket.
				sleep(ctx, 3*time.Second)
				continue
			}
			if out.noBinary {
				sleep(ctx, 5*time.Second)
				continue
			}
			if err := out.err; err != nil {
				if dir, e := paths.ConfigDir(); e == nil {
					coreanalytics.StartupFailure(dir, version, "gui", "daemon_start", err)
				}
				// Start fails as soon as the daemon does, so back off rather than spawn
				// a broken daemon every three seconds.
				failed++
				sleep(ctx, retryDelay(failed))
				continue
			}
			failed = 0
		}
		stream, err := a.d.WatchStatus(ctx, &pb.WatchStatusRequest{}, grpc.WaitForReady(true))
		if err != nil {
			sleep(ctx, time.Second)
			continue
		}
		for {
			res, err := stream.Recv()
			if err != nil {
				break
			}
			a.post(func() {
				previous, _ := a.activeProbeTarget()
				a.applyStatus(res.Status)
				if current, ok := a.activeProbeTarget(); ok && current != previous {
					a.refreshActiveLatency(ctx)
				}
			})
		}
		a.post(a.setUnreachable)
		sleep(ctx, time.Second)
	}
}

// retryDelay is how long the watch waits after failed consecutive daemon starts:
// 3s, 6s, 12s, 24s, then 30s from the fifth failure on. The exponent is capped
// before the shift, so the delay can never overflow to a negative duration (which
// would turn the backoff into a zero-delay respawn loop).
func retryDelay(failed int) time.Duration {
	return min(3*time.Second<<min(failed-1, 4), 30*time.Second)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

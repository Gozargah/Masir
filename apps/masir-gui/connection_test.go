package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
)

type featureDaemon struct {
	*fakeDaemon
	tun                   []bool
	tunErr                error
	probes                []string
	probeErr              error
	internetErr, proxyErr error
	refreshErr            error
	alterErr, removeErr   error
	edited                *pb.AlterSubscriptionRequest
	removed               string
}

func (f *featureDaemon) SetTunEnabled(_ context.Context, r *pb.SetTunEnabledRequest, _ ...grpc.CallOption) (*pb.SetTunEnabledResponse, error) {
	f.tun = append(f.tun, r.Enabled)
	return &pb.SetTunEnabledResponse{}, f.tunErr
}
func (f *featureDaemon) TestLatency(_ context.Context, r *pb.TestLatencyRequest, _ ...grpc.CallOption) (*pb.TestLatencyResponse, error) {
	f.probes = append(f.probes, r.XrayConfigJson)
	err := f.probeErr
	if err == nil {
		if strings.Contains(r.XrayConfigJson, "freedom") {
			err = f.internetErr
		} else {
			err = f.proxyErr
		}
	}
	return &pb.TestLatencyResponse{LatencyMs: 42}, err
}

func TestSingleRoutingControlAndCompactActions(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	for _, want := range []string{"Tunnel", "Direct", "Traffic uses the tunnel unless a rule matches.", "Test connection", "Subscriptions"} {
		if !tt.HasText(want) {
			t.Errorf("missing %q: %q", want, tt.Texts())
		}
	}
	for _, text := range []string{"Proxy only", "Default route", "Tunnel: Off", "Daemon uptime:"} {
		if tt.HasText(text) {
			t.Errorf("unexpected %q", text)
		}
	}
	if err := tt.Click("Direct"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Traffic goes direct unless a rule matches.") {
		t.Fatal("direct caption missing")
	}
}

func TestBothDefaultRoutesConnectWithTunnel(t *testing.T) {
	for _, route := range []pb.Fallback{pb.Fallback_FALLBACK_PROXY, pb.Fallback_FALLBACK_DIRECT} {
		f := &featureDaemon{fakeDaemon: ukServers()}
		f.status.Settings.Fallback = route
		a := newTestApp(f.fakeDaemon)
		a.d = f
		a.refreshUI()
		a.setPower(true)
		if len(f.tun) != 1 || !f.tun[0] || !f.called("power on") {
			t.Fatalf("route=%v tun=%v calls=%v", route, f.tun, f.calls)
		}
	}
}

func TestTunnelRefusalDoesNotTurnPowerOn(t *testing.T) {
	f := &featureDaemon{fakeDaemon: ukServers(), tunErr: errors.New("tunnel failed")}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.setPower(true)
	if f.called("power on") {
		t.Fatal("power enabled after tunnel refusal")
	}
	if tester(a).HasText("Use proxy only") {
		t.Fatal("proxy-only option returned")
	}
}

func TestDisconnectPreservesTunnelChoice(t *testing.T) {
	f := &featureDaemon{fakeDaemon: ukServers()}
	f.status.Settings.Tun = true
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.setPower(false)
	if len(f.tun) != 0 || !f.called("power off") {
		t.Fatalf("tun=%v calls=%v", f.tun, f.calls)
	}
}

func TestConnectionHealthIncludesAllActiveWarnings(t *testing.T) {
	f := ukServers()
	f.subs[0].Usage = &pb.Usage{ExpireAtMs: 1, TotalBytes: 100, UploadBytes: 40, DownloadBytes: 60}
	a := newTestApp(f)
	if got := a.connectionHealth(time.Now()); len(got) != 2 {
		t.Fatalf("warnings=%v", got)
	}
	a.status.ActiveSubscriptionId = "other"
	a.refreshUI()
	if got := a.connectionHealth(time.Now()); len(got) != 0 {
		t.Fatalf("unrelated subscription warning: %v", got)
	}
}

func TestConnectionProbesActualListenerAndReportsRPCFailure(t *testing.T) {
	f := &featureDaemon{fakeDaemon: ukServers()}
	f.status.ProxyRunning = true
	f.status.ProxyAddress = "0.0.0.0:7890"
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.testConnection()
	if len(f.probes) != 2 {
		t.Fatalf("probes=%v", f.probes)
	}
	if !strings.Contains(f.probes[0], "freedom") || !strings.Contains(f.probes[1], "127.0.0.1") || !strings.Contains(f.probes[1], "socks") {
		t.Fatalf("probes=%v", f.probes)
	}
	for _, p := range f.probes {
		if !json.Valid([]byte(p)) {
			t.Fatal("invalid probe config")
		}
	}
	f.probeErr = errors.New("offline")
	a.testConnection()
	if a.connection.testing || a.connection.internetOK || a.connection.proxyOK {
		t.Fatalf("state=%+v", a.connection)
	}
}

func TestConnectWaitsDuringAnUpdate(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.updates.state.phase = updateDownloading
	a.refreshUI()
	a.setPower(true)
	if f.called("power on") || f.called("tun") {
		t.Fatal("connection changed during update")
	}
}

// A paused or downloaded update waits for the person for as long as they like, so the
// switch keeps working. One at work refuses the click and says why.
func TestPowerSwitchDuringAnUpdate(t *testing.T) {
	for _, tc := range []struct {
		phase updatePhase
		works bool
	}{
		{updatePaused, true}, {updateAppPaused, true}, {updateReady, true},
		{updateStarting, false}, {updateDownloading, false}, {updateAppDownloading, false},
		{updateVerifying, false}, {updateInstalling, false}, {updateAppInstalling, false},
		{updateAuthorizing, false}, {updateRestarting, false},
	} {
		f := ukServers()
		a := newTestApp(f)
		a.updates.state.phase = tc.phase
		tt := tester(a)
		for range 2 {
			if err := tt.Click("Connect"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if tc.works {
				break
			}
		}
		if f.called("power on") != tc.works {
			t.Errorf("phase %v: calls %v", tc.phase, f.calls)
		}
		if tc.works && len(a.notices) != 0 || !tc.works && (len(a.notices) != 1 || !tt.HasText("Wait for the update to finish")) {
			t.Errorf("phase %v: notices %v, screen %q", tc.phase, a.notices, tt.Texts())
		}
		if a.switchOn() != tc.works {
			t.Errorf("phase %v: the switch stands at %v", tc.phase, a.switchOn())
		}

		// From the tray nobody sees a toast.
		var told []string
		showTrayNotification = func(s string) { told = append(told, s) }
		a.notices, a.noticeByID = nil, nil
		a.panelHidden = func() bool { return true }
		a.setPower(true)
		if tc.works && len(told) != 0 || !tc.works && (len(told) != 1 || len(a.notices) != 0) {
			t.Errorf("phase %v: the tray said %v, notices %v", tc.phase, told, a.notices)
		}
	}
}

// Masir turned off while a download waits must not be missed by the install: it would wait
// for a tunnel nobody wants and call the update failed.
func TestInstallExpectsTheTunnelAsThePersonLeftIt(t *testing.T) {
	f, a := connectedApp()
	f.status.TunRunning = true
	a.applyStatus(f.status)
	a.updates.state.phase, a.updates.state.tunWasOn = updatePaused, true
	a.setPower(false) // the status still says the tunnel runs
	a.resumeUpdate()
	if a.updates.state.tunWasOn {
		t.Fatal("the resumed update waits for a tunnel that was turned off")
	}
}

// resumeDaemon can refuse a resume, as the daemon does when something else resumed first.
type resumeDaemon struct {
	*fakeDaemon
	err error
}

func (f *resumeDaemon) ResumeUpdate(ctx context.Context, r *pb.ResumeUpdateRequest, _ ...grpc.CallOption) (*pb.ResumeUpdateResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.fakeDaemon.ResumeUpdate(ctx, r)
}

// `masir update resume` continues a paused update without the button, and the switch works
// until the daemon says that the update goes on.
func TestAResumedUpdateExpectsTheTunnelAsItIsThen(t *testing.T) {
	old := daemonWaitTimeout
	daemonWaitTimeout = time.Millisecond
	t.Cleanup(func() { daemonWaitTimeout = old })
	job := func(state pb.UpdateState) *pb.UpdateJob {
		return &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: state, Version: "0.2.0"}
	}
	for name, resume := range map[string]func(a *app, f *resumeDaemon){
		"from the command line": func(a *app, _ *resumeDaemon) {
			a.setPower(false)
		},
		"turned off right after Resume": func(a *app, _ *resumeDaemon) {
			release := held(a)
			a.resumeUpdate()
			a.setPower(false)
			release()
		},
		"resumed twice": func(a *app, f *resumeDaemon) {
			f.err = errFake
			release := held(a)
			a.resumeUpdate()
			a.setPower(false)
			release()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := connectedApp()
			d := &resumeDaemon{fakeDaemon: f}
			a.d = d
			f.status.TunRunning = true
			a.applyStatus(f.status)
			a.updates.state.tunWasOn = true
			a.updates.state.watchCancel = func() {}
			a.applyJob(job(pb.UpdateState_UPDATE_STATE_PAUSED))
			f.updateJob = job(pb.UpdateState_UPDATE_STATE_DOWNLOADING)

			resume(a, d)
			a.async = func(fn func()) { fn() }
			a.applyJob(f.updateJob) // the watch says so too
			a.applyJob(job(pb.UpdateState_UPDATE_STATE_RESTARTING))
			f.status = &pb.Status{Version: "0.2.0"} // back, and off as they left it
			a.daemonWatchEnded()
			if a.updates.state.phase == updateFailed {
				t.Fatalf("the update waited for a tunnel that was turned off: %s", a.updates.state.err)
			}
		})
	}
}

// Connect counts from the click too, or nobody checks that the tunnel they just asked for
// comes back.
func TestInstallExpectsATunnelThatIsBeingTurnedOn(t *testing.T) {
	t.Run("resume", func(t *testing.T) {
		a := newTestApp(ukServers())
		a.updates.state.phase = updatePaused
		a.setPower(true) // the status still says nothing runs
		a.resumeUpdate()
		if !a.updates.state.tunWasOn {
			t.Fatal("the resumed update doesn't expect the tunnel that was turned on")
		}
	})
	t.Run("install", func(t *testing.T) {
		a, _, _ := packageApp(t, blockPackageDeb)
		a.startUpdate()
		if a.updates.state.phase != updateReady {
			t.Fatalf("phase %v, want ready", a.updates.state.phase)
		}
		a.setPower(true)
		a.confirmInstall()
		if !a.updates.state.tunWasOn {
			t.Fatal("the install doesn't expect the tunnel that was turned on")
		}
	})
}

// The same holds for an update that starts: the click on the switch a moment before it is
// what the person expects afterwards, and the status hasn't caught up with it yet.
func TestAnUpdateThatStartsExpectsTheTunnelAsClicked(t *testing.T) {
	for name, tc := range map[string]struct{ running, click bool }{
		"turned off just before": {true, false},
		"turned on just before":  {false, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := connectedApp()
			f.status.TunRunning = tc.running
			a.applyStatus(f.status)
			release := held(a)
			defer release()
			a.setPower(tc.click)
			a.startDaemonUpdate()
			if a.updates.state.phase != updateStarting {
				t.Fatalf("phase %v: the update didn't start", a.updates.state.phase)
			}
			if a.updates.state.tunWasOn != tc.click {
				t.Fatalf("the update expects the tunnel on = %v after a click for %v", a.updates.state.tunWasOn, tc.click)
			}
		})
	}
}

func TestConnectionIndicatorOutcomes(t *testing.T) {
	a := newTestApp(ukServers())
	for _, tc := range []struct {
		internet, proxy, tested bool
		want                    string
	}{
		{true, true, true, "Internet & proxy are working"},
		{true, false, true, "Internet works · Proxy failed"},
		{false, true, true, "Proxy works · Internet failed"},
		{false, false, true, "Connection check failed"},
		{true, false, false, "Internet is working"},
	} {
		a.connection = connectionState{checked: true, internetOK: tc.internet, proxyOK: tc.proxy, proxyTested: tc.tested, identity: a.connectionIdentity()}
		a.refreshUI()
		text, _ := a.connectionMessage()
		if text != tc.want {
			t.Fatalf("got %q want %q", text, tc.want)
		}
	}
}

func TestHeaderChecksConnectionWithoutExtraStatusLine(t *testing.T) {
	f := &featureDaemon{fakeDaemon: ukServers()}
	f.status.Settings.Power = true
	f.status.XrayRunning = true
	f.status.ProxyRunning = true
	f.status.ProxyAddress = "127.0.0.1:7890"
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	tt := tester(a)
	if err := tt.Click("Test connection"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Connected") || !a.connection.checked || !a.connection.proxyOK {
		t.Fatalf("check failed: %q", tt.Texts())
	}
	f.probeErr = errors.New("offline")
	if err := tt.Click("Test connection"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Connection issue") {
		t.Fatalf("missing issue status: %q", tt.Texts())
	}
	if tt.HasText("42 ms") || tt.HasText("Internet: 42 ms") {
		t.Fatal("connection timing shown")
	}
}

// Without a connection the status is only a status: nothing would show what a check found.
func TestStatusTakesAClickOnlyWhileConnected(t *testing.T) {
	click := func(a *app) {
		tt := tester(a)
		box, ok := tt.Find("Test connection")
		if !ok {
			t.Fatal("no status")
		}
		tt.ClickAt(box.Center())
	}
	a := newTestApp(ukServers())
	held(a)
	click(a)
	if a.connection.testing {
		t.Fatal("a click on Disconnected started a check nobody sees")
	}
	_, a = connectedApp()
	held(a)
	click(a)
	if !a.connection.testing {
		t.Fatal("a click on Connected started no check")
	}
}

func TestConnectionResultIsDiscardedAfterDisconnect(t *testing.T) {
	f := &featureDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	release := held(a)
	a.testConnection()
	a.setUnreachable()
	release()
	if a.connection.checked || a.connection.testing {
		t.Fatalf("stale result survived: %+v", a.connection)
	}
}

func TestHeaderClickChecksBothPathsAndShowsEachOutcome(t *testing.T) {
	for _, tc := range []struct {
		name            string
		internet, proxy bool
		title, subtitle string
	}{
		{"healthy", true, true, "Connected", "Internet OK · Proxy OK"},
		{"proxy failure", true, false, "Connection issue", "Internet OK · Proxy failed"},
		{"internet failure", false, true, "Connection issue", "Internet failed · Proxy OK"},
		{"both fail", false, false, "Connection issue", "Internet failed · Proxy failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &featureDaemon{fakeDaemon: ukServers()}
			f.status.Settings.Power = true
			f.status.XrayRunning = true
			f.status.ProxyRunning = true
			f.status.ProxyAddress = "127.0.0.1:7890"
			if !tc.internet {
				f.internetErr = errors.New("no internet")
			}
			if !tc.proxy {
				f.proxyErr = errors.New("proxy unavailable")
			}
			a := newTestApp(f.fakeDaemon)
			a.d = f
			a.refreshUI()
			tt := tester(a)
			if err := tt.Click("Test connection"); err != nil {
				t.Fatal(err)
			}
			if len(f.probes) != 2 {
				t.Fatalf("expected two separate probes, got %d", len(f.probes))
			}
			if !tt.HasText(tc.title) || !tt.HasText(tc.subtitle) {
				t.Fatalf("wrong result: %q", tt.Texts())
			}
			if bounds, ok := tt.Find(tc.subtitle); !ok || bounds.W < 100 || bounds.X+bounds.W > panelWidth-65 {
				t.Fatalf("connection result clipped: %+v", bounds)
			}
		})
	}
}

// Both probes work without the tunnel's DNS, so only a lookup of its own finds it broken.
func TestConnectionCheckFindsNamesThatFailInTheTunnel(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		tun, resolves            bool
		internetErr, proxyErr    error
		title, subtitle, message string
	}{
		{"names fail", true, false, nil, nil, "Connection issue", "Host names don't resolve", "The proxy works, but host names don't resolve"},
		{"names and internet fail", true, false, errFake, nil, "Connection issue", "Host names don't resolve", "The proxy works, but host names don't resolve"},
		{"the proxy is the cause", true, false, nil, errFake, "Connection issue", "Internet OK · Proxy failed", "Internet works · Proxy failed"},
		{"names resolve", true, true, nil, nil, "Connected", "Internet OK · Proxy OK", "Internet & proxy are working"},
		{"no tunnel", false, false, nil, nil, "Connected", "Internet OK · Proxy OK", "Internet & proxy are working"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &featureDaemon{fakeDaemon: ukServers(), internetErr: tc.internetErr, proxyErr: tc.proxyErr}
			f.status.Settings.Power = true
			f.status.XrayRunning, f.status.TunRunning = true, tc.tun
			f.status.ProxyRunning, f.status.ProxyAddress = true, "127.0.0.1:7890"
			a := newTestApp(f.fakeDaemon)
			namesResolve = func(context.Context) bool { return tc.resolves }
			a.d = f
			a.refreshUI()
			release := held(a)
			tt := tester(a)
			if err := tt.Click("Test connection"); err != nil {
				t.Fatal(err)
			}
			if !a.connection.testing || a.connection.checked {
				t.Fatal("the check ran in the frame")
			}
			release()
			tt.Frame()
			if !tt.HasText(tc.title) || !tt.HasText(tc.subtitle) {
				t.Fatalf("wrong result: %q", tt.Texts())
			}
			// A line that is too long keeps the width it has and ends in dots.
			alone := newTestUI(func() {
				ui.Row().Children(func() { label(tc.subtitle, sizeCaption, 14, 400, a.palette.text) })
			}, 900, 60)
			alone.Frame()
			want, _ := alone.Find(tc.subtitle)
			if got, ok := tt.Find(tc.subtitle); !ok || want.W < 50 || got.W < want.W {
				t.Fatalf("%q needs %v, has %v", tc.subtitle, want.W, got.W)
			}
			if message, healthy := a.connectionMessage(); message != tc.message || healthy != (tc.title == "Connected") {
				t.Fatalf("message %q, healthy %v", message, healthy)
			}
		})
	}
}

func TestMissingProxyCannotReportAHealthyConnectedState(t *testing.T) {
	f := &featureDaemon{fakeDaemon: ukServers()}
	f.status.Settings.Power = true
	f.status.XrayRunning = true
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.testConnection()
	title, subtitle, _, _ := a.statusText()
	if title != "Connection issue" || subtitle != "Internet OK · Proxy unavailable" {
		t.Fatalf("title=%q subtitle=%q", title, subtitle)
	}
	if len(f.probes) != 1 || a.connection.proxyOK {
		t.Fatal("reported a proxy result without a listener")
	}
}

func TestHeaderResultReturnsToLiveSession(t *testing.T) {
	for _, healthy := range []bool{true, false} {
		a := newTestApp(ukServers())
		a.status.Settings.Power, a.status.XrayRunning = true, true
		a.refreshUI()
		now := time.Now()
		a.since = now.Add(-83 * time.Second)
		a.refreshUI()
		hold := 3 * time.Second
		if !healthy {
			hold = 5 * time.Second
		}
		a.connection = connectionState{checked: true, internetOK: true, proxyOK: healthy, proxyTested: true, identity: a.connectionIdentity(), resultUntil: now.Add(hold)}
		a.refreshUI()
		_, subtitle, _, _ := a.statusTextAt(now)
		if subtitle != a.connectionResult() {
			t.Fatalf("result missing: %q", subtitle)
		}
		title, subtitle, _, _ := a.statusTextAt(now.Add(hold))
		if subtitle != sessionClock(83*time.Second+hold) {
			t.Fatalf("did not restore advancing session: %q", subtitle)
		}
		if !healthy && title != "Connection issue" {
			t.Fatal("failed check lost its warning")
		}
		a.connection.testing = true
		a.refreshUI()
		title, subtitle, _, _ = a.statusTextAt(now)
		if title != "Connected" || subtitle != "Checking connection…" {
			t.Fatalf("checking changed connection state: %q / %q", title, subtitle)
		}
	}
}

func TestSessionClock(t *testing.T) {
	for _, tc := range []struct {
		elapsed time.Duration
		want    string
	}{
		{-time.Second, "00:00:00"},
		{time.Second, "00:00:01"},
		{83 * time.Second, "00:01:23"},
		{25*time.Hour + 2*time.Minute + 3*time.Second, "25:02:03"},
	} {
		if got := sessionClock(tc.elapsed); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

// The scheduler must restore the timer without a click or a daemon event.
func TestHeaderResultExpiresWithoutInput(t *testing.T) {
	a := newTestApp(ukServers())
	a.status.Settings.Power, a.status.XrayRunning = true, true
	a.refreshUI()
	initialized := false
	tt := newTestUI(func() {
		c := ui.Current()
		a.palette = paletteFor()
		a.refreshUI()
		if !initialized {
			initialized = true
			a.since = c.Now().Add(-83 * time.Second)
			a.refreshUI()
			a.connection = connectionState{checked: true, internetOK: true, proxyOK: true, proxyTested: true, identity: a.connectionIdentity(), resultUntil: c.Now().Add(3 * time.Second)}
			a.refreshUI()
		}
		a.header(a.palette)
	}, panelWidth, 60)
	tt.Frame()
	tt.Advance(2 * time.Second)
	if !tt.HasText("Internet OK · Proxy OK") {
		t.Fatal("result disappeared too soon")
	}
	tt.Advance(2 * time.Second)
	if !tt.HasText("00:01:27") {
		t.Fatalf("timer did not return on its own: %v", tt.Texts())
	}
	tt.Advance(time.Second)
	if !tt.HasText("00:01:28") {
		t.Fatalf("timer stopped ticking: %v", tt.Texts())
	}
}

// The raised background of the default-route control slides between the two
// options instead of jumping with the label.
func TestModeIndicatorSlidesBetweenTunnelAndDirect(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	a.motion.mode = spring{x: a.modeIndex(), target: a.modeIndex()}
	tt := tester(a)
	tt.Resize(float32(panelWidth), 900)
	tt.Frame()
	step := func() bool {
		moved := false
		for i := 0; i < 60; i++ {
			tt.Advance(8 * time.Millisecond)
			tt.Frame()
			x := a.motion.mode.x
			if x > 0.01 && x < 0.99 {
				moved = true
			}
			if x == 1 || x == 0 {
				break
			}
		}
		return moved
	}
	if err := tt.Click("Direct"); err != nil {
		t.Fatal(err)
	}
	if !step() {
		t.Fatalf("the mode background jumped to Direct at %v", a.motion.mode.x)
	}
	if a.motion.mode.x != 1 {
		t.Fatalf("the mode background rested at %v, want Direct", a.motion.mode.x)
	}
	if err := tt.Click("Tunnel"); err != nil {
		t.Fatal(err)
	}
	if !step() {
		t.Fatalf("the mode background jumped back to Tunnel at %v", a.motion.mode.x)
	}
	if a.motion.mode.x != 0 {
		t.Fatalf("the mode background rested at %v, want Tunnel", a.motion.mode.x)
	}
}

// A mode change that arrives only in the status stream must still start the
// frame loop, or the label moves while the pill stays on the old option.
func TestModeIndicatorFollowsAStatusOnlyChange(t *testing.T) {
	a := newTestApp(ukServers())
	a.motion.instant = false
	a.motion.mode = spring{}
	tt := tester(a)
	tt.Resize(float32(panelWidth), 900)
	tt.Frame()
	a.status.Settings.Fallback = pb.Fallback_FALLBACK_DIRECT
	a.refreshStatus()
	for i := 0; i < 80; i++ {
		tt.Advance(8 * time.Millisecond)
		tt.Frame()
		if a.motion.mode.x == 1 {
			return
		}
	}
	t.Fatalf("the mode pill stayed at %v after a status-only change", a.motion.mode.x)
}

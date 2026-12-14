package main

import (
	"context"
	"flag"
	"log"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"

	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// MyGo needs the main goroutine. Only the explicit preview flag replaces the
// test runner, and none of this code is linked into the desktop app.
var previewOnboarding = flag.Bool("preview-onboarding", false, "open the isolated first-run walkthrough")

// TestMain runs the real panel against an in-memory daemon, so the first-run
// walkthrough can be seen without a service, a subscription or a fresh user
// account. `make preview-onboarding` passes the flag.
func TestMain(m *testing.M) {
	flag.Parse()
	if !*previewOnboarding {
		os.Exit(m.Run())
	}

	// Its own name: no single-instance lock, tray, cache or app data of the
	// installed Masir is touched while this runs.
	mygo.App.SetName("MasirSmoke")
	mygo.App.OnWindowAllClosed(mygo.App.Quit)
	mygo.App.WhenReady(func() {
		s := &shell{open: true, lastHeight: onboardingHeight}
		s.win = mygo.NewWindow(mygo.WindowOptions{
			Title:             "Masir · First-run preview",
			Width:             panelWidth,
			Height:            s.lastHeight,
			UseContentSize:    true,
			DisableResize:     true,
			DisableMaximize:   true,
			DisableFullScreen: true,
			Content:           ui.View(onboardingPreviewView(s)),
		})
		s.win.Focus()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// Stop at the end of onboarding so the preview can't reach system settings
// (including service removal). Replay starts with an entirely new fake daemon.
func onboardingPreviewView(s *shell) func() {
	start := func() *app {
		a := newOnboardingPreview()
		s.a = a
		a.onHeight = s.setHeight
		a.frameSize = true
		a.askedHeight = a.heightForOpen()
		s.setHeight(a.askedHeight)
		return a
	}
	current := ui.NewSignal(start())
	pages[0].build = func(_ *app, p palette) {
		ui.Column().Style(style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(10)).Children(func() {
			label("Preview complete", 20, 25, 600, p.text)
			label("Nothing was saved to Masir.", sizeBody, 18, 400, p.muted)
			thinButton("preview-restart", "Restart preview", true, false, false, p).OnClick(func() {
				current.Set(start())
			})
		})
	}
	return func() { ui.DynamicOn(current.Get, (*app).view) }
}

// There is no status stream to acknowledge changes in the preview.
type previewDaemon struct{ *fakeDaemon }

func (d previewDaemon) UpdateSettings(_ context.Context, r *pb.UpdateSettingsRequest, _ ...grpc.CallOption) (*pb.UpdateSettingsResponse, error) {
	if r.Analytics != nil {
		d.status.Settings.Analytics = r.GetAnalytics()
	}
	return &pb.UpdateSettingsResponse{}, nil
}

// newOnboardingPreview is a first launch: no service, no subscriptions and the
// daemon's default settings. Installing the service is simulated in memory.
func newOnboardingPreview() *app {
	f := &fakeDaemon{
		status: &pb.Status{Revision: 1, Settings: &pb.Settings{Analytics: true, RulesEnabled: true, Fallback: pb.Fallback_FALLBACK_PROXY}},
		// No update job: WatchUpdate returns an ended stream, not a nil one.
		updateStream: &fakeUpdateStream{},
	}
	clipboard := readClipboard
	a := newTestApp(f)
	readClipboard = clipboard
	a.d = previewDaemon{f}
	a.onboardingDone = false
	a.motion.instant = false
	a.binary = "preview"
	var info service.Info
	readService = func() service.Info { return info }
	installServiceFn = func(string) error {
		info = service.Info{Installed: true, Running: true, Enabled: true}
		return nil
	}
	openTerminalIn = func(string) error {
		a.notify("Preview only. No command was run.")
		return nil
	}
	openURL = func(url string) error { return mygo.Shell.OpenExternal(url) }
	a.initFirstRunState()
	a.resetForOpen()
	return a
}

func TestOnboardingPreviewReplay(t *testing.T) {
	main, install, read, terminal, browser := pages[0].build, installServiceFn, readService, openTerminalIn, openURL
	t.Cleanup(func() {
		pages[0].build, installServiceFn, readService, openTerminalIn, openURL = main, install, read, terminal, browser
	})
	s := &shell{}
	tt := newTestUI(onboardingPreviewView(s), panelWidth, onboardingHeight)
	settle := func() {
		tt.Frame()
		tt.Advance(time.Second)
		tt.Advance(time.Second)
	}
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
		settle()
	}
	settle()
	click("Continue")
	click("Install")
	if !tt.HasText("Installed") || !s.a.status.GetServiceRunning() {
		t.Fatalf("simulated service did not start: %q", tt.Texts())
	}
	toggleOnboardingSwitch(t, tt, "Anonymous Analytics")
	if s.a.analyticsOn() {
		t.Fatal("preview did not update analytics")
	}
	click("Add Subscription")
	if s.a.path != addSubscriptionPath {
		t.Fatalf("expected the subscription form, got %q", s.a.path)
	}
	s.a.subURL = "https://example.org/preview"
	s.a.addSubscription()
	settle()
	click("Restart preview")
	if !tt.HasText("Welcome!") || !s.a.analyticsOn() || s.a.status.GetServiceInstalled() || len(s.a.subscriptions.subscriptions) != 0 {
		t.Fatalf("replay did not reset the preview: %q", tt.Texts())
	}
	click("Skip")
	if !tt.HasText("Restart preview") {
		t.Fatalf("skipping escaped the preview: %q", tt.Texts())
	}
}

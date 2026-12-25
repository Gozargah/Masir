package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/invitation"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func toggleOnboardingSwitch(t *testing.T, tt *ui.Tester, title string) {
	t.Helper()
	r, ok := tt.Find(title)
	if !ok {
		t.Fatalf("could not find %q in %q", title, tt.Texts())
	}
	tt.ClickAt(ui.Point{X: panelWidth - 32, Y: r.Y + r.H/2})
	tt.Advance(300 * time.Millisecond)
}

func TestFreshInstallOpensOnboardingAtRestHeight(t *testing.T) {
	a := newTestApp(ukServers())
	a.onboardingDone = false
	a.initFirstRunState()
	a.resetForOpen()

	if a.path != onboardingPath || a.router.Path() != string(onboardingPath) {
		t.Fatalf("path=%q router=%q, want %q", a.path, a.router.Path(), onboardingPath)
	}
	if a.motion.page.x != 1 || a.motion.page.target != 1 {
		t.Fatalf("page spring = %+v, want {x:1 target:1}", a.motion.page)
	}
	if got := a.heightForOpen(); got != onboardingHeight {
		t.Fatalf("heightForOpen = %v, want %v", got, onboardingHeight)
	}

	a.askedHeight = a.heightForOpen()
	var asked []float32
	a.onHeight = func(h float32) { asked = append(asked, h) }
	tt := newTestUI(a.view, panelWidth, onboardingHeight)
	tt.Frame()
	tt.Frame()
	if len(asked) != 0 {
		t.Fatalf("first onboarding frame requested resize %v, want none", asked)
	}
	if next, ok := tt.Find("Continue"); !ok || next.H != 26 {
		t.Fatalf("expected compact Continue button, got %v", next)
	}
	for _, title := range []string{"Subscriptions", "Advanced routing", "Open source"} {
		if !tt.HasText(title) {
			t.Fatalf("missing feature %q", title)
		}
	}
	if !tt.HasExactText("Masir") || !tt.HasExactText("Welcome!") || tt.HasText("Anonymous Analytics") || tt.HasText("Prefer the terminal?") || tt.HasText("masir --help") {
		t.Fatalf("missing onboarding welcome content: %q", tt.Texts())
	}
}

func TestOnboardingAlignment(t *testing.T) {
	f := ukServers()
	f.configs = nil
	f.subs = nil
	a := newTestApp(f)
	a.onboardingDone = false
	a.resetForOpen()
	tt := newTestUI(a.view, panelWidth, onboardingHeight)
	tt.Frame()
	tt.Frame()
	rect := func(title string) ui.Rect {
		r, ok := tt.Find(title)
		if !ok {
			t.Fatalf("missing %s", title)
		}
		return r
	}
	intro, skip, next := rect("Welcome!"), rect("Skip"), rect("Continue")
	if intro.X != skip.X || next.Y != skip.Y || next.H != skip.H || panelWidth-next.X-next.W != intro.X || onboardingHeight-next.Y-next.H != intro.X {
		t.Fatalf("welcome margins: title=%v skip=%v next=%v", intro, skip, next)
	}
	if err := tt.Click("Continue"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	back, add := rect("Back"), rect("Add Config")
	if back.X != intro.X || back.Y != next.Y || add.Y != next.Y || add.X+add.W != next.X+next.W {
		t.Fatalf("setup footer: back=%v add=%v", back, add)
	}
	copyButton, terminal, install := rect("Copy command"), rect("Open in Terminal"), rect("Install")
	if copyButton.Y != terminal.Y || copyButton.H != terminal.H || terminal.X+terminal.W != install.X+install.W {
		t.Fatalf("setup buttons: copy=%v terminal=%v install=%v", copyButton, terminal, install)
	}
	// The service action sits under the reason for it, at the card's width.
	service, hint := rect("Background Service"), rect("For the best experience, install once to skip repeated Tunnel permission prompts.")
	if install.X != service.X || install.X+install.W != hint.X+hint.W || install.Y < hint.Y+hint.H {
		t.Fatalf("service action: card=%v hint=%v install=%v", service, hint, install)
	}
}

func TestOnboardingWelcomeLinks(t *testing.T) {
	a := newTestApp(ukServers())
	a.onboardingDone = false
	a.resetForOpen()
	tt := newTestUI(a.view, panelWidth, onboardingHeight)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Closing this panel keeps you connected") || !tt.HasText("Quitting disconnects you by default") || !tt.HasText("full support for Xray routing rules") || !tt.HasExactText("Open source") {
		t.Fatal(tt.Texts())
	}
	old := openURL
	t.Cleanup(func() { openURL = old })
	var opened string
	openURL = func(url string) error { opened = url; return nil }
	for _, link := range []struct{ title, url string }{
		{"Create your first rule ↗", repoURL + "#routing-rules"},
		{"GitHub ↗", repoURL},
		{"Issues ↗", repoURL + "/issues"},
	} {
		if err := tt.Click(link.title); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if opened != link.url || a.starHistory.Starred || a.onboardingDone || a.onboardingStep != 0 || a.starHistory.Offers != 0 {
			t.Fatalf("%s opened %q or changed welcome state", link.title, opened)
		}
	}
	if err := tt.Click("Continue"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasExactText("Welcome!") || tt.HasExactText("Open source") || tt.HasText("GitHub ↗") || tt.HasText("Issues ↗") {
		t.Fatal(tt.Texts())
	}
}

func TestOnboardingHeaderStaysPutDuringNavigation(t *testing.T) {
	a := newTestApp(ukServers())
	a.onboardingDone = false
	a.motion.instant = false
	a.resetForOpen()
	tt := newTestUI(a.view, panelWidth, onboardingHeight)
	tt.Frame()
	tt.Advance(time.Second)
	brand, hasBrand := tt.Find("Masir")
	progress, hasProgress := tt.Find("Setup progress")
	if !hasBrand || !hasProgress || brand.X < 46 || progress.X < panelWidth/2 {
		t.Fatalf("header brand=%v progress=%v", brand, progress)
	}
	// Sample the logo beside the name and the two ends of the step indicator.
	// Compare frames of this transition, independent of the current theme.
	y := int(progress.Y + progress.H/2)
	logoX := int(brand.X) - 20
	left, right := int(progress.X)+2, int(progress.X+progress.W)-3
	before := tt.Image()
	logo := before.RGBAAt(logoX, y)
	active := before.RGBAAt(left, y)
	inactive := before.RGBAAt(right, y)
	if active == inactive {
		t.Fatal("first step is not distinguished")
	}
	for _, nav := range []struct {
		button, content string
		activeX         int
	}{
		{"Continue", "Background Service", right}, {"Back", "Subscriptions", left},
	} {
		if err := tt.Click(nav.button); err != nil {
			t.Fatal(err)
		}
		var startX float32
		for _, d := range []time.Duration{0, 50 * time.Millisecond, pageMotionDuration} {
			tt.Advance(d)
			name, _ := tt.Find("Masir")
			dots, _ := tt.Find("Setup progress")
			frame := tt.Image()
			if name != brand || dots != progress || frame.RGBAAt(logoX, y) != logo {
				t.Fatalf("%s after %v: header changed or faded: name=%v progress=%v", nav.button, d, name, dots)
			}
			color := frame.RGBAAt(nav.activeX, y)
			if d == 50*time.Millisecond && (color == active || color == inactive) {
				t.Fatalf("%s: progress snapped instead of animating: %v", nav.button, color)
			}
			if d == pageMotionDuration && color != active {
				t.Fatalf("%s: progress did not settle: %v", nav.button, color)
			}
			content, ok := tt.Find(nav.content)
			if !ok {
				t.Fatalf("missing slide after %s: %v", nav.button, tt.Texts())
			}
			if d == 0 {
				startX = content.X
			}
			if d == pageMotionDuration && ((nav.button == "Continue" && startX <= content.X) || (nav.button == "Back" && startX >= content.X)) {
				t.Fatalf("%s entered from the wrong side: x went from %v to %v", nav.button, startX, content.X)
			}
		}
	}
}

func TestExistingInstallSkipsOnboarding(t *testing.T) {
	a := newTestApp(ukServers())
	a.onboardingDone = false
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.cliFile = filepath.Join(filepath.Dir(a.guiSettingsFile), "cli-install")
	if err := os.WriteFile(a.cliFile, []byte("done"), 0600); err != nil {
		t.Fatal(err)
	}
	a.initFirstRunState()
	a.resetForOpen()
	if !a.onboardingDone || a.path != mainPath || a.showStarPrompt() {
		t.Fatal("existing install must open directly on the disconnected main page")
	}
	b := newTestApp(ukServers())
	b.onboardingDone = false
	b.guiSettingsFile = a.guiSettingsFile
	b.loadGUISettings()
	if !b.onboardingDone {
		t.Fatal("existing install was not remembered")
	}
}

func TestOnboardingAnalyticsToggleOnlineAndOffline(t *testing.T) {
	t.Run("online opt-out never marks notice", func(t *testing.T) {
		f := ukServers()
		f.status.Settings.Analytics = true
		a := newTestApp(f)
		a.onboardingDone = false

		marked := 0
		markNoticeShown = func() { marked++ }
		t.Cleanup(func() { markNoticeShown = func() {} })

		a.onboardingStep = onboardingStepCount - 1
		a.resetForOpen()
		tt := newTestUI(a.view, panelWidth, onboardingHeight)
		tt.Frame()
		tt.Frame()

		toggleOnboardingSwitch(t, tt, "Anonymous Analytics")
		if !f.called("analytics off") || a.analyticsOn() {
			t.Fatalf("expected analytics off RPC; calls=%v on=%v", f.calls, a.analyticsOn())
		}

		if err := tt.Click("Skip"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if marked != 0 {
			t.Fatalf("markNoticeShown called %d times after opting out, want 0", marked)
		}
	})

	t.Run("offline opt-out queues and flushes without marking", func(t *testing.T) {
		f := ukServers()
		a := newTestApp(f)
		a.onboardingDone = false
		a.reachable = false
		a.status = nil

		marked := 0
		markNoticeShown = func() { marked++ }
		t.Cleanup(func() { markNoticeShown = func() {} })

		a.onboardingStep = onboardingStepCount - 1
		a.resetForOpen()
		tt := newTestUI(a.view, panelWidth, onboardingHeight)
		tt.Frame()
		tt.Frame()

		toggleOnboardingSwitch(t, tt, "Anonymous Analytics")
		if len(a.notices) != 0 {
			t.Fatalf("unexpected error toast while offline: %v", a.notices)
		}
		if a.pendingAnalytics == nil || *a.pendingAnalytics || a.analyticsOn() {
			t.Fatalf("expected pendingAnalytics=false, got %v (on=%v)", a.pendingAnalytics, a.analyticsOn())
		}
		if err := tt.Click("Skip"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if marked != 0 {
			t.Fatalf("markNoticeShown called %d times while opted out offline, want 0", marked)
		}

		a.applyStatus(f.status)
		if !f.called("analytics off") {
			t.Fatalf("queued analytics opt-out did not flush on connect: %v", f.calls)
		}
		if a.pendingAnalytics != nil {
			t.Fatal("pendingAnalytics was not cleared after flush")
		}
	})

	t.Run("analytics kept on marks notice once", func(t *testing.T) {
		f := ukServers()
		f.status.Settings.Analytics = true
		a := newTestApp(f)
		a.onboardingDone = false

		marked := 0
		markNoticeShown = func() { marked++ }
		noticeShown = func() bool { return false }
		t.Cleanup(func() { markNoticeShown = func() {} })

		a.onboardingStep = onboardingStepCount - 1
		a.resetForOpen()
		tt := newTestUI(a.view, panelWidth, onboardingHeight)
		tt.Frame()
		tt.Frame()

		if marked != 0 {
			t.Fatal("marked before finishing")
		}
		if err := tt.Click("Open Masir"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if marked != 1 {
			t.Fatalf("markNoticeShown = %d after finish, want 1", marked)
		}
	})

	t.Run("cli notice already shown skips duplicate mark", func(t *testing.T) {
		f := ukServers()
		a := newTestApp(f)
		a.onboardingDone = false

		marked := 0
		markNoticeShown = func() { marked++ }
		noticeShown = func() bool { return true }
		t.Cleanup(func() {
			markNoticeShown = func() {}
			noticeShown = func() bool { return false }
		})

		a.onboardingStep = onboardingStepCount - 1
		a.resetForOpen()
		tt := newTestUI(a.view, panelWidth, onboardingHeight)
		tt.Frame()
		tt.Frame()

		if !tt.HasText("Anonymous Analytics") {
			t.Fatal(tt.Texts())
		}
		if err := tt.Click("Skip"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if marked != 0 {
			t.Fatalf("markNoticeShown = %d when CLI notice already shown, want 0", marked)
		}
	})
}

func TestOnboardingServiceInstallIsOptional(t *testing.T) {
	a := newTestApp(ukServers())
	a.onboardingDone = false
	a.binary = "test-masir"
	a.onboardingStep = 1
	oldInstall, oldRead := installServiceFn, readService
	t.Cleanup(func() { installServiceFn, readService = oldInstall, oldRead })
	installs := 0
	installServiceFn = func(bin string) error {
		if bin != "test-masir" {
			t.Fatal(bin)
		}
		installs++
		return nil
	}
	readService = func() service.Info { return service.Info{Installed: installs > 0} }
	a.resetForOpen()
	tt := newTestUI(a.view, panelWidth, onboardingHeight)
	tt.Frame()
	tt.Frame()
	if installs != 0 || !tt.HasText("Install") || !tt.HasText("For the best experience") {
		t.Fatal(tt.Texts())
	}
	if err := tt.Click("Install"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if installs != 1 || !tt.HasText("Installed") || !tt.HasText("The service is stopped") || tt.HasText("For the best experience") || !a.status.GetServiceInstalled() || a.onboardingDone {
		t.Fatal(installs, tt.Texts())
	}
	a.status.ServiceRunning = true
	a.refreshStatus()
	tt.Frame()
	if !tt.HasText("You’re all set.") || tt.HasText("For the best experience") {
		t.Fatal(tt.Texts())
	}
}

func TestOnboardingNavigationAndReopenResume(t *testing.T) {
	t.Run("step resume and empty servers opens add subscription", func(t *testing.T) {
		f := ukServers()
		f.subs = nil
		f.configs = nil
		a := newTestApp(f)
		a.onboardingDone = false

		a.resetForOpen()
		tt := newTestUI(a.view, panelWidth, onboardingHeight)
		tt.Frame()
		tt.Frame()

		if err := tt.Click("Continue"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if a.onboardingStep != 1 || !tt.HasText("Background Service") || !tt.HasText("Anonymous Analytics") || !tt.HasText("Set up later") {
			t.Fatalf("step 1 missing expected content: step=%d texts=%q", a.onboardingStep, tt.Texts())
		}

		serviceTitle, _ := tt.Find("Background Service")
		terminal, _ := tt.Find("Prefer the terminal?")
		command, found := tt.Find("masir --help")
		analytics, _ := tt.Find("Anonymous Analytics")
		if !found || !(serviceTitle.Y < terminal.Y && terminal.Y < command.Y && command.Y+command.H < analytics.Y) {
			t.Fatal("expected the terminal command between service setup and analytics")
		}
		// The next step sits at the end of the page, above the fixed footer.
		next, hasNext := tt.Find("Next, add your first subscription to start.")
		if !hasNext || next.Y+next.H > onboardingHeight-onboardingInset-onboardingControl-8 {
			t.Fatalf("setup guidance clipped by the footer: %v", next)
		}
		// The final disclosure must be readable without scrolling past the fixed footer.
		details, hasDetails := tt.Find("What is sent ↗")
		cta, hasCTA := tt.Find("Add Config")
		if !hasDetails || !hasCTA || details.Y+details.H > cta.Y {
			t.Fatalf("analytics details overlap the footer: details=%v CTA=%v", details, cta)
		}

		var opened string
		oldTerminal := openTerminalIn
		t.Cleanup(func() { openTerminalIn = oldTerminal })
		openTerminalIn = func(command string) error { opened = command; return nil }
		for _, action := range []string{"Copy command", "Open in Terminal"} {
			if err := tt.Click(action); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
		}
		if opened != "masir --help" || tt.Clipboard() != opened {
			t.Fatal(opened, tt.Clipboard())
		}
		// Back returns to Step 0, Next returns to Step 1.
		if err := tt.Click("Back"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if a.onboardingStep != 0 || !tt.HasText("Subscriptions") {
			t.Fatalf("expected step 0 after Back: step=%d", a.onboardingStep)
		}
		if err := tt.Click("Continue"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()

		// Reopening popover (resetForOpen) preserves current step.
		a.resetForOpen()
		tt.Frame()
		if a.path != onboardingPath || a.onboardingStep != 1 {
			t.Fatalf("reopen lost onboarding step: path=%q step=%d", a.path, a.onboardingStep)
		}

		if err := tt.Click("Add Config"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if !a.onboardingDone {
			t.Fatal("expected onboardingDone = true")
		}
		if a.path != addSubscriptionPath {
			t.Fatalf("path = %q, want %q", a.path, addSubscriptionPath)
		}
		a.goBack()
		if a.path != mainPath {
			t.Fatalf("Back from Add Config went to %q, want %q", a.path, mainPath)
		}
	})

	t.Run("skip from step 0 opens main page", func(t *testing.T) {
		old := markNoticeShown
		t.Cleanup(func() { markNoticeShown = old })
		a := newTestApp(ukServers())
		a.onboardingDone = false

		markNoticeShown = func() { t.Error("early skip marked analytics") }
		a.resetForOpen()
		tt := newTestUI(a.view, panelWidth, onboardingHeight)
		tt.Frame()
		tt.Frame()

		if err := tt.Click("Skip"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if !a.onboardingDone || a.path != mainPath {
			t.Fatalf("after Skip: done=%v path=%q, want true/%q", a.onboardingDone, a.path, mainPath)
		}
		if a.showStarPrompt() {
			t.Fatal("community prompt before connecting")
		}
	})
}

func TestDeepLinkBypassesOnboarding(t *testing.T) {
	a := newTestApp(ukServers())
	a.onboardingDone = false
	a.resetForOpen()
	if a.path != onboardingPath {
		t.Fatalf("expected onboarding initially, got %q", a.path)
	}
	var pending func()
	a.async = func(fn func()) { pending = fn }
	a.startImportSubscription("https://example.com/sub", "MySub", 60)
	a.addSubscription()
	if a.path != addSubscriptionPath {
		t.Fatalf("deep link path = %q, want %q", a.path, addSubscriptionPath)
	}
	if a.onboardingDone {
		t.Fatal("deep link should not permanently skip onboarding for normal opens")
	}
	if pending == nil {
		t.Fatal("expected subscription import task to be queued")
	}
	pending()
	if a.path != mainPath {
		t.Fatalf("path after deep link import = %q, want %q", a.path, mainPath)
	}
}

func TestInterruptedOnboardingAndOfflineChoiceSurviveQuit(t *testing.T) {
	file := filepath.Join(t.TempDir(), "gui-settings.json")
	launch := func() (*app, *fakeDaemon) {
		f := ukServers()
		f.status.Settings.Analytics = true
		a := newTestApp(f)
		a.reachable, a.status = false, nil
		a.guiSettingsFile = file
		a.initFirstRunState()
		a.resetForOpen()
		return a, f
	}
	a, _ := launch()
	a.flushGUISettings() // quit before seeing the first slide
	b, _ := launch()
	if b.path != onboardingPath || b.onboardingStep != 0 {
		t.Fatal("first quit treated as upgrade")
	}
	b.onboardingNext()
	b.setAnalytics(false)
	b.flushGUISettings()
	c, _ := launch()
	if c.path != onboardingPath || c.onboardingStep != 1 || c.analyticsOn() {
		t.Fatal("lost setup step or pending opt-out")
	}
	c.skipOnboarding()
	c.flushGUISettings()
	d, f := launch()
	if d.path != mainPath || d.analyticsOn() || d.noticeMarked {
		t.Fatal("finished setup lost the opt-out")
	}
	var queued []func()
	d.async = func(fn func()) { queued = append(queued, fn) }
	d.applyStatus(f.status)
	d.flushGUISettings()
	if d.pendingAnalytics == nil || d.analyticsOn() {
		t.Fatal("cleared opt-out before daemon acknowledged it")
	}
	for _, fn := range queued {
		fn()
	}
	if d.pendingAnalytics != nil || !f.called("analytics off") || d.analyticsOn() {
		t.Fatal("daemon did not receive pending opt-out")
	}
	d.flushGUISettings()
	e, _ := launch()
	if e.pendingAnalytics != nil {
		t.Fatal("replaying an acknowledged choice")
	}
}

func TestStarPromptDelaySurvivesRelaunch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		legacyFile string
		delay      time.Duration
	}{
		{"new user", "", 30 * time.Minute},
		{"upgrade with existing settings", "gui-settings.json", 5 * time.Minute},
		{"upgrade with CLI marker", "cli-install", 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.legacyFile != "" {
				if err := os.WriteFile(filepath.Join(dir, tc.legacyFile), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			t.Cleanup(func() { nowTime = time.Now })
			launch := func() *app {
				a := newTestApp(ukServers())
				nowTime = func() time.Time { return now }
				a.guiSettingsFile = filepath.Join(dir, "gui-settings.json")
				a.cliFile = filepath.Join(dir, "cli-install")
				a.initFirstRunState()
				a.latency[serverKey{"s1", "c1"}] = 95
				st := ukServers().status
				st.Settings.Power, st.XrayRunning = true, true
				a.applyStatus(st)
				a.resetForOpen()
				return a
			}
			a := launch()
			if tc.legacyFile == "" {
				a.skipOnboarding()
			}
			now = now.Add(2 * time.Minute)
			a.flushGUISettings()
			b := launch()
			now = now.Add(tc.delay - 2*time.Minute - time.Second)
			b.resetForOpen()
			if b.showStarPrompt() {
				t.Fatalf("invited before %v of healthy use", tc.delay)
			}
			now = now.Add(time.Second)
			b.resetForOpen()
			if !b.showStarPrompt() {
				t.Fatalf("missing invitation after %v of healthy use", tc.delay)
			}
		})
	}
}

func TestStarPromptAfterHealthyUseOnNextOpen(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	file := filepath.Join(t.TempDir(), "gui-settings.json")
	t.Cleanup(func() { nowTime = time.Now })
	launch := func() *app {
		a := newTestApp(ukServers())
		a.latency[serverKey{"s1", "c1"}] = 95
		nowTime = func() time.Time { return now }
		a.guiSettingsFile = file
		a.loadGUISettings()
		return a
	}
	st := ukServers().status
	st.Settings.Power, st.XrayRunning = true, true
	a := launch()
	a.resetForOpen()
	a.applyStatus(st)
	now = now.Add(12 * time.Minute)
	a.setUnreachable()
	now = now.Add(time.Hour)
	a.applyStatus(st)
	now = now.Add(3 * time.Minute)
	a.flushGUISettings()
	now = now.Add(24 * time.Hour)
	b := launch()
	b.applyStatus(st)
	now = now.Add(14 * time.Minute)
	b.resetForOpen()
	tt := tester(b)
	if b.showStarPrompt() || b.starHistory.Offers != 0 {
		t.Fatal("counted disconnected time or time while quit")
	}
	base := b.mainHeight
	now = now.Add(time.Minute)
	b.applyStatus(st)
	tt.Frame()
	if b.showStarPrompt() || b.starHistory.Offers != 0 {
		t.Fatal("showed while panel was already open")
	}
	b.updates.state.phase = updateAvailable
	b.resetForOpen()
	if b.showStarPrompt() {
		t.Fatal("ask alongside update")
	}
	b.updates.state.phase = updateIdle
	st.LastError = "connection failed"
	b.resetForOpen()
	if b.showStarPrompt() {
		t.Fatal("ask alongside error")
	}
	st.LastError = ""
	key := serverKey{"s1", "c1"}
	for _, ms := range []int64{-1, 500, 2048} {
		b.latency[key] = ms
		b.resetForOpen()
		if b.showStarPrompt() {
			t.Fatalf("offered while latency was %d", ms)
		}
	}
	b.latency[key] = 95
	b.resetForOpen()
	openHeight := b.heightForOpen()
	tt = tester(b)
	if !tt.HasExactText("Enjoying Masir?") || !tt.HasText("Star on GitHub ↗") || tt.HasText("Report an issue") || b.starHistory.Offers != 1 {
		t.Fatalf("missing compact invitation: %q", tt.Texts())
	}
	if abs32(openHeight-b.mainHeight) > 0.5 || abs32(b.baseHeight-base) > 0.5 || b.mainHeight <= base {
		t.Fatalf("base=%v saved=%v opening=%v measured=%v", base, b.baseHeight, openHeight, b.mainHeight)
	}
	if !b.starHistory.NextAt.Equal(now.Add(invitation.RetryWait)) {
		t.Fatal("missing cooldown")
	}
	// Close without dismissing. The last measured height still includes the row.
	b.resetForOpen()
	reopened := b.heightForOpen()
	tt = tester(b)
	if tt.HasText("Star on GitHub") || abs32(reopened-b.mainHeight) > 0.5 || abs32(reopened-base) > 0.5 {
		t.Fatalf("reopen jumped from %v to %v (base %v)", reopened, b.mainHeight, base)
	}
	now = now.Add(7*24*time.Hour - time.Second)
	c := launch()
	c.applyStatus(st)
	c.resetForOpen()
	if c.showStarPrompt() {
		t.Fatal("repeated before cooldown")
	}
	now = now.Add(time.Second)
	c.resetForOpen()
	tt = tester(c)
	if !tt.HasText("Star on GitHub") || c.starHistory.Offers != 2 || !c.starHistory.NextAt.IsZero() {
		t.Fatal("missing second and final offer")
	}
	if err := tt.Click("Dismiss"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if c.showStarPrompt() {
		t.Fatal("dismissal did not hide the invitation")
	}
	now = now.Add(60 * 24 * time.Hour)
	d := launch()
	d.applyStatus(st)
	d.resetForOpen()
	if d.showStarPrompt() {
		t.Fatal("more than two offers")
	}
}

func TestStarPromptDemoReplaysWithoutSaving(t *testing.T) {
	a := newTestApp(ukServers())
	a.starPromptDemo = true
	a.onboardingDone = false
	a.starHistory.Offers = invitation.MaxOffers
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	original := openURL
	t.Cleanup(func() { openURL = original })
	var opened string
	openURL = func(url string) error { opened = url; return nil }
	for _, action := range []string{"Dismiss", "Star on GitHub ↗"} {
		a.resetForOpen()
		tt := tester(a)
		if a.path != mainPath || !tt.HasExactText("Enjoying Masir?") {
			t.Fatalf("missing demo invitation: %v", tt.Texts())
		}
		if err := tt.Click(action); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if a.showStarPrompt() || a.starPromptShown || a.starHistory.Starred || a.starHistory.Offers != invitation.MaxOffers || a.onboardingDone || fileExists(a.guiSettingsFile) {
			t.Fatalf("%s did not hide the invitation cleanly", action)
		}
	}
	if opened != repoURL {
		t.Fatalf("opened %q, want %q", opened, repoURL)
	}
}

func TestStarPromptRetiresOnlyAfterOpeningGitHub(t *testing.T) {
	f := ukServers()
	f.status.Settings.Power, f.status.XrayRunning = true, true
	a := newTestApp(f)
	a.starPromptDir = t.TempDir()
	a.latency[serverKey{"s1", "c1"}] = 95
	a.starConnected = a.starPromptDelay()
	a.resetForOpen()
	tt := tester(a)
	old := openURL
	t.Cleanup(func() { openURL = old })
	openURL = func(string) error { return errors.New("browser unavailable") }
	if err := tt.Click("Star on GitHub ↗"); err != nil {
		t.Fatal(err)
	}
	if a.starHistory.Starred || !a.showStarPrompt() {
		t.Fatal("failed browser launch retired the prompt")
	}
	var opened string
	openURL = func(url string) error { opened = url; return nil }
	a.starOnGitHub()
	if !a.starHistory.Starred || a.showStarPrompt() || opened != repoURL {
		t.Fatal("successful handoff did not retire prompt")
	}
	for range 3 {
		if invitation.CLIWin(a.starPromptDir, time.Now().Add(30*24*time.Hour), true) {
			t.Fatal("CLI invitation after successful desktop handoff")
		}
	}
}

func TestManualUpdateCheck(t *testing.T) {
	oldEnabled, oldCheck := appUpdatesEnabled, checkAppUpdate
	t.Cleanup(func() { appUpdatesEnabled, checkAppUpdate = oldEnabled, oldCheck })

	t.Run("up to date", func(t *testing.T) {
		f := ukServers()
		f.release = releaseInfo("0.1.0", "0.1.0")
		a := newTestApp(f)
		appUpdatesEnabled = func() bool { return false }

		a.checkForUpdatesManual()
		if !f.called("check update force") {
			t.Fatalf("expected forced check, calls=%v", f.calls)
		}
		if !a.updates.state.upToDate || len(a.notices) != 0 {
			t.Fatalf("notices = %v", a.notices)
		}
	})

	t.Run("update available", func(t *testing.T) {
		f := ukServers()
		f.release = releaseInfo("0.1.0", "v0.2.0")
		a := newTestApp(f)
		appUpdatesEnabled = func() bool { return true }
		checkAppUpdate = func(context.Context) (*mygo.Update, error) { return &mygo.Update{Version: "0.2.0"}, nil }

		a.checkForUpdatesManual()
		if a.updates.state.phase != updateAvailable {
			t.Fatalf("phase = %v, want updateAvailable", a.updates.state.phase)
		}
		if len(a.notices) != 0 { // the footer's button is the news
			t.Fatalf("notices = %v", a.notices)
		}
	})

	t.Run("dismissed update is offered again by a manual check", func(t *testing.T) {
		f := ukServers()
		rel := releaseInfo("0.1.0", "v0.2.0")
		rel.IgnoredVersion = "v0.2.0"
		f.release = rel
		a := newTestApp(f)
		appUpdatesEnabled = func() bool { return false }

		a.checkForUpdatesManual()
		if a.updates.state.phase != updateAvailable || a.ignored("v0.2.0") {
			t.Fatalf("phase = %v, ignored = %v", a.updates.state.phase, a.ignored("v0.2.0"))
		}
		if len(a.notices) != 0 { // the footer's button is the news
			t.Fatalf("notices = %v", a.notices)
		}
	})

	t.Run("error when checks fail", func(t *testing.T) {
		f := ukServers()
		f.releaseErr = errors.New("network unreachable")
		a := newTestApp(f)
		appUpdatesEnabled = func() bool { return false }

		a.checkForUpdatesManual()
		if len(a.notices) == 0 || !strings.Contains(a.notices[len(a.notices)-1], "Couldn't check for updates") {
			t.Fatalf("notices = %v", a.notices)
		}
	})

	t.Run("a page without the footer gets a notice", func(t *testing.T) {
		f := ukServers()
		f.release = releaseInfo("0.1.0", "0.1.0")
		a := newTestApp(f)
		appUpdatesEnabled = func() bool { return false }
		a.openPage(settingsPath)

		a.checkForUpdatesManual()
		if a.updates.state.upToDate || !slices.Equal(a.notices, []string{"Masir is up to date"}) {
			t.Fatalf("notices = %v", a.notices)
		}
	})

	t.Run("busy update guard", func(t *testing.T) {
		f := ukServers()
		a := newTestApp(f)
		a.updates.state.phase = updateDownloading
		a.checkForUpdatesManual()
		if f.called("check update force") {
			t.Fatalf("manual check ran while busy: %v", f.calls)
		}
		if len(a.notices) != 0 { // the footer shows its progress
			t.Fatalf("notices = %v", a.notices)
		}
	})
}

func TestOnboardingDemoPreservesSavedCompletion(t *testing.T) {
	f := ukServers()
	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "gui-settings.json")

	a := newTestApp(f)
	a.guiSettingsFile = settingsPath
	a.onboardingDone = true
	a.onboardingStep = 0
	a.saveGUISettings()

	// Launching onboarding demo and quitting mid-way must not reset saved state.
	a.startOnboardingDemo()
	if a.onboardingDone || a.path != onboardingPath {
		t.Fatalf("demo did not open onboarding: done=%v path=%q", a.onboardingDone, a.path)
	}
	a.flushGUISettings()

	b := newTestApp(f)
	b.guiSettingsFile = settingsPath
	b.initFirstRunState()
	if !b.onboardingDone {
		t.Fatal("MASIR_DEMO=onboarding clobbered saved onboarding_done")
	}
}

func TestFailedAnalyticsOptOutShowsWarningAndRetries(t *testing.T) {
	oldNow, oldDelay := nowTime, analyticsRetryDelay
	t.Cleanup(func() { nowTime, analyticsRetryDelay = oldNow, oldDelay })
	analyticsRetryDelay = 15 * time.Second

	f := ukServers()
	f.status.Settings.Analytics = true
	f.failSettings = errors.New("disk full")
	a := newTestApp(f)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	nowTime = func() time.Time { return now }
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.openPage(settingsPath)
	tt := tester(a)

	a.setAnalytics(false)
	tt.Frame()
	if !a.analyticsSaveFailed || a.pendingAnalytics == nil || *a.pendingAnalytics {
		t.Fatalf("expected failed pending opt-out, failed=%v pending=%v", a.analyticsSaveFailed, a.pendingAnalytics)
	}
	if !tt.HasText("Not saved to the daemon yet.") || !tt.HasText("Retry") {
		t.Fatal("expected visible pending-analytics warning and Retry action in Settings")
	}

	// Reaching the retry window on a later status retries and clears the warning.
	f.failSettings = nil
	now = now.Add(analyticsRetryDelay)
	a.applyStatus(f.status)
	tt.Frame()
	if a.analyticsSaveFailed || a.pendingAnalytics != nil || a.analyticsOn() {
		t.Fatalf("bounded retry did not apply opt-out: failed=%v pending=%v on=%v", a.analyticsSaveFailed, a.pendingAnalytics, a.analyticsOn())
	}
	if tt.HasText("Not saved to the daemon yet.") {
		t.Fatal("warning remained after opt-out was acknowledged")
	}
}

func TestStarConnectedClampsAtSubscriptionExpiry(t *testing.T) {
	oldNow := nowTime
	t.Cleanup(func() { nowTime = oldNow })
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	f := ukServers()
	f.status.XrayRunning = true
	f.status.Settings.Power = true
	f.subs[0].Usage = &pb.Usage{ExpireAtMs: base.Add(2 * time.Second).UnixMilli()}
	a := newTestApp(f)
	nowTime = func() time.Time { return base }
	a.starPromptUpgrade = true // 5-minute threshold (300s)
	a.starConnected = 290 * time.Second
	a.starConnectedSince = time.Time{}
	a.latency[serverKey{"s1", "c1"}] = 50
	a.trackStarConnection()
	if a.starConnectedSince != base {
		t.Fatalf("expected live segment start at %v, got %v", base, a.starConnectedSince)
	}

	// Observed 15s later (13s after expiry): only the 2s before expiry may count.
	nowTime = func() time.Time { return base.Add(15 * time.Second) }
	if got := a.starConnectedTime(nowTime()); got != 292*time.Second {
		t.Fatalf("starConnectedTime = %v, want 292s", got)
	}
	a.trackStarConnection()
	if a.starConnected != 292*time.Second || !a.starConnectedSince.IsZero() {
		t.Fatalf("starConnected = %v since=%v, want 292s and stopped", a.starConnected, a.starConnectedSince)
	}
}

func TestStarOnGitHubRetriesContendedSync(t *testing.T) {
	oldOpen, oldDelay := openURL, starSyncRetryDelay
	t.Cleanup(func() { openURL, starSyncRetryDelay = oldOpen, oldDelay })
	openURL = func(string) error { return nil }
	starSyncRetryDelay = time.Millisecond

	f := ukServers()
	a := newTestApp(f)
	a.starPromptDir = t.TempDir()
	// Make initial Sync fail by pointing starPromptDir at a non-existent child first.
	missingDir := filepath.Join(a.starPromptDir, "missing")
	a.starPromptDir = missingDir

	var retries []func()
	a.async = func(fn func()) {
		if a.starSyncInFlight {
			retries = append(retries, fn)
			return
		}
		fn()
	}
	a.starOnGitHub()
	if !a.starSyncPending || len(retries) != 1 {
		t.Fatalf("expected pending sync retry, pending=%v retries=%d", a.starSyncPending, len(retries))
	}
	// Once storage becomes writable, the queued retry persists Starred=true.
	if err := os.MkdirAll(missingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	retries[0]()
	if a.starSyncPending {
		t.Fatal("starSyncPending not cleared after retry succeeded")
	}
	for range 3 {
		if invitation.CLIWin(missingDir, time.Now().Add(30*24*time.Hour), true) {
			t.Fatal("CLI offered after retried retirement write succeeded")
		}
	}
}

func TestStarPromptStaysStickyAcrossTransients(t *testing.T) {
	f := ukServers()
	f.status.XrayRunning = true
	f.status.Settings.Power = true
	a := newTestApp(f)
	a.starPromptDir = t.TempDir()
	a.latency[serverKey{"s1", "c1"}] = 95
	a.starConnected = a.starPromptDelay()
	a.resetForOpen()
	tt := tester(a)
	if !a.showStarPrompt() || !tt.HasExactText("Enjoying Masir?") {
		t.Fatal("expected star prompt on open")
	}
	initialHeight := a.mainHeight

	// Everyday transients while the panel is open must not retire the prompt or shrink the panel.
	a.latency[serverKey{"s1", "c1"}] = degradedLatencyMS
	a.connection.testing = true
	a.busy = "Connecting…"
	a.updates.state.phase = updateAvailable
	a.refreshUI()
	tt.Frame()
	if !a.showStarPrompt() || !tt.HasExactText("Enjoying Masir?") {
		t.Fatal("transient state retired the already-open star prompt")
	}
	if abs32(a.mainHeight-initialHeight) > 0.5 {
		t.Fatalf("panel height shifted during transient: before=%v after=%v", initialHeight, a.mainHeight)
	}

	// Explicit dismiss still retires it cleanly.
	a.dismissStarPrompt()
	tt.Frame()
	if a.showStarPrompt() || tt.HasExactText("Enjoying Masir?") {
		t.Fatal("dismiss did not retire star prompt")
	}
}

func TestStarTimeBelongsToPreviousSubscription(t *testing.T) {
	old := nowTime
	t.Cleanup(func() { nowTime = old })
	now := time.Now()
	f := ukServers()
	f.status.XrayRunning, f.status.Settings.Power = true, true
	a := newTestApp(f)
	nowTime = func() time.Time { return now }
	a.latency[serverKey{"s1", "c1"}] = 50
	a.starConnectedSince = time.Time{}
	a.trackStarConnection()
	now = now.Add(100 * time.Second)
	a.status.ActiveSubscriptionId = "expired"
	a.subscriptions.subscriptions = append(a.subscriptions.subscriptions, &pb.Subscription{Id: "expired", Usage: &pb.Usage{ExpireAtMs: now.Add(-time.Hour).UnixMilli()}})
	a.trackStarConnection()
	if got := a.starConnectedTime(now); got != 100*time.Second {
		t.Fatalf("credited %v after switching subscriptions", got)
	}
}

func TestStarSyncRetriesNewerRetirement(t *testing.T) {
	a := newTestApp(ukServers())
	a.starPromptDir = t.TempDir()
	a.starHistory.Offers = 1
	a.starSyncPending = true
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.retryStarSync(1)
	a.starHistory.Starred = true
	work[0]()
	if !a.starSyncPending || len(work) != 2 {
		t.Fatal("older sync lost pending retirement")
	}
	work[1]()
	if a.starSyncPending || a.starSyncInFlight {
		t.Fatal("retirement did not finish")
	}
}

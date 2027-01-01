package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// openSettings clicks into the settings page and waits for it to slide in.
func openSettings(t *testing.T, a *app) *ui.Tester {
	t.Helper()
	tt := tester(a)
	if err := tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	return tt
}

// clickInSettings scrolls the settings page until s is on screen, then clicks it. The
// page is taller than the window, so a field near the bottom has to be scrolled to.
func clickInSettings(t *testing.T, tt *ui.Tester, s string) {
	t.Helper()
	for i := 0; i < 24; i++ {
		// The label's rect is where its text starts and has no size, so aim for the
		// middle of the window rather than its edges, where the click could be clipped.
		if r, ok := tt.Find(s); ok && r.Y >= settingsHeight/6 && r.Y <= settingsHeight*2/3 {
			if err := tt.Click(s); err != nil {
				t.Fatal(err)
			}
			tt.Advance(300 * time.Millisecond)
			return
		}
		tt.Scroll(ui.Point{X: panelWidth / 2, Y: settingsHeight / 2}, 0, 100)
		tt.Advance(200 * time.Millisecond)
	}
	t.Fatalf("could not scroll %q into the window", s)
}

// Settings holds only settings: the daemon's fields, no subscription list.
func TestSettingsShowsTheSettingsFields(t *testing.T) {
	a := newTestApp(ukServers())
	tt := openSettings(t, a)
	for _, want := range []string{
		"ADVANCED", "Always-on Proxy Port", "Port Number", "Share on the Network", "Open at Login",
		"Connect on Launch", "Disconnect on Quit", "Refresh Subscriptions",
		"DNS & GATEWAY", "TUN Gateway", "DNS over HTTPS", "Bootstrap DNS", "TUN DNS",
		"LOGGING", "Xray Log Level", "Follow the Log", logFollowCommand, "Xray Config", "Open",
		"TROUBLESHOOTING", "Check for Problems",
		"PRIVACY", "Anonymous Analytics",
		"SYSTEM", "Beta Updates", "Restore Defaults",
	} {
		if !tt.HasText(want) {
			t.Errorf("no %q in %q", want, tt.Texts())
		}
	}
	// The log comes first: Troubleshooting is where to go when it didn't say enough.
	texts := tt.Texts()
	sections := []string{"ADVANCED", "DNS & GATEWAY", "LOGGING", "TROUBLESHOOTING", "PRIVACY", "SYSTEM"}
	if !slices.IsSortedFunc(sections, func(a, b string) int { return slices.Index(texts, a) - slices.Index(texts, b) }) {
		t.Errorf("the sections are not in the order %q: %q", sections, texts)
	}
	if tt.HasText("outbounds") || tt.HasText("marzban") || tt.HasText("England") {
		t.Errorf("settings still lists subscriptions: %q", tt.Texts())
	}
}

// Choosing a log level from the drop-down saves it.
func TestLogLevelSelectPicks(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	tt := openSettings(t, a)
	clickInSettings(t, tt, "Warning") // the drop-down's trigger shows the current level
	tt.Advance(100 * time.Millisecond)
	if err := tt.Click("Debug"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	if !f.called("log level debug") {
		t.Fatalf("the level wasn't saved: %v", f.calls)
	}
	if a.logLevel() != "debug" {
		t.Fatalf("shown level = %q, want debug", a.logLevel())
	}
}

// Toggling Beta Updates saves the channel, updates MyGo prereleases, and checks for
// releases right away.
func TestBetaUpdatesToggleSaves(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	var prereleases []bool
	oldPrereleases := setAppPrereleases
	setAppPrereleases = func(on bool) { prereleases = append(prereleases, on) }
	t.Cleanup(func() { setAppPrereleases = oldPrereleases })

	tt := openSettings(t, a)
	tt.Resize(panelWidth, settingsHeight)
	tt.Frame()
	clickSwitch(t, tt, "Beta Updates")
	if !f.called("update channel beta") {
		t.Fatalf("the beta channel wasn't saved: %v", f.calls)
	}
	if !f.called("check update force") {
		t.Fatalf("switching channel did not trigger a forced update check: %v", f.calls)
	}
	if !a.betaUpdatesOn() || a.updateChannel() != "beta" {
		t.Fatalf("shown beta=%v channel=%q, want true/beta", a.betaUpdatesOn(), a.updateChannel())
	}
	if len(prereleases) == 0 || !prereleases[len(prereleases)-1] {
		t.Fatalf("setAppPrereleases calls = %v, want true", prereleases)
	}

	clickSwitch(t, tt, "Beta Updates")
	if !f.called("update channel stable") {
		t.Fatalf("the stable channel wasn't saved: %v", f.calls)
	}
	if a.betaUpdatesOn() || a.updateChannel() != "stable" {
		t.Fatalf("shown beta=%v channel=%q, want false/stable", a.betaUpdatesOn(), a.updateChannel())
	}
	if len(prereleases) == 0 || prereleases[len(prereleases)-1] {
		t.Fatalf("setAppPrereleases calls = %v, want false", prereleases)
	}
}

// The port is a plain field that only takes digits, and a value out of range goes back.
func TestPortFieldTakesANumber(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	if a.portText != "7890" {
		t.Fatalf("the port field holds %q, want 7890", a.portText)
	}

	a.portText, a.portEdited = "7891", true
	a.refreshUI()
	a.applyPort()
	if !f.called("port 7891") {
		t.Fatalf("the port wasn't saved: %v", f.calls)
	}

	a.portText, a.portEdited = "80", true
	a.refreshUI()
	a.applyPort()
	if f.count("port 80") != 0 {
		t.Fatal("a port below 1024 was sent")
	}
	if a.portText != "7890" {
		t.Fatalf("the field shows %q, want the daemon's port back", a.portText)
	}
	if a.portErr == "" || len(a.notices) != 0 {
		t.Fatalf("error %q belongs under the field, notices = %q", a.portErr, a.notices)
	}
}

// A refused value says why under its field, until the next edit.
func TestRefusedPortIsExplainedUnderTheField(t *testing.T) {
	a := newTestApp(ukServers())
	tt := openSettings(t, a)
	const why = "The port must be a number from 1024 to 65535."
	clickInSettings(t, tt, "Port Number")
	for range 5 {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Type("80")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !tt.HasText(why) || tt.HasText("Mixed SOCKS5 / HTTP") {
		t.Fatalf("error %q not under the field", a.portErr)
	}
	tt.Type("1")
	tt.Frame()
	if tt.HasText(why) {
		t.Fatal("the error stayed while typing a new port")
	}
}

// The port field drops anything that isn't a digit, and stops at five.
func TestPortFieldKeepsOnlyDigits(t *testing.T) {
	for in, want := range map[string]string{
		"7890": "7890", "78a90": "7890", "abc": "", "12 34": "1234", "1234567": "12345",
	} {
		if got := digitsOnly(in); got != want {
			t.Errorf("digitsOnly(%q) = %q, want %q", in, got, want)
		}
	}
}

// The log row shows the command, copies it, and can open it in a terminal.
func TestLogCommandCopiesAndOpensTerminal(t *testing.T) {
	a := newTestApp(ukServers())
	opened := ""
	openTerminalIn = func(cmd string) error {
		opened = cmd
		return nil
	}
	t.Cleanup(func() { openTerminalIn = openTerminalCommand })

	tt := openSettings(t, a)
	if tt.HasText("View Logs") || tt.HasText("Open Log") {
		t.Fatal("Settings should direct people to the terminal")
	}
	clickInSettings(t, tt, "Copy the log command")
	if got := tt.Clipboard(); got != logFollowCommand {
		t.Fatalf("clipboard = %q, want %q", got, logFollowCommand)
	}
	if _, ok := tt.Find("Copied"); !ok || len(a.notices) != 0 {
		t.Fatalf("the button doesn't say it copied, notices = %q", a.notices)
	}
	tt.Advance(2100 * time.Millisecond)
	if _, ok := tt.Find("Copy the log command"); !ok {
		t.Fatal("the copy button didn't come back")
	}
	clickInSettings(t, tt, "Open in Terminal")
	if opened != logFollowCommand {
		t.Fatalf("terminal opened with %q, want %q", opened, logFollowCommand)
	}
}

// Choosing a DNS-over-HTTPS resolver saves its URL.
func TestDoHSelectPicks(t *testing.T) {
	f := ukServers()
	f.status.Settings.DohDns = "https://1.1.1.1/dns-query"
	a := newTestApp(f)
	tt := openSettings(t, a)
	clickInSettings(t, tt, "https://1.1.1.1/dns-query")
	tt.Advance(100 * time.Millisecond)
	if err := tt.Click("https://dns.quad9.net/dns-query"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	if !f.called("doh https://dns.quad9.net/dns-query") {
		t.Fatalf("the resolver wasn't saved: %v", f.calls)
	}
}

// A resolver set from the command line stays in the list.
func TestDoHChoicesKeepACustomValue(t *testing.T) {
	if got := dohChoices("https://1.1.1.1/dns-query"); len(got) != 4 || got[0].label != "https://1.1.1.1/dns-query" {
		t.Fatalf("default choices = %+v", got)
	}
	custom := dohChoices("https://dns.example/dns-query")
	if custom[0].value != "https://dns.example/dns-query" || custom[0].label != custom[0].value {
		t.Fatalf("custom choices = %+v", custom)
	}
}

// The gateway choices start with the default and still offer the earlier one. A value set from
// the command line is kept as an option so opening the row doesn't lose it.
func TestGatewayChoicesKeepACustomValue(t *testing.T) {
	for _, current := range []string{defaultGateway, "10.10.20.1/24"} {
		got := gatewayChoices(current)
		if len(got) != 6 || got[0].value != defaultGateway || got[5].value != "10.10.20.1/24" {
			t.Fatalf("choices for %s = %+v", current, got)
		}
	}
	custom := gatewayChoices("10.55.0.1/24")
	if custom[0].value != "10.55.0.1/24" {
		t.Fatalf("custom choices = %+v", custom)
	}
	for _, c := range custom[1:] {
		if c.value == "10.55.0.1/24" {
			t.Fatal("the custom value is listed twice")
		}
	}
}

func TestIntervalChoicesKeepACustomValue(t *testing.T) {
	if got := intervalChoiceValue(intervalChoices(720), "720"); got != "Every 12 hours" {
		t.Fatalf("720 = %q", got)
	}
	custom := intervalChoices(90)
	if custom[0].value != "90" || custom[0].label != "Every 90 minutes" {
		t.Fatalf("custom choices = %+v", custom)
	}
	if intervalLabel(2880) != "Every 2 day(s)" {
		t.Fatalf("2880 = %q", intervalLabel(2880))
	}
}

// intervalChoiceValue is the label of the option with value; the empty string when none.
func intervalChoiceValue(opts []choice, value string) string {
	for _, o := range opts {
		if o.value == value {
			return o.label
		}
	}
	return ""
}

// Each choice row saves the field behind it.
func TestSettingChoicesSave(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)

	a.setGateway("10.10.10.1/24")
	if !f.called("gateway 10.10.10.1/24") || a.gateway() != "10.10.10.1/24" {
		t.Fatalf("gateway: calls=%v shown=%q", f.calls, a.gateway())
	}

	a.setSubInterval(60)
	if !f.called("interval 60") || a.subInterval() != 60 {
		t.Fatalf("interval: calls=%v shown=%d", f.calls, a.subInterval())
	}

	a.setAnalytics(false)
	if !f.called("analytics off") || a.analyticsOn() {
		t.Fatalf("analytics: calls=%v shown=%v", f.calls, a.analyticsOn())
	}
}

// The text fields save what was typed, and a value the daemon couldn't accept goes back.
func TestSettingsFieldsSaveAndRecover(t *testing.T) {
	f := ukServers()
	f.status.Settings.DnsServers = []string{"1.1.1.1", "8.8.8.8"}
	a := newTestApp(f)
	a.syncTextSettings(f.status.Settings)

	a.saveBootstrapDNS("nope")
	if f.called("dns nope") {
		t.Fatal("a non-IP was sent")
	}
	if a.dns.text != "1.1.1.1, 8.8.8.8" {
		t.Fatalf("dns text = %q", a.dns.text)
	}
	if a.dns.err != invalidDNSText || len(a.notices) != 0 {
		t.Fatalf("dns error = %q, notices = %q", a.dns.err, a.notices)
	}

	a.saveBootstrapDNS("9.9.9.9, 1.1.1.1")
	if a.dns.err != "" {
		t.Fatalf("the error outlived a good value: %q", a.dns.err)
	}
	if !f.called("dns 9.9.9.9,1.1.1.1") {
		t.Fatalf("calls = %v", f.calls)
	}

	f.status.Settings.TunDns = []string{"9.9.9.9"}
	a.syncTextSettings(f.status.Settings)
	a.saveTunDNS("")
	if !f.called("tun dns ") {
		t.Fatalf("clearing the tunnel DNS wasn't sent: %v", f.calls)
	}
}

// Restore Defaults puts the daemon's defaults back, and leaves power and the privacy
// choice alone.
func TestRestoreDefaultsKeepsPowerAndPrivacy(t *testing.T) {
	f := ukServers()
	f.status.Settings.Analytics = false
	f.status.Settings.UpdateChannel = pb.UpdateChannel_UPDATE_CHANNEL_BETA
	f.status.Settings.ProxyPort = 9999
	a := newTestApp(f)
	a.openPage(settingsPath)
	tt := newTestUI(a.view, panelWidth, settingsHeight)
	toEnd := func() {
		tt.Advance(time.Second)
		tt.Scroll(ui.Point{X: panelWidth / 2, Y: settingsHeight / 2}, 0, 3000)
		tt.Advance(time.Second)
	}
	toEnd()
	first, _ := tt.Find("Restore Defaults")
	if err := tt.Click("Restore Defaults"); err != nil {
		t.Fatal(err)
	}
	keep, ok := tt.Find("Keep Settings")
	if !ok || abs32(keep.Y-first.Y) > 1 || abs32(keep.H-first.H) > 1 {
		t.Fatalf("the safe choice isn't where the click was: %+v, was %+v", keep, first)
	}
	if err := tt.Click("Restore"); err != nil { // too soon to be meant
		t.Fatal(err)
	}
	if f.called("port 7890") {
		t.Fatalf("restored without a confirmation: %v", f.calls)
	}

	// Keeping them, or leaving the page, takes the question back.
	if err := tt.Click("Keep Settings"); err != nil || a.restoreAsked {
		t.Fatalf("still asking: %v", err)
	}
	if err := tt.Click("Restore Defaults"); err != nil {
		t.Fatal(err)
	}
	a.goBack()
	a.openPage(settingsPath)
	tt.Advance(time.Second)
	if a.restoreAsked || f.called("port 7890") {
		t.Fatalf("asking=%v calls=%v", a.restoreAsked, f.calls)
	}

	toEnd()
	if err := tt.Click("Restore Defaults"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(confirmGuard)
	if err := tt.Click("Restore"); err != nil {
		t.Fatal(err)
	}
	if n := f.count("port 7890"); n != 1 || a.restoreAsked {
		t.Fatalf("restored %d times, asking=%v", n, a.restoreAsked)
	}
	for _, want := range []string{
		"always on off", "lan off", "port 7890",
		"doh https://1.1.1.1/dns-query", "dns 1.1.1.1,8.8.8.8", "tun dns ",
		"gateway 198.18.0.1/30", "interval 720", "log level warning",
	} {
		if !f.called(want) {
			t.Errorf("no %q in %v", want, f.calls)
		}
	}
	if f.called("analytics on") || f.called("analytics off") {
		t.Errorf("restore changed the privacy choice: %v", f.calls)
	}
	if f.called("update channel stable") || f.called("update channel beta") {
		t.Errorf("restore changed the update channel: %v", f.calls)
	}
	if f.called("power off") || f.called("tun") {
		t.Errorf("restore touched the connection: %v", f.calls)
	}
}

// Open Xray Config writes the daemon's config, indented, and opens it.
func TestOpenXrayConfigWritesAndOpens(t *testing.T) {
	f := ukServers()
	f.xrayConfig = `{"log":{"loglevel":"warning"},"inbounds":[]}`
	a := newTestApp(f)
	tmp := t.TempDir() // never the person's own copies
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	opened := ""
	openFileIn = func(path string) error {
		opened = path
		return nil
	}
	t.Cleanup(func() { openFileIn = openFile })
	t.Cleanup(func() {
		if opened != "" {
			_ = os.Remove(opened)
		}
	})

	a.openXrayConfig()
	if !f.called("get config") {
		t.Fatalf("the config was never asked for: %v", f.calls)
	}
	if opened == "" {
		t.Fatal("the config was not opened")
	}
	b, err := os.ReadFile(opened)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\"loglevel\": \"warning\"") {
		t.Fatalf("the file isn't indented JSON: %q", b)
	}

	// The file holds credentials: a new copy gets a new name and replaces the old one.
	first := opened
	a.openXrayConfig()
	if opened == first {
		t.Fatalf("the config was written to the same predictable path twice: %s", first)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("the earlier copy was left behind: %v", err)
	}
	a.closeServerFiles()
	if _, err := os.Stat(opened); !os.IsNotExist(err) {
		t.Fatalf("the copy outlived Masir: %v", err)
	}

	openFileIn = func(path string) error { opened = path; return errors.New("no editor") }
	a.openXrayConfig()
	if _, err := os.Stat(opened); !os.IsNotExist(err) {
		t.Fatalf("a copy that couldn't be opened was left behind: %v", err)
	}
}

// Without a running Xray there is no config, and the person is told.
func TestOpenXrayConfigSaysWhenThereIsNone(t *testing.T) {
	a := newTestApp(ukServers())
	opened := false
	openFileIn = func(string) error {
		opened = true
		return nil
	}
	t.Cleanup(func() { openFileIn = openFile })
	a.openXrayConfig()
	if opened {
		t.Fatal("an empty config was opened")
	}
	if len(a.notices) == 0 || !strings.Contains(a.notices[0], "no config") {
		t.Fatalf("notices = %v", a.notices)
	}
}

// Opening Settings must never implicitly mark the analytics notice as shown; the notice
// belongs to first-run onboarding (or the CLI).
func TestOpeningSettingsDoesNotMarkAnalyticsNotice(t *testing.T) {
	a := newTestApp(ukServers())
	calls := 0
	markNoticeShown = func() { calls++ }
	t.Cleanup(func() { markNoticeShown = func() {} })
	tt := openSettings(t, a)
	if calls != 0 {
		t.Fatalf("notice marked %d times when opening settings, want 0", calls)
	}
	if err := tt.Click("Back"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if err := tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if calls != 0 {
		t.Fatalf("notice marked %d times after reopening settings, want 0", calls)
	}
}

func TestSettingsFooterOnlyLinksToGitHub(t *testing.T) {
	tt := openSettings(t, newTestApp(ukServers()))
	tt.Resize(panelWidth, settingsHeight)
	tt.Frame()
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: settingsHeight / 2}, 0, 1400)
	tt.Advance(time.Second)
	if !tt.HasExactText("GitHub ↗") || tt.HasText("Star on GitHub") {
		t.Fatalf("expected only the repository link in Settings: %q", tt.Texts())
	}
}

func clickSwitch(t *testing.T, tt *ui.Tester, title string) {
	t.Helper()
	r := scrollToSetting(t, tt, title)
	tt.ClickAt(ui.Point{X: panelWidth - 32, Y: r.Y + r.H/2})
	tt.Advance(300 * time.Millisecond)
}

// scrollToSetting brings a setting's title well inside the window and says where it is.
func scrollToSetting(t *testing.T, tt *ui.Tester, title string) ui.Rect {
	t.Helper()
	for i := 0; i < 24; i++ {
		if r, ok := tt.Find(title); ok && r.Y >= settingsHeight/6 && r.Y <= settingsHeight*2/3 {
			return r
		}
		tt.Scroll(ui.Point{X: panelWidth / 2, Y: settingsHeight / 2}, 0, 100)
		tt.Advance(200 * time.Millisecond)
	}
	t.Fatalf("could not scroll %q into the window", title)
	return ui.Rect{}
}

// Toggling Disconnect on Quit in Settings changes the setting and saves it.
func TestDisconnectOnQuitToggle(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.refreshUI()
	if !a.disconnectOnQuitEnabled() {
		t.Fatal("disconnectOnQuit should be true by default")
	}

	tt := openSettings(t, a)
	clickSwitch(t, tt, "Disconnect on Quit")
	if a.disconnectOnQuitEnabled() {
		t.Fatal("disconnectOnQuit should be false after click")
	}

	// Verify persistence across app launches
	a2 := newTestApp(f)
	a2.guiSettingsFile = a.guiSettingsFile
	a2.loadGUISettings()
	if a2.disconnectOnQuitEnabled() {
		t.Fatal("loaded disconnectOnQuit should be false")
	}

	// Toggle back on
	clickSwitch(t, tt, "Disconnect on Quit")
	if !a.disconnectOnQuitEnabled() {
		t.Fatal("disconnectOnQuit should be true after second click")
	}
	a3 := newTestApp(f)
	a3.guiSettingsFile = a.guiSettingsFile
	a3.loadGUISettings()
	if !a3.disconnectOnQuitEnabled() {
		t.Fatal("loaded disconnectOnQuit should be true")
	}
}

// Quick changes of one setting go to the daemon one at a time, ending on the last of
// them, and no answer to an earlier one shows in its place.
func TestTheLastOfQuickSettingChangesWins(t *testing.T) {
	step := func(a *app) func() bool { // runs one call and its answer
		var queue []func()
		a.async = func(fn func()) { queue = append(queue, fn) }
		return func() bool {
			if len(queue) == 0 {
				return false
			}
			fn := queue[0]
			queue = queue[1:]
			fn()
			return true
		}
	}
	for _, tc := range []struct {
		name  string
		set   func(*app, bool)
		shown func(*app) bool
		call  string
	}{
		{"allow LAN", (*app).setAllowLAN, (*app).allowLAN, "lan "},
		{"always on", (*app).setAlwaysOnProxy, (*app).alwaysOnProxy, "always on "},
		{"rules", func(a *app, on bool) { a.setRulesEnabled(!on) }, func(a *app) bool { return !a.rulesOn() }, "rules enabled "},
		{"DoH", func(a *app, on bool) { a.setDoH(map[bool]string{true: "https://b.test", false: "https://a.test"}[on]) },
			func(a *app) bool { return a.dohURL() == "https://b.test" }, "doh "},
		{"log level", func(a *app, on bool) { a.setLogLevel(map[bool]string{true: "debug", false: "error"}[on]) },
			func(a *app) bool { return a.logLevel() == "debug" }, "log level "},
		{"gateway", func(a *app, on bool) { a.setGateway(map[bool]string{true: "10.2.0.1/24", false: "10.1.0.1/24"}[on]) },
			func(a *app) bool { return a.gateway() == "10.2.0.1/24" }, "gateway "},
		{"interval", func(a *app, on bool) { a.setSubInterval(map[bool]uint32{true: 60, false: 30}[on]) },
			func(a *app) bool { return a.subInterval() == 60 }, "interval "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ukServers()
			a := newTestApp(f)
			next := step(a)
			calls := func() (n int) {
				for _, c := range f.calls {
					if strings.HasPrefix(c, tc.call) {
						n++
					}
				}
				return n
			}
			tc.set(a, false)
			tc.set(a, true)
			tc.set(a, false)
			tc.set(a, true)
			next() // the first one's answer
			old := proto.Clone(f.status).(*pb.Status)
			old.Revision++
			a.applyStatus(old) // and a status from before the last
			if !tc.shown(a) {
				t.Fatal("an earlier answer replaced the last choice")
			}
			for next() {
			}
			if !tc.shown(a) || calls() != 2 {
				t.Fatalf("shown=%v, calls=%v, want the first and the last", tc.shown(a), f.calls)
			}

			// A failure of an earlier call is not the last choice's either.
			tc.set(a, false)
			tc.set(a, true)
			f.failSettings = errFake
			next()
			f.failSettings = nil
			if !tc.shown(a) || len(a.notices) != 0 {
				t.Fatalf("shown=%v, notices=%v after an earlier call failed", tc.shown(a), a.notices)
			}
			for next() {
			}
			if !tc.shown(a) || calls() != 3 {
				t.Fatalf("shown=%v, calls=%v after the last one went through", tc.shown(a), f.calls)
			}

			// The last one's own failure goes back and says so.
			tc.set(a, false)
			f.failSettings = errFake
			for next() {
			}
			if len(a.notices) != 1 {
				t.Fatalf("notices=%v after the last call failed", a.notices)
			}
		})
	}
}

// Restoring the defaults shows nothing ahead of the daemon, so a refusal has nothing to put
// back; it only says so.
func TestRestoreDefaultsRefused(t *testing.T) {
	f := ukServers()
	f.failSettings = errFake
	a := newTestApp(f)
	a.restoreDefaults()
	if len(a.notices) != 1 || a.noticeByID[a.notices[0]].title != "Couldn't restore the defaults" {
		t.Fatalf("notices %q", a.notices)
	}
}

// A file cut short by a crash is kept aside, not replaced by the next save.
func TestUnreadableGUISettingsAreKeptAside(t *testing.T) {
	a := newTestApp(ukServers())
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	const cut = `{"favourite_servers": ["s1/`
	if err := os.WriteFile(a.guiSettingsFile, []byte(cut), 0o600); err != nil {
		t.Fatal(err)
	}
	a.loadGUISettings()
	a.flushGUISettings()
	if b, err := os.ReadFile(a.guiSettingsFile + ".corrupt"); err != nil || string(b) != cut {
		t.Fatalf("the unreadable file is gone: %q, %v", b, err)
	}
	if b, err := os.ReadFile(a.guiSettingsFile); err != nil || !json.Valid(b) {
		t.Fatalf("the new file: %q, %v", b, err)
	}
}

// A save that fails leaves the settings as they were, and nothing beside them.
func TestAFailedGUISettingsSaveKeepsTheOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gui-settings.json")
	for _, step := range []int{1, 2} { // the second replaces a file that is there
		if err := writeGUISettingsFile(path, guiSettings{OnboardingStep: step}); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(saved), `"onboarding_step": 2`) {
		t.Fatalf("saved %q, %v", saved, err)
	}
	if fi, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", fi.Mode(), err)
	}

	// A directory in the file's place refuses the last step.
	blocked := filepath.Join(dir, "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	if writeGUISettingsFile(blocked, guiSettings{}) == nil {
		t.Fatal("replaced a directory")
	}
	if left, _ := os.ReadDir(dir); len(left) != 2 {
		t.Fatalf("a failed save left something behind: %v", left)
	}

	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		return // a directory's mode stops neither
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if writeGUISettingsFile(path, guiSettings{OnboardingStep: 1}) == nil {
		t.Fatal("a save into a read-only directory worked")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != string(saved) {
		t.Fatalf("the failed save changed the file: %q, %v", b, err)
	}
}

// A refused login item sets loginNeedsApproval while Settings is open; the
// remedy row must appear without reopening the page.
func TestLoginApprovalAppearsWithoutReopeningSettings(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Login Items")
	}
	a := newTestApp(ukServers())
	a.loginNeedsApproval = false
	tt := openSettings(t, a)
	if _, ok := tt.Find("Open Login Items"); ok {
		t.Fatal("login-items remedy shown before it was needed")
	}
	a.loginNeedsApproval = true
	a.refreshUI()
	tt.Frame()
	if _, ok := tt.Find("Open Login Items"); !ok {
		t.Fatalf("login-items remedy did not appear: %v", tt.Texts())
	}
}

// The Open at Login hint names the platform's tray area, not macOS's menu bar everywhere.
func TestSettingsLoginHintNamesThePlatformTray(t *testing.T) {
	a := newTestApp(ukServers())
	tt := openSettings(t, a)
	want := "Start Masir in the " + trayLocation() + " when you sign in."
	if !tt.HasText(want) {
		t.Fatalf("missing Open at Login hint %q: %v", want, tt.Texts())
	}
}

// A disabled service mentions Login Items only on macOS; on other systems that is a
// macOS-only concept and no Open Login Items button exists there.
func TestServiceDisabledWarningNamesPlatformRemedy(t *testing.T) {
	a := newTestApp(ukServers())
	a.status.ServiceInstalled = true
	a.refreshUI()
	a.status.ServiceRunning = false
	a.refreshUI()
	a.status.ServiceEnabled = false
	a.serviceChecked = time.Now() // keep the synthetic service state when Settings opens
	a.refreshUI()
	tt := openSettings(t, a)
	want := "The system has it turned off, so it won't start at boot."
	if runtime.GOOS == "darwin" {
		want = "The system has it turned off. Allow Masir in Login Items, or start it here."
	}
	if !tt.HasText(want) {
		t.Fatalf("missing service disabled warning %q: %v", want, tt.Texts())
	}
	if runtime.GOOS != "darwin" {
		for _, s := range tt.Texts() {
			if strings.Contains(s, "Login Items") {
				t.Fatalf("macOS Login Items text shown on %s: %q", runtime.GOOS, s)
			}
		}
	}
}

func TestBetaUpdatesSwitchRejectsConcurrentSavesAndDisablesWhilePending(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	tt := openSettings(t, a)
	tt.Resize(panelWidth, settingsHeight)
	tt.Frame()

	var asyncs []func()
	a.async = func(fn func()) { asyncs = append(asyncs, fn) }

	clickSwitch(t, tt, "Beta Updates")
	if len(asyncs) != 1 {
		t.Fatalf("queued asyncs = %d, want 1", len(asyncs))
	}
	if !a.pend.updateChannel.inFlight() || !a.betaUpdatesOn() {
		t.Fatalf("inFlight=%v beta=%v, want true/true", a.pend.updateChannel.inFlight(), a.betaUpdatesOn())
	}

	a.updates.state.phase = updateAvailable
	a.startUpdate()
	a.updates.state.phase = updateFailed
	a.retryUpdate()
	if a.updates.state.phase != updateFailed || len(asyncs) != 1 {
		t.Fatal("update started during channel save")
	}
	a.updates.state.phase = updateIdle

	// Programmatic toggles and switch clicks while the save is pending are ignored.
	a.setUpdateChannel("stable")
	clickSwitch(t, tt, "Beta Updates")
	if len(asyncs) != 1 || !a.betaUpdatesOn() {
		t.Fatalf("concurrent toggle ran: asyncs=%d beta=%v", len(asyncs), a.betaUpdatesOn())
	}

	// Drain only the first pending UpdateSettings RPC (before any forced check async runs).
	a.async = func(fn func()) { fn() }
	asyncs[0]()
	if f.count("update channel beta") != 1 || f.count("update channel stable") != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
	if !a.betaUpdatesOn() || a.updateChannel() != "beta" {
		t.Fatalf("shown beta=%v channel=%q, want true/beta", a.betaUpdatesOn(), a.updateChannel())
	}
}

func TestBetaUpdatesRevertsOnLegacyDaemon(t *testing.T) {
	f := ukServers()
	f.legacyUpdateChannel = true
	a := newTestApp(f)

	a.setUpdateChannel("beta")
	if a.betaUpdatesOn() || a.updateChannel() != "stable" {
		t.Fatalf("legacy daemon saved beta=%v channel=%q", a.betaUpdatesOn(), a.updateChannel())
	}
	if len(a.notices) == 0 || !strings.Contains(a.notices[len(a.notices)-1], "Update Masir before switching release channels") {
		t.Fatalf("notices = %v, want legacy-daemon error", a.notices)
	}
}

func TestRememberedUpdateChannelPersistsWhenOffline(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.setUpdateChannel("beta")

	var prereleases []bool
	oldPrereleases := setAppPrereleases
	setAppPrereleases = func(on bool) { prereleases = append(prereleases, on) }
	t.Cleanup(func() { setAppPrereleases = oldPrereleases })

	a2 := newApp(f, "")
	a2.async = a.async
	a2.guiSettingsFile = a.guiSettingsFile
	a2.loadGUISettings()
	if len(prereleases) == 0 || !prereleases[len(prereleases)-1] {
		t.Fatalf("setAppPrereleases = %v, want true on startup load", prereleases)
	}
	if !a2.betaUpdatesOn() || a2.updateChannel() != "beta" {
		t.Fatalf("offline loaded beta=%v channel=%q, want true/beta", a2.betaUpdatesOn(), a2.updateChannel())
	}
	a2.status = &pb.Status{Settings: &pb.Settings{UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_STABLE}}
	if !a2.betaUpdatesOn() {
		t.Fatal("stale disconnected status overrode confirmed beta")
	}
	a2.applyStatus(&pb.Status{Settings: &pb.Settings{}})
	if !a2.betaUpdatesOn() || !prereleases[len(prereleases)-1] {
		t.Fatal("legacy daemon reset the remembered desktop feed")
	}
}

// A switch shows what was chosen until the daemon answers, and goes back at once when the
// choice was refused: the setting never changed, so nothing else would move the knob.
func TestARefusedSwitchGoesBack(t *testing.T) {
	knob := func(t *testing.T, tt *ui.Tester, name string) float32 {
		t.Helper()
		title, ok := tt.Find(name)
		if !ok || title.Y < 50 || title.Y > settingsHeight*2/3 {
			title = scrollToSetting(t, tt, name)
		}
		// The switch is at the end of its title's row.
		left, _ := knobSpan(t, tt, ui.Rect{X: panelWidth - 60, Y: title.Y, W: 40, H: title.H})
		return left
	}
	open := func(a *app) *ui.Tester {
		a.openPage(settingsPath)
		tt := newTestUI(a.view, panelWidth, settingsHeight)
		tt.SetDark(true) // the knob is the only white in its row
		tt.Advance(time.Second)
		return tt
	}
	t.Run("refused", func(t *testing.T) {
		a := newTestApp(ukServers())
		setOpenAtLogin = func(on bool) error { return errFake }
		tt := open(a)
		off := knob(t, tt, "Open at Login")
		clickSwitch(t, tt, "Open at Login")
		tt.Advance(time.Second)
		if a.loginOn || knob(t, tt, "Open at Login") > off+1 {
			t.Fatalf("on=%v, knob at %v, off is %v", a.loginOn, knob(t, tt, "Open at Login"), off)
		}
		setOpenAtLogin = func(on bool) error { return nil }
		clickSwitch(t, tt, "Open at Login")
		tt.Advance(time.Second)
		if !a.loginOn || knob(t, tt, "Open at Login") < off+5 {
			t.Fatalf("an accepted choice did not move the knob: on=%v", a.loginOn)
		}
	})
	for _, tc := range []struct {
		name string
		on   func(*app) bool
	}{
		{"Always-on Proxy Port", (*app).alwaysOnProxy},
		{"Share on the Network", (*app).allowLAN},
		{"Open at Login", func(a *app) bool { return a.loginOn }},
		{"Connect on Launch", (*app).connectOnLaunchEnabled},
		{"Disconnect on Quit", (*app).disconnectOnQuitEnabled},
		{"Anonymous Analytics", (*app).analyticsOn},
		{"Beta Updates", (*app).betaUpdatesOn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ukServers()
			f.status.ServiceInstalled, f.status.ServiceEnabled, f.status.ServiceRunning = true, true, true
			a := newTestApp(f)
			a.serviceChecked = time.Now()
			if tc.name == "Connect on Launch" {
				a.loginOn, a.loginChecked = true, true
			}
			release := held(a) // the daemon hasn't answered
			tt := open(a)
			before, was := knob(t, tt, tc.name), tc.on(a)
			title, _ := tt.Find(tc.name)
			tt.ClickAt(ui.Point{X: panelWidth - 32, Y: title.Y + title.H/2})
			if tc.name == "Beta Updates" {
				release() // it is locked, and its knob dimmed, until the daemon answers
			}
			for range 40 {
				tt.Frame()
			}
			if after := knob(t, tt, tc.name); tc.on(a) == was || abs32(after-before) < 5 {
				t.Fatalf("the choice isn't held: %v to %v, knob %v to %v", was, tc.on(a), before, after)
			}
			release()
		})
	}
}

package main

import (
	"bytes"
	"errors"
	"image/png"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestTrayIcon(t *testing.T) {
	for _, on := range []bool{false, true} {
		b, err := trayIcon(on)
		if err != nil {
			t.Fatalf("trayIcon(%v): unexpected error: %v", on, err)
		}
		if len(b) == 0 {
			t.Fatalf("trayIcon(%v): returned empty bytes", on)
		}
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("trayIcon(%v): failed to decode PNG: %v", on, err)
		}
		bounds := img.Bounds()
		if bounds.Dx() != 32 || bounds.Dy() != 32 {
			t.Errorf("trayIcon(%v): got size %dx%d, want 32x32", on, bounds.Dx(), bounds.Dy())
		}

		var visible, inked bool
		for y := range 32 {
			for x := range 32 {
				r, g, bl, a := img.At(x, y).RGBA()
				if a == 0 {
					continue
				}
				visible = true
				if on {
					// trayGreen: green exceeds both red and blue.
					if g > r && g > bl {
						inked = true
					}
				} else if r == 0 && g == 0 && bl == 0 {
					// A black template: the system draws it white on a dark bar and
					// leaves it black on a light one.
					inked = true
				} else {
					t.Errorf("trayIcon(false): opaque pixel at %d,%d is not black: r=%d g=%d b=%d", x, y, r, g, bl)
				}
			}
		}
		if !visible {
			t.Errorf("trayIcon(%v): icon is completely transparent", on)
		}
		if !inked {
			t.Errorf("trayIcon(%v): icon does not contain expected color", on)
		}
	}
}

func TestTrayMenuItems(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	var opened []string
	openURL = func(raw string) error {
		opened = append(opened, raw)
		return nil
	}
	t.Cleanup(func() { openURL = func(string) error { return nil } })

	s := &shell{a: a}
	items := s.trayMenuItems()
	if len(items) != 15 {
		t.Fatalf("menu items = %d, want 15: %+v", len(items), items)
	}
	if items[0].Label != "Open Masir" || items[0].Icon == nil {
		t.Fatalf("item 0 = %+v, want Open Masir with an icon", items[0])
	}
	connect := items[1]
	if connect.Label != "Disconnected" || connect.Click == nil {
		t.Fatalf("item 1 = %+v, want the Disconnected connect toggle", connect)
	}
	if runtime.GOOS == "darwin" {
		if !connect.KeepOpen || connect.Badge != "" || connect.BadgeAlign != mygo.BadgeAlignRight {
			t.Fatalf("connect toggle = %+v, want an unchecked KeepOpen row", connect)
		}
	} else if connect.Type != mygo.MenuItemCheckbox || connect.Checked || connect.KeepOpen {
		t.Fatalf("connect toggle = %+v, want an unchecked checkbox with no KeepOpen", connect)
	}
	active := items[2]
	if active.Label != "United Kingdom" || active.Subtitle != "marzban · England" || active.Icon == nil || active.Click == nil {
		t.Fatalf("active server row = %+v, want the active server with its flag and labels", active)
	}
	if runtime.GOOS == "darwin" {
		if !active.KeepOpen || active.Badge != "✓" || active.BadgeAlign != mygo.BadgeAlignRight {
			t.Fatalf("active server row = %+v, want a KeepOpen checked row", active)
		}
	} else if active.Type != mygo.MenuItemCheckbox || !active.Checked || active.KeepOpen {
		t.Fatalf("active server row = %+v, want a checked checkbox with no KeepOpen", active)
	}
	if items[3].Type != mygo.MenuItemSeparator {
		t.Fatal("menu is missing its first separator")
	}
	header := items[4]
	if !header.Disabled || header.Submenu != nil {
		t.Fatalf("routing heading = %+v, want a flat disabled heading", header)
	}
	if runtime.GOOS == "darwin" {
		if !header.KeepOpen || header.Label != "" || header.Subtitle != s.a.elseName() {
			t.Fatalf("routing heading = %+v, want the small macOS heading", header)
		}
	} else if header.Label != s.a.elseName() || header.KeepOpen {
		t.Fatalf("routing heading = %+v, want a native heading", header)
	}
	tunnelItem, directItem := items[5], items[6]
	if tunnelItem.Submenu != nil || directItem.Submenu != nil {
		t.Fatal("routing options are still nested in a submenu")
	}
	if runtime.GOOS == "darwin" {
		if tunnelItem.Label != "Proxy" || !tunnelItem.KeepOpen || tunnelItem.Badge != "✓" || tunnelItem.BadgeAlign != mygo.BadgeAlignRight {
			t.Errorf("routing Tunnel = %+v, want keep-open row with right check", tunnelItem)
		}
		if directItem.Label != "Direct" || !directItem.KeepOpen || directItem.Badge != "" || directItem.BadgeAlign != mygo.BadgeAlignRight {
			t.Errorf("routing Direct = %+v, want keep-open row without check", directItem)
		}
	} else {
		if tunnelItem.Label != "Proxy" || !tunnelItem.Checked || tunnelItem.Type != mygo.MenuItemCheckbox || tunnelItem.KeepOpen {
			t.Errorf("routing Tunnel = %+v, want checked checkbox with no KeepOpen", tunnelItem)
		}
		if directItem.Label != "Direct" || directItem.Checked || directItem.Type != mygo.MenuItemCheckbox || directItem.KeepOpen {
			t.Errorf("routing Direct = %+v, want unchecked checkbox with no KeepOpen", directItem)
		}
	}
	if tunnelItem.Icon == nil || directItem.Icon == nil {
		t.Error("routing options are missing icons")
	}
	if items[7].Type != mygo.MenuItemSeparator {
		t.Fatal("menu is missing the separator after routing choices")
	}
	settings := items[8]
	if settings.Label != "Settings" || settings.Icon == nil || settings.Accelerator != "CmdOrCtrl+," || settings.Click == nil {
		t.Errorf("item 8 = %+v, want Settings with an icon, Cmd+, shortcut and click", settings)
	}
	copyProxy := items[9]
	if copyProxy.Label != "Copy Proxy Command" || copyProxy.Icon == nil || copyProxy.Click == nil || copyProxy.Disabled {
		t.Errorf("item 9 = %+v, want an enabled Copy Proxy Command item with an icon", copyProxy)
	}
	// Without a badge or its place, the patched view leaves out the check column and lines
	// the item up with Settings.
	if runtime.GOOS == "darwin" && (!copyProxy.KeepOpen || copyProxy.Badge != "" || copyProxy.BadgeAlign != "") {
		t.Errorf("Copy Proxy Command = %+v, want KeepOpen and no badge on macOS", copyProxy)
	}
	if items[10].Label != "Check for Updates" || items[10].Icon == nil {
		t.Errorf("item 10 = %+v, want Check for Updates with an icon", items[10])
	}
	if items[11].Label != "Star Masir on GitHub" || items[11].Icon == nil {
		t.Errorf("item 11 = %+v, want GitHub item with an icon", items[11])
	}
	if items[12].Role != mygo.RoleQuit || items[12].Icon == nil {
		t.Errorf("item 12 = %+v, want RoleQuit with an icon", items[12])
	}
	if items[13].Type != mygo.MenuItemSeparator {
		t.Errorf("item 13 = %+v, want separator before the footer", items[13])
	}
	status := items[14]
	if !status.Disabled || status.Icon != nil || status.Click != nil {
		t.Fatalf("status item = %+v, want a disabled non-clickable footer with no icon", status)
	}
	if runtime.GOOS == "darwin" {
		if !status.KeepOpen || status.Label != "" || status.Subtitle != "Disconnected\tProxy · 127.0.0.1:7890\nMasir\tv0.1.0" || status.Badge != "neutral" {
			t.Fatalf("status item = %+v, want the two-column macOS footer with a neutral status dot", status)
		}
	} else if runtime.GOOS == "windows" {
		if status.Label != "" || status.Subtitle != "Disconnected\tProxy · 127.0.0.1:7890\nMasir\tv0.1.0" || status.Badge != "neutral" {
			t.Fatalf("status item = %+v, want the two-column Windows footer with a neutral status tone", status)
		}
	} else if status.Label != "Disconnected · Masir · v0.1.0" || status.Subtitle != "" {
		t.Fatalf("status item = %+v, want a compact single-line footer", status)
	}
	for _, it := range items {
		if it.Label == "Connect" || it.Label == "Disconnect" {
			t.Fatal("context menu kept a connect toggle")
		}
	}

	// Routing fallback switches in the root menu without a nested submenu.
	items[6].Click(items[6], nil)
	if !f.called("fallback FALLBACK_DIRECT") {
		t.Fatalf("Direct click did not set fallback: %v", f.calls)
	}
	items = s.trayMenuItems()
	if runtime.GOOS == "darwin" {
		if items[6].Badge != "✓" || items[5].Badge != "" {
			t.Fatalf("routing menu did not move the check to Direct: %+v %+v", items[5], items[6])
		}
	} else if !items[6].Checked || items[5].Checked {
		t.Fatalf("routing menu did not check Direct: %+v %+v", items[5], items[6])
	}
	if got := trayFooterText(items[14]); got != wantTrayFooter("Disconnected") {
		t.Fatalf("footer after Direct = %q", got)
	}
	items[5].Click(items[5], nil)
	if !f.called("fallback FALLBACK_PROXY") {
		t.Fatalf("Tunnel click did not set fallback: %v", f.calls)
	}

	// Switching the fallback on the open menu updates its checks in place.
	s.a.setFallback(pb.Fallback_FALLBACK_DIRECT)
	s.trayMenu = s.buildTrayMenu()
	if d := s.trayMenu.ItemByID("routing-direct"); d == nil || (runtime.GOOS == "darwin" && d.Badge != "✓") || (runtime.GOOS != "darwin" && !d.Checked) {
		t.Fatalf("open menu did not start with Direct checked: %+v", d)
	}
	s.trayMenu.ItemByID("routing-tunnel").Click(s.trayMenu.ItemByID("routing-tunnel"), nil)
	tRoute, dRoute := s.trayMenu.ItemByID("routing-tunnel"), s.trayMenu.ItemByID("routing-direct")
	if runtime.GOOS == "darwin" {
		if tRoute.Badge != "✓" || dRoute.Badge != "" {
			t.Fatalf("open routing submenu did not move Tunnel check: %+v %+v", tRoute, dRoute)
		}
	} else if !tRoute.Checked || dRoute.Checked {
		t.Fatalf("open routing submenu did not check Tunnel: %+v %+v", tRoute, dRoute)
	}
	s.trayMenu = nil

	// Connected status shows the new footer state, proxy and version.

	f.status.Settings.Power = true
	f.status.XrayRunning = true
	a.applyStatus(f.status)
	items = s.trayMenuItems()
	if got := trayFooterText(items[14]); got != wantTrayFooter("Connected") {
		t.Fatalf("footer = %q, want state, proxy and version", got)
	}
	if (runtime.GOOS == "darwin" || runtime.GOOS == "windows") && items[14].Badge != "healthy" {
		t.Fatalf("connected footer dot = %q, want healthy", items[14].Badge)
	}
	if runtime.GOOS == "darwin" {
		if items[1].Label != "Connected" || items[1].Badge != "✓" {
			t.Fatalf("connect toggle = %+v, want connected with a check", items[1])
		}
	} else if items[1].Label != "Connected" || !items[1].Checked {
		t.Fatalf("connect toggle = %+v, want connected checked", items[1])
	}

	items[11].Click(items[11], nil)
	if !a.starHistory.Starred {
		t.Fatal("expected Star Masir on GitHub click to set starred = true")
	}
	if len(opened) != 1 || opened[0] != repoURL {
		t.Fatalf("opened URLs = %v, want [%q]", opened, repoURL)
	}
	after := s.trayMenuItems()
	if after[11].Label != "Masir on GitHub" || after[11].Icon == nil {
		t.Fatalf("item 11 after starring = %+v, want Masir on GitHub with an icon", after[11])
	}
	after[11].Click(after[11], nil)
	if len(opened) != 2 || opened[1] != repoURL {
		t.Fatalf("opened URLs after second click = %v, want 2 repoURL clicks", opened)
	}
}

// trayFooterText is the status shown by the bottom item, with a two-column
// two-line footer flattened for comparison.
func trayFooterText(it *mygo.MenuItem) string {
	if strings.Contains(it.Subtitle, "\t") {
		lines := strings.Split(it.Subtitle, "\n")
		for i, line := range lines {
			left, right, _ := strings.Cut(line, "\t")
			if right == "" {
				lines[i] = left
			} else {
				lines[i] = left + " · " + right
			}
		}
		return strings.Join(lines, " · ")
	}
	return it.Label
}

// wantTrayFooter is the flattened footer the test app shows for state: the
// two-column mac and Windows 11 footers include the proxy endpoint, while
// the compact single-line fallback omits it.
func wantTrayFooter(state string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return state + " · Proxy · 127.0.0.1:7890 · Masir · v0.1.0"
	}
	return state + " · Masir · v0.1.0"
}

// TestTrayFooterProxyEndpoint checks the footer's proxy endpoint follows the
// daemon listener, normalized off a wildcard bind, with the configured port
// as fallback.
func TestTrayFooterProxyEndpoint(t *testing.T) {
	a := newTestApp(ukServers())
	if got := a.trayProxyEndpoint(); got != "127.0.0.1:7890" {
		t.Fatalf("default endpoint = %q, want 127.0.0.1:7890", got)
	}
	a.status.Settings.ProxyPort = 9999
	if got := a.trayProxyEndpoint(); got != "127.0.0.1:9999" {
		t.Fatalf("configured endpoint = %q, want 127.0.0.1:9999", got)
	}
	a.status.ProxyAddress = "0.0.0.0:7890"
	if got := a.trayProxyEndpoint(); got != "127.0.0.1:7890" {
		t.Fatalf("wildcard IPv4 endpoint = %q, want 127.0.0.1:7890", got)
	}
	a.status.ProxyAddress = "[::]:8080"
	if got := a.trayProxyEndpoint(); got != "127.0.0.1:8080" {
		t.Fatalf("wildcard IPv6 endpoint = %q, want 127.0.0.1:8080", got)
	}
	a.status.ProxyAddress = "192.168.1.5:9000"
	if got := a.trayProxyEndpoint(); got != "192.168.1.5:9000" {
		t.Fatalf("LAN endpoint = %q, want 192.168.1.5:9000", got)
	}
}

func TestTrayFooterTone(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	if got := a.trayFooterState().tone; got != "neutral" {
		t.Fatalf("disconnected tone = %q, want neutral", got)
	}
	f.status.Settings.Power = true
	f.status.XrayRunning = true
	a.applyStatus(f.status)
	if got := a.trayFooterState().tone; got != "healthy" {
		t.Fatalf("connected tone = %q, want healthy", got)
	}
	a.busy = "Disconnecting…"
	if got := a.trayFooterState().tone; got != "degraded" {
		t.Fatalf("busy tone = %q, want degraded", got)
	}
}

func TestProxyEnvCommand(t *testing.T) {
	tests := []struct {
		goos, endpoint, want string
	}{
		{"darwin", "127.0.0.1:7890", "export http_proxy=http://127.0.0.1:7890 https_proxy=http://127.0.0.1:7890"},
		{"linux", "192.168.1.5:8080", "export http_proxy=http://192.168.1.5:8080 https_proxy=http://192.168.1.5:8080"},
		{"windows", "127.0.0.1:7890", `$env:http_proxy="http://127.0.0.1:7890"; $env:https_proxy="http://127.0.0.1:7890"`},
	}
	for _, tt := range tests {
		if got := proxyEnvCommand(tt.goos, tt.endpoint); got != tt.want {
			t.Errorf("proxyEnvCommand(%q, %q) = %q, want %q", tt.goos, tt.endpoint, got, tt.want)
		}
	}
}

func TestTrayCopyProxyCommand(t *testing.T) {
	a := newTestApp(ukServers())
	oldWrite, oldAfter := writeClipboard, trayNoticeAfter
	t.Cleanup(func() {
		writeClipboard, trayNoticeAfter = oldWrite, oldAfter
		if a.trayNoticeTimer != nil {
			a.trayNoticeTimer.Stop()
		}
	})
	var copied string
	writeClipboard = func(text string) { copied = text }
	var clears []func()
	trayNoticeAfter = func(d time.Duration, fn func()) *time.Timer {
		if d != trayProxyNoticeDuration {
			t.Errorf("notice delay = %v, want %v", d, trayProxyNoticeDuration)
		}
		clears = append(clears, fn)
		return time.NewTimer(time.Hour)
	}
	s := &shell{a: a}
	a.onTrayMenuChanged = func() { s.refreshOpenTrayMenu() }
	s.trayMenu = s.buildTrayMenu()
	copyProxy := s.trayMenu.ItemByID("tray-copy-proxy")
	if copyProxy == nil || copyProxy.Click == nil {
		t.Fatal("menu has no clickable Copy Proxy Command item")
	}
	copyProxy.Click(copyProxy, nil)
	want := proxyEnvCommand(runtime.GOOS, "127.0.0.1:7890")
	if copied != want {
		t.Fatalf("clipboard = %q, want %q", copied, want)
	}
	if got := s.trayMenu.ItemByID("tray-copy-proxy").Label; got != trayProxyCopiedNotice {
		t.Fatalf("copy item label = %q, want %q", got, trayProxyCopiedNotice)
	}
	if got := trayFooterText(s.trayMenu.ItemByID("tray-status")); got != wantTrayFooter("Disconnected") {
		t.Fatalf("footer during copy notice = %q, want proxy endpoint unchanged", got)
	}
	if len(clears) == 0 {
		t.Fatal("copy did not schedule clearing the confirmation")
	}
	// Copying again gives the renewed confirmation its full timeout: an earlier
	// callback that already posted must not clear it.
	copyProxy.Click(copyProxy, nil)
	if len(clears) != 2 {
		t.Fatalf("copy timers = %d, want 2", len(clears))
	}
	clears[0]()
	if a.trayNotice != trayProxyCopiedNotice {
		t.Fatalf("stale notice callback cleared renewed notice = %q", a.trayNotice)
	}
	if s.trayMenu.ItemByID("tray-copy-proxy").Label != trayProxyCopiedNotice {
		t.Fatal("stale notice callback reset the renewed label")
	}
	clears[1]()
	if a.trayNotice != "" {
		t.Fatalf("tray notice = %q after timeout, want cleared", a.trayNotice)
	}
	if got := s.trayMenu.ItemByID("tray-copy-proxy").Label; got != "Copy Proxy Command" {
		t.Fatalf("copy item label after timeout = %q, want Copy Proxy Command", got)
	}
}

func TestTrayConnectToggle(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	s := &shell{a: a}
	items := s.trayMenuItems()
	connect := items[1]
	if connect.Label != "Disconnected" {
		t.Fatalf("connect item = %+v, want Disconnected initially", connect)
	}
	connect.Click(connect, nil)
	if !f.called("power on") {
		t.Fatalf("connect click did not power on: %v", f.calls)
	}
	fc := a.trayConnected()
	if !fc {
		t.Fatal("connect click did not show Connected optimistically")
	}
	items = s.trayMenuItems()
	if items[1].Label != "Connected" {
		t.Fatalf("connect item = %+v after click, want Connected", items[1])
	}
	if runtime.GOOS == "darwin" {
		if items[1].Badge != "✓" {
			t.Fatalf("connected item = %+v, want check mark", items[1])
		}
	} else if !items[1].Checked {
		t.Fatalf("connected item = %+v, want checked", items[1])
	}
	// Toggling again disconnects and removes the check immediately.
	items[1].Click(items[1], nil)
	if !f.called("power off") {
		t.Fatalf("disconnect click did not power off: %v", f.calls)
	}
	if a.trayConnected() {
		t.Fatal("disconnect click still shows Connected")
	}
	items = s.trayMenuItems()
	if items[1].Label != "Disconnected" {
		t.Fatalf("connect item = %+v after disconnect, want Disconnected", items[1])
	}
	if runtime.GOOS == "darwin" {
		if items[1].Badge != "" {
			t.Fatalf("disconnected item = %+v, want no check mark", items[1])
		}
	} else if items[1].Checked {
		t.Fatalf("disconnected item = %+v, want unchecked", items[1])
	}
}

func TestTrayActiveServerEvenWhenNotFavourited(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	// Favourite Germany while United Kingdom remains active.
	a.toggleFavourite(serverKey{"s1", "c2"})
	s := &shell{a: a}
	s.trayMenu = s.buildTrayMenu()
	active := s.trayMenu.ItemByID("tray-active-server")
	if active == nil || !active.IsVisible() || active.Label != "United Kingdom" {
		t.Fatalf("active server item = %+v, want visible United Kingdom row", active)
	}
	fav := s.trayMenu.ItemByID("favourite:" + favouriteID(serverKey{"s1", "c2"}))
	if fav == nil {
		t.Fatal("menu has no favourite row for Germany")
	}
	fav.Click(fav, nil)
	if active := s.trayMenu.ItemByID("tray-active-server"); active.IsVisible() {
		t.Fatalf("active server item = %+v, want hidden after selecting a displayed favourite", active)
	}
}

func TestTrayWindowsFeedbackNotifications(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.toggleFavourite(serverKey{"s1", "c2"})

	oldOS, oldShow := trayFeedbackOS, showTrayNotification
	t.Cleanup(func() {
		trayFeedbackOS, showTrayNotification = oldOS, oldShow
	})
	trayFeedbackOS = "windows"
	var got []string
	showTrayNotification = func(body string) { got = append(got, body) }

	s := &shell{a: a}
	click := func(id string) {
		t.Helper()
		it := s.buildTrayMenu().ItemByID(id)
		if it == nil || it.Click == nil {
			t.Fatalf("menu has no clickable %q item", id)
		}
		it.Click(it, nil)
	}

	click("tray-connect")
	if !f.called("power on") {
		t.Fatalf("connect click did not power on: %v", f.calls)
	}
	click("tray-connect")
	if !f.called("power off") {
		t.Fatalf("disconnect click did not power off: %v", f.calls)
	}
	// A refused toggle (a service action runs) changes nothing and shows no feedback.
	a.serviceBusy = true
	click("tray-connect")
	a.serviceBusy = false

	click("routing-direct")
	click("routing-tunnel")
	click("tray-active-server")
	click("favourite:" + favouriteID(serverKey{"s1", "c2"}))
	click("tray-copy-proxy")

	want := []string{
		"Connected",
		"Disconnected",
		"Everything else: Direct",
		"Everything else: Proxy",
		"Selected United Kingdom",
		"Selected Germany",
		"Proxy command copied",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Windows tray notifications = %q, want %q", got, want)
	}

	// Other platforms keep their native menu behavior without these toasts.
	trayFeedbackOS = "darwin"
	before := len(got)
	click("routing-direct")
	if len(got) != before {
		t.Fatalf("darwin tray feedback = %q, want none", got[before:])
	}
}

func TestTrayWindowsFeedbackOnlyOnAcceptedActions(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	a.toggleFavourite(serverKey{"s1", "c2"})

	oldOS, oldShow := trayFeedbackOS, showTrayNotification
	t.Cleanup(func() {
		trayFeedbackOS, showTrayNotification = oldOS, oldShow
	})
	trayFeedbackOS = "windows"
	var got []string
	showTrayNotification = func(body string) { got = append(got, body) }

	s := &shell{a: a}
	click := func(id string) {
		t.Helper()
		it := s.buildTrayMenu().ItemByID(id)
		if it == nil || it.Click == nil {
			t.Fatalf("menu has no clickable %q item", id)
		}
		it.Click(it, nil)
	}

	// A refused action says so, once, and never that it worked.
	a.panelHidden = func() bool { return true }
	refused := func(id, want string) {
		t.Helper()
		got = nil
		click(id)
		if len(got) != 1 || got[0] != want {
			t.Fatalf("rejected %s showed %q, want [%s]", id, got, want)
		}
		if !hasNotice(a, want+". Try again in a moment.") {
			t.Fatalf("rejected %s left no notice for the panel: %v", id, a.notices)
		}
		got = nil
	}
	f.failFallback = errors.New("denied")
	refused("routing-direct", "Couldn't change the mode")
	f.failFallback = nil

	f.failPow = errors.New("denied")
	refused("tray-connect", "Couldn't connect")
	f.failPow = nil

	f.failSelect = errors.New("denied")
	refused("favourite:"+favouriteID(serverKey{"s1", "c2"}), "Couldn't select that server")
	refused("tray-active-server", "Couldn't select that server")

	// An open panel shows its own notice, and a password prompt they closed is no news.
	a.panelHidden = func() bool { return false }
	click("tray-active-server")
	a.panelHidden = func() bool { return true }
	f.failSelect = &elevationError{kind: elevationCancelled, msg: "permission wasn't granted"}
	click("tray-active-server")
	if len(got) != 0 {
		t.Fatalf("notified %q, want nothing", got)
	}
	f.failSelect = nil

	click("routing-direct")
	if len(got) != 1 || got[0] != "Everything else: Direct" {
		t.Fatalf("accepted fallback feedback = %q, want [Everything else: Direct]", got)
	}

	// Success feedback waits for the daemon's reply instead of firing on click.
	oldAsync := a.async
	var queued []func()
	a.async = func(fn func()) { queued = append(queued, fn) }
	defer func() { a.async = oldAsync }()
	click("routing-tunnel")
	if len(got) != 1 {
		t.Fatalf("feedback fired before the daemon accepted: %q", got)
	}
	if len(queued) != 1 {
		t.Fatalf("queued RPCs = %d, want 1", len(queued))
	}
	queued[0]()
	if len(got) != 2 || got[1] != "Everything else: Proxy" {
		t.Fatalf("queued accepted feedback = %q, want Everything else: Proxy", got)
	}
}

func TestTrayFallbackStaleFailureKeepsNewerChoice(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	oldAsync := a.async
	var queued []func()
	a.async = func(fn func()) { queued = append(queued, fn) }
	t.Cleanup(func() { a.async = oldAsync })

	s := &shell{a: a}
	s.a.setFallbackThen(pb.Fallback_FALLBACK_DIRECT, nil, nil)
	s.a.setFallbackThen(pb.Fallback_FALLBACK_PROXY, nil, nil)
	if len(queued) != 2 {
		t.Fatalf("queued RPCs = %d, want 2", len(queued))
	}
	f.failFallback = errors.New("stale failure")
	queued[0]()
	if v, ok := a.pend.fallback.get(); !ok || v != pb.Fallback_FALLBACK_PROXY {
		t.Fatalf("stale failure cleared newer fallback: %v, %v", v, ok)
	}
	f.failFallback = nil
	queued[1]()
	if v, ok := a.pend.fallback.get(); !ok || v != pb.Fallback_FALLBACK_PROXY {
		t.Fatalf("newer fallback completion = %v, %v, want Tunnel", v, ok)
	}
}

// The tray's menu stays open for the next choice. A refusal of the one before it is about
// something nobody asks for any more, so nothing says that the mode didn't change when it did.
func TestTraySupersededFailureIsSilent(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.panelHidden = func() bool { return true }
	oldShow := showTrayNotification
	t.Cleanup(func() { showTrayNotification = oldShow })
	var told []string
	showTrayNotification = func(body string) { told = append(told, body) }
	s := &shell{a: a}

	for _, tc := range []struct {
		name          string
		first, second func()
		fail          *error
		want          string
	}{
		{"mode",
			func() { a.setFallbackThen(pb.Fallback_FALLBACK_DIRECT, nil, s.trayFailed) },
			func() { a.setFallbackThen(pb.Fallback_FALLBACK_PROXY, nil, s.trayFailed) },
			&f.failFallback, "Couldn't change the mode"},
		{"server",
			func() { a.selectServerThen(server{key: serverKey{"s1", "c2"}}, nil, s.trayFailed) },
			func() { a.selectServerThen(server{key: serverKey{"s1", "c1"}}, nil, s.trayFailed) },
			&f.failSelect, "Couldn't select that server"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queued []func()
			a.async = func(fn func()) { queued = append(queued, fn) }
			told, a.notices, a.noticeByID = nil, nil, nil
			tc.first()
			tc.second()
			if len(queued) != 2 {
				t.Fatalf("queued RPCs = %d, want 2", len(queued))
			}
			*tc.fail = errors.New("denied")
			queued[0]()
			if len(told) != 0 || len(a.notices) != 0 {
				t.Fatalf("the replaced choice said %q, notices %q", told, a.notices)
			}
			// The choice that stands still says that it was refused.
			queued[1]()
			if len(told) != 1 || told[0] != tc.want || len(a.notices) != 1 {
				t.Fatalf("the refused choice said %q, notices %q", told, a.notices)
			}
		})
	}
}

func TestPendingOptionOwnershipTokens(t *testing.T) {
	var o opt[string]
	first := o.set("a")
	second := o.set("b")
	if o.doneFor(first) {
		t.Fatal("stale done settled a newer pending value")
	}
	if !o.inFlight() {
		t.Fatal("stale done settled a newer in-flight request")
	}
	if o.revertFor(first) {
		t.Fatal("stale revert rolled back a newer pending value")
	}
	if v, ok := o.get(); !ok || v != "b" {
		t.Fatalf("pending value = %q, %v, want b", v, ok)
	}
	if !o.doneFor(second) {
		t.Fatal("current done did not settle its request")
	}
	if o.inFlight() {
		t.Fatal("current done left the request in flight")
	}
}

func TestTrayOpenMenuReconcilesFavouritesAndActiveRow(t *testing.T) {
	f := ukServers()
	f.configs["s1"] = append(f.configs["s1"], manyConfigs(1)...)
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	s := &shell{a: a}
	a.onTrayMenuChanged = func() { s.refreshOpenTrayMenu() }

	// United Kingdom is the active server and a displayed favourite: the
	// active-server row exists hidden so a later status change can show it.
	activeFav := serverKey{"s1", "c1"}
	a.toggleFavourite(activeFav)
	s.trayMenu = s.buildTrayMenu()
	active := s.trayMenu.ItemByID("tray-active-server")
	if active == nil || active.IsVisible() {
		t.Fatalf("active server row = %+v, want hidden while a favourite represents it", active)
	}
	fav := s.trayMenu.ItemByID("favourite:" + favouriteID(activeFav))
	if fav == nil || !fav.IsVisible() {
		t.Fatalf("favourite row = %+v, want visible", fav)
	}

	// A daemon status selecting an undisplayed server reveals the existing
	// active-server row without reopening the menu.
	f.status.ActiveConfigId = "x0"
	f.status.ActiveConfigName = "Node 0"
	a.applyStatus(f.status)
	if !active.IsVisible() || active.Label != "Node 0" {
		t.Fatalf("active server row = %+v, want visible Node 0", active)
	}

	// Removing a favourite while the menu is open hides its row instead of
	// leaving it visible and checked, and hides the now-empty group's separator.
	if sep := s.trayMenu.ItemByID("tray-favourites-separator"); sep == nil || !sep.IsVisible() {
		t.Fatalf("favourites separator = %+v, want visible before the group empties", sep)
	}
	a.toggleFavourite(activeFav)
	if fav := s.trayMenu.ItemByID("favourite:" + favouriteID(activeFav)); fav == nil || fav.IsVisible() {
		t.Fatalf("removed favourite row = %+v, want hidden", fav)
	}
	if sep := s.trayMenu.ItemByID("tray-favourites-separator"); sep == nil || sep.IsVisible() {
		t.Fatalf("favourites separator = %+v, want hidden after the last favourite is removed", sep)
	}
}

func TestTrayFavouriteNotificationUsesCurrentTitle(t *testing.T) {
	f := ukServers()
	a := newTestApp(f)
	a.guiSettingsFile = filepath.Join(t.TempDir(), "gui-settings.json")
	key := serverKey{"s1", "c2"}
	a.toggleFavourite(key)

	oldOS, oldShow := trayFeedbackOS, showTrayNotification
	t.Cleanup(func() {
		trayFeedbackOS, showTrayNotification = oldOS, oldShow
	})
	trayFeedbackOS = "windows"
	var got []string
	showTrayNotification = func(body string) { got = append(got, body) }

	s := &shell{a: a}
	a.onTrayMenuChanged = func() { s.refreshOpenTrayMenu() }
	s.trayMenu = s.buildTrayMenu()
	fav := s.trayMenu.ItemByID("favourite:" + favouriteID(key))
	if fav == nil {
		t.Fatal("menu has no favourite row for Germany")
	}
	oldCfg := f.configs["s1"]
	updatedCfg := append([]*pb.SubscriptionConfig(nil), oldCfg...)
	renamed := proto.Clone(oldCfg[1]).(*pb.SubscriptionConfig)
	renamed.Name = "Node Updated"
	updatedCfg[1] = renamed
	f.configs["s1"] = updatedCfg
	a.refreshLists()
	if fav.Label != "Node Updated" {
		t.Fatalf("favourite row label = %q after refresh, want Node Updated", fav.Label)
	}
	fav.Click(fav, nil)
	if len(got) != 1 || got[0] != "Selected Node Updated" {
		t.Fatalf("favourite notification = %q, want [Selected Node Updated]", got)
	}
}

// The tray says where the traffic goes in the panel's words, and follows the server.
func TestTraySaysWhereTheRestGoes(t *testing.T) {
	a := newTestApp(ukServers())
	s := &shell{a: a}
	s.trayMenu = s.buildTrayMenu()
	heading := func() string {
		it := s.trayMenu.ItemByID("tray-routing-heading")
		return it.Label + it.Subtitle // macOS draws it from the subtitle
	}
	if got := heading(); got != "Everything else" {
		t.Errorf("heading = %q", got)
	}
	if got := a.tooltip(); got != "Masir: Disconnected" {
		t.Errorf("tooltip while off = %q", got)
	}
	a.selectServer(server{key: serverKey{"s1", "c2"}})
	s.refreshOpenTrayMenu()
	a.setRulesEnabled(false)
	s.refreshOpenTrayMenu()
	if got := heading(); got != "Everything" {
		t.Errorf("heading of the open menu = %q with the rules paused", got)
	}
	a.setRulesEnabled(true)
	a.status.Settings.Power, a.status.XrayRunning = true, true
	if got := a.tooltip(); got != "Masir: Connected · Germany" {
		t.Errorf("tooltip = %q", got)
	}
	a.setFallback(pb.Fallback_FALLBACK_DIRECT)
	if got := a.tooltip(); got != "Masir: Connected · Germany · Everything else: Direct" {
		t.Errorf("tooltip = %q", got)
	}
}

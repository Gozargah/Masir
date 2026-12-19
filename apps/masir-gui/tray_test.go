package main

import (
	"bytes"
	"image/png"
	"testing"

	"runtime"
	"strings"

	"github.com/egoist/mygo"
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
	if len(items) != 11 {
		t.Fatalf("menu items = %d, want 11: %+v", len(items), items)
	}
	if items[0].Label != "Open Masir" || items[0].Icon == nil {
		t.Fatalf("item 0 = %+v, want Open Masir with an icon", items[0])
	}
	if items[1].Type != mygo.MenuItemSeparator {
		t.Fatal("menu is missing its first separator")
	}
	header := items[2]
	if !header.Disabled || header.Submenu != nil {
		t.Fatalf("routing heading = %+v, want a flat disabled heading", header)
	}
	if runtime.GOOS == "darwin" {
		if !header.KeepOpen || header.Label != "" || header.Subtitle != "Routing Fallback" {
			t.Fatalf("routing heading = %+v, want the small macOS heading", header)
		}
	} else if header.Label != "Routing Fallback" || header.KeepOpen {
		t.Fatalf("routing heading = %+v, want a native heading", header)
	}
	tunnelItem, directItem := items[3], items[4]
	if tunnelItem.Submenu != nil || directItem.Submenu != nil {
		t.Fatal("routing options are still nested in a submenu")
	}
	if runtime.GOOS == "darwin" {
		if tunnelItem.Label != "Tunnel" || !tunnelItem.KeepOpen || tunnelItem.Badge != "✓" || tunnelItem.BadgeAlign != mygo.BadgeAlignRight {
			t.Errorf("routing Tunnel = %+v, want keep-open row with right check", tunnelItem)
		}
		if directItem.Label != "Direct" || !directItem.KeepOpen || directItem.Badge != "" || directItem.BadgeAlign != mygo.BadgeAlignRight {
			t.Errorf("routing Direct = %+v, want keep-open row without check", directItem)
		}
	} else {
		if tunnelItem.Label != "Tunnel" || !tunnelItem.Checked || tunnelItem.Type != mygo.MenuItemRadio {
			t.Errorf("routing Tunnel = %+v, want checked radio", tunnelItem)
		}
		if directItem.Label != "Direct" || directItem.Checked || directItem.Type != mygo.MenuItemRadio {
			t.Errorf("routing Direct = %+v, want unchecked radio", directItem)
		}
	}
	if tunnelItem.Icon == nil || directItem.Icon == nil {
		t.Error("routing options are missing icons")
	}
	if items[5].Type != mygo.MenuItemSeparator {
		t.Fatal("menu is missing the separator after routing choices")
	}
	if items[6].Label != "Check for Updates" || items[6].Icon == nil {
		t.Errorf("item 6 = %+v, want Check for Updates with an icon", items[6])
	}
	if items[7].Label != "Star Masir on GitHub" || items[7].Icon == nil {
		t.Errorf("item 7 = %+v, want GitHub item with an icon", items[7])
	}
	if items[8].Role != mygo.RoleQuit || items[8].Icon == nil {
		t.Errorf("item 8 = %+v, want RoleQuit with an icon", items[8])
	}
	if items[9].Type != mygo.MenuItemSeparator {
		t.Errorf("item 9 = %+v, want separator before the footer", items[9])
	}
	status := items[10]
	if status.Disabled != true || status.Icon != nil {
		t.Fatalf("status item = %+v, want a disabled footer with no icon", status)
	}
	if runtime.GOOS == "darwin" {
		if !status.KeepOpen || status.Label != "" || status.Subtitle != "Disconnected\tProxy · 127.0.0.1:7890\nMasir\tv0.1.0" || status.Badge != "neutral" {
			t.Fatalf("status item = %+v, want the two-column macOS footer with a neutral status dot", status)
		}
	} else if status.Label != "Disconnected · Proxy · 127.0.0.1:7890 · Masir · v0.1.0" || status.Subtitle != "" {
		t.Fatalf("status item = %+v, want a single-line footer", status)
	}
	for _, it := range items {
		if it.Label == "Connect" || it.Label == "Disconnect" {
			t.Fatal("context menu kept a connect toggle")
		}
	}

	// Routing fallback switches in the root menu without a nested submenu.
	items[4].Click(items[4], nil)
	if !f.called("fallback FALLBACK_DIRECT") {
		t.Fatalf("Direct click did not set fallback: %v", f.calls)
	}
	items = s.trayMenuItems()
	if runtime.GOOS == "darwin" {
		if items[4].Badge != "✓" || items[3].Badge != "" {
			t.Fatalf("routing menu did not move the check to Direct: %+v %+v", items[3], items[4])
		}
	} else if !items[4].Checked || items[3].Checked {
		t.Fatalf("routing menu did not check Direct: %+v %+v", items[3], items[4])
	}
	if got := trayFooterText(items[10]); got != "Disconnected · Proxy · 127.0.0.1:7890 · Masir · v0.1.0" {
		t.Fatalf("footer after Direct = %q", got)
	}
	items[3].Click(items[3], nil)
	if !f.called("fallback FALLBACK_PROXY") {
		t.Fatalf("Tunnel click did not set fallback: %v", f.calls)
	}

	// Switching the fallback on the open menu updates its checks in place.
	s.trayMenu = s.buildTrayMenu()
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
	if got := trayFooterText(items[10]); got != "Connected · Proxy · 127.0.0.1:7890 · Masir · v0.1.0" {
		t.Fatalf("footer = %q, want state, proxy and version", got)
	}
	if runtime.GOOS == "darwin" && items[10].Badge != "healthy" {
		t.Fatalf("connected footer dot = %q, want healthy", items[10].Badge)
	}

	items[7].Click(items[7], nil)
	if !a.starHistory.Starred {
		t.Fatal("expected Star Masir on GitHub click to set starred = true")
	}
	if len(opened) != 1 || opened[0] != repoURL {
		t.Fatalf("opened URLs = %v, want [%q]", opened, repoURL)
	}
	after := s.trayMenuItems()
	if after[7].Label != "Masir on GitHub" || after[7].Icon == nil {
		t.Fatalf("item 7 after starring = %+v, want Masir on GitHub with an icon", after[7])
	}
	after[7].Click(after[7], nil)
	if len(opened) != 2 || opened[1] != repoURL {
		t.Fatalf("opened URLs after second click = %v, want 2 repoURL clicks", opened)
	}
}

// trayFooterText is the status shown by the bottom item, with the macOS
// two-column two-line footer flattened for comparison.
func trayFooterText(it *mygo.MenuItem) string {
	if runtime.GOOS == "darwin" {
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

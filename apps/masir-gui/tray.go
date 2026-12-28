package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/egoist/mygo"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// trayLit is what the icon and the tooltip show: like the header, the person's choice
// while it is being applied, unless that takes long.
func (a *app) trayLit() bool {
	if a.powerSettling() {
		return a.switchOn()
	}
	return a.connected()
}

// updateTray shows the state in the menu bar: the logo is green while masir is on.
func (a *app) updateTray(t *mygo.Tray) {
	if t == nil {
		return
	}
	on := a.trayLit()
	if on != a.trayOn {
		a.trayOn = on
		if icon, err := trayIcon(on); err == nil {
			// Off: a template the system draws white on a dark bar and black on a light
			// one. On: green, which it must leave as it is.
			_ = t.SetIcon(icon, !on)
		}
	}
	tip := a.tooltip()
	if tip != a.lastTooltip {
		a.lastTooltip = tip
		t.SetToolTip(tip)
	}
}

// trayProxyCopiedNotice briefly replaces the Copy Proxy Command item's label.
const trayProxyCopiedNotice = "Proxy command copied"

// trayProxyNoticeDuration is how long the copy confirmation stays in the menu.
const trayProxyNoticeDuration = 2 * time.Second

// trayNoticeAfter schedules clearing a transient copy confirmation; tests replace it.
var trayNoticeAfter = time.AfterFunc

// trayNotificationID groups the Windows toasts that confirm tray menu actions:
// a later action replaces the toast of one before it.
const trayNotificationID = "masir-tray"

// trayFeedbackOS is the OS whose tray menu closes on selection and confirms an
// action with a notification. Tests replace it to exercise the Windows path.
var trayFeedbackOS = runtime.GOOS

// showTrayNotification displays a desktop notification; tests replace it.
var showTrayNotification = func(body string) {
	if !mygo.NotificationsSupported() {
		return
	}
	_ = mygo.NewNotification(mygo.NotificationOptions{ID: trayNotificationID, Title: "Masir", Body: body}).Show()
}

// trayFeedback confirms a tray menu action on Windows, where the native menu
// closes when an item is chosen.
func (s *shell) trayFeedback(body string) {
	if trayFeedbackOS == "windows" {
		showTrayNotification(body)
	}
}

// trayFailed reports a tray action that was refused. The menu can't show why, and the
// notice waits for a panel that may not open for hours, so the system shows it too.
func (s *shell) trayFailed(title string, err error) {
	if kind, _, ok := elevationKindOf(err); ok && kind == elevationCancelled {
		return // they closed the password prompt themselves
	}
	if s.a.isPanelHidden() {
		showTrayNotification(title)
	}
}

// trayFooter is the status at the bottom of the tray menu: the connection
// state and its tone for the status dot, the local proxy endpoint and the
// app version.
type trayFooter struct {
	state, tone, proxy, version string
}

// trayConnected is the connection state shown by the tray's Connected toggle:
// while disconnecting it already shows Disconnected, and connecting waits until
// the daemon reports the core running or that it couldn't start.
func (a *app) trayConnected() bool {
	if v, ok := a.pend.power.get(); ok {
		return v
	}
	return a.switchOn() && a.busy != "Disconnecting…"
}

// trayConnectLabel names that toggle.
func (a *app) trayConnectLabel() string {
	switch {
	case !a.trayConnected():
		return "Disconnected"
	case a.connectFailed() && !a.powerSettling():
		return "Couldn't connect"
	}
	return "Connected"
}

// trayFooterState reads what the footer shows now.
func (a *app) trayFooterState() trayFooter {
	state, tone := "Disconnected", "neutral"
	switch {
	case a.reachable && a.powerSettling():
		if a.switchOn() {
			state, tone = "Connected", "healthy"
		}
	case a.busy != "":
		state, tone = a.busy, "degraded"
	case !a.reachable && a.status.GetServiceInstalled() && !a.status.GetServiceRunning():
		state, tone = "Background service stopped", "neutral"
	case !a.reachable && a.startError != "":
		state, tone = "Couldn't start Masir", "degraded"
	case !a.reachable:
		state, tone = "Starting…", "degraded"
	case a.connected():
		state, tone = "Connected", "healthy"
		if a.connection.checked && a.connection.identity == a.connectionIdentity() && !a.connection.testing {
			if _, healthy := a.connectionMessage(); !healthy {
				tone = "degraded"
			}
		}
		if a.exitHopIssue() != "" {
			tone = "degraded"
		}
	case a.connectFailed():
		if a.switchOn() {
			state, tone = "Couldn't connect", "degraded"
		}
	case a.wantsOn():
		state, tone = "Connecting...", "degraded"
	}
	return trayFooter{state: state, tone: tone, proxy: a.trayProxyEndpoint(), version: versionLabel(a.version)}
}

// shortLine is the compact footer for native menus that draw one line: the
// connection state, the app and the version, without the proxy endpoint.
func (f trayFooter) shortLine() string {
	return fmt.Sprintf("%s · Masir · %s", f.state, f.version)
}

// columnsSubtitle is the two-column footer on two lines: the state and proxy
// above the app and version, the left column aligned with the menu text and
// the right column to the menu's right edge. Tabs separate the columns and
// newlines the lines; the macOS KeepOpen view and Windows 11's owner-drawn
// menus parse them.
func (f trayFooter) columnsSubtitle() string {
	return f.state + "\tProxy · " + f.proxy + "\nMasir\t" + f.version
}

// trayProxyEndpoint is the local proxy address the footer shows: the daemon's
// listener when it has one, with wildcard binds normalized to loopback, and
// the configured port otherwise.
func (a *app) trayProxyEndpoint() string {
	host, port := "127.0.0.1", "7890"
	if st := a.status; st != nil {
		if p := st.GetSettings().GetProxyPort(); p != 0 {
			port = strconv.FormatUint(uint64(p), 10)
		}
		if h, p, err := net.SplitHostPort(st.GetProxyAddress()); err == nil {
			if p != "" {
				port = p
			}
			switch h {
			case "", "0.0.0.0", "::":
				h = "127.0.0.1"
			}
			if h != "" {
				host = h
			}
		}
	}
	return net.JoinHostPort(host, port)
}

// proxyEnvCommand returns the command that exports http_proxy and https_proxy to
// the local proxy for goos, using PowerShell on Windows and POSIX shell elsewhere.
func proxyEnvCommand(goos, endpoint string) string {
	proxy := "http://" + endpoint
	if goos == "windows" {
		return fmt.Sprintf(`$env:http_proxy="%s"; $env:https_proxy="%s"`, proxy, proxy)
	}
	return fmt.Sprintf("export http_proxy=%s https_proxy=%s", proxy, proxy)
}

// copyProxyEnv copies the OS-appropriate proxy environment command and briefly
// confirms it on the menu's Copy Proxy Command item.
func (a *app) copyProxyEnv() {
	writeClipboard(proxyEnvCommand(runtime.GOOS, a.trayProxyEndpoint()))
	a.trayNoticeGen++
	gen := a.trayNoticeGen
	a.trayNotice = trayProxyCopiedNotice
	if a.trayNoticeTimer != nil {
		a.trayNoticeTimer.Stop()
		a.trayNoticeTimer = nil
	}
	if a.onTrayMenuChanged != nil {
		a.trayNoticeTimer = trayNoticeAfter(trayProxyNoticeDuration, func() {
			a.post(func() {
				if gen != a.trayNoticeGen {
					return
				}
				a.trayNoticeTimer = nil
				if a.trayNotice != trayProxyCopiedNotice {
					return
				}
				a.trayNotice = ""
				a.syncTrayMenu()
			})
		})
	}
	a.syncTrayMenu()
}

// trayMenuState captures what the tray menu shows, so a persistent tray menu
// (Linux AppIndicator) is rebuilt only when something on it changed.
func (a *app) trayMenuState() string {
	active := ""
	if k, ok := a.activeKey(); ok {
		active = k.sub + "/" + k.cfg
	}
	f := a.trayFooterState()
	return fmt.Sprintf("%s|%s|%s|%s|%t|%d|%d|%d", active, f.columnsSubtitle(), f.tone, a.trayNotice, a.starHistory.Starred, a.favouritesRev, a.serverRowsRev, a.fallback())
}

// syncTrayMenu refreshes the native menu on screen, or rebuilds the persistent Linux one.
func (a *app) syncTrayMenu() {
	if a.onTrayMenuChanged == nil {
		return
	}
	state := a.trayMenuState()
	if state == a.trayMenuSig {
		return
	}
	a.trayMenuSig = state
	a.onTrayMenuChanged()
}

func (a *app) tooltip() string {
	mode := "Tunnel"
	if a.fallback() == pb.Fallback_FALLBACK_DIRECT {
		mode = "Direct"
	}
	if a.trayLit() {
		s := fmt.Sprintf("Masir: Connected · %s", mode)
		if srv, ok := a.active(); ok {
			_, name, _ := serverDisplay(srv)
			if a.exitHopOn() {
				name += " → WARP"
			}
			s += " (" + name + ")"
		}
		return s
	}
	return "Masir: Disconnected · " + mode
}

// trayGreen is the logo while masir is on, the same green as the status dot.
var trayGreen = color.NRGBA{R: 0, G: 214, B: 136, A: 255}

var (
	trayIconOffOnce = sync.OnceValues(func() ([]byte, error) { return renderTrayIcon(false) })
	trayIconOnOnce  = sync.OnceValues(func() ([]byte, error) { return renderTrayIcon(true) })
)

// trayIcon returns the cached PNG bytes for the Masir tray logo.
// Off: black on transparent for the system to tint white on a dark bar and black on a light one.
// On: green, matching the status dot.
func trayIcon(on bool) ([]byte, error) {
	if on {
		return trayIconOnOnce()
	}
	return trayIconOffOnce()
}

func renderTrayIcon(on bool) ([]byte, error) {
	const size, ss = 32, 4 // pixels, and samples per pixel side
	// Follow the white mark in resources/icon.png, with slightly heavier strokes
	// for menu-bar legibility. Give the outer strokes a little extra separation
	// while preserving the compact silhouette and longer middle diagonal.
	const halfW = 4.5 / 2

	lines := [3][2][2]float64{
		{{3.7, 20.0}, {13.4, 10.3}},
		{{7.9, 24.1}, {24.1, 7.9}},
		{{18.6, 21.7}, {28.3, 12.0}},
	}

	distToLines := func(x, y float64) float64 {
		best := math.MaxFloat64
		for _, l := range lines {
			x1, y1 := l[0][0], l[0][1]
			x2, y2 := l[1][0], l[1][1]
			dx, dy := x2-x1, y2-y1
			l2 := dx*dx + dy*dy
			t := math.Max(0, math.Min(1, ((x-x1)*dx+(y-y1)*dy)/l2))
			d := math.Hypot(x-(x1+t*dx), y-(y1+t*dy))
			if d < best {
				best = d
			}
		}
		return best
	}

	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			hits := 0
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := float64(px) + (float64(sx)+0.5)/ss
					y := float64(py) + (float64(sy)+0.5)/ss
					if distToLines(x, y) <= halfW {
						hits++
					}
				}
			}
			if hits > 0 {
				ink := color.NRGBA{A: 255}
				if on {
					ink = trayGreen
				}
				ink.A = uint8(255 * hits / (ss * ss))
				img.SetNRGBA(px, py, ink)
			}
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

package main

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func mainPageGap() float32 { return tw(2.5) }

func (a *app) mainView(p palette) {
	layer := ui.Box().Key("main-layer").Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Width(panelWidth))
	layer.Children(func() {
		col := ui.Column().Key("main-col").Style(style.Padding(12, 12, mainFooterInset)).Style(style.Gap(mainPageGap()), style.NoShrink(true))

		col.Children(func() {
			a.header(p)
			a.banner(p)
			ui.DynamicOn(func() serversState {
				a.uiStatus.Get()
				a.uiSubs.Get()
				return a.serversState()
			}, func(st serversState) {
				switch st {
				case serversNone:
					a.emptyState(p)
				case serversFailed:
					a.loadFailedState(p)
				default:
					a.routingCard(p)
				}
			})
			a.starPromptBanner(p)
			a.footer(p)
		})
		ui.Watch(col.Size().Get, func(size, prev ui.Size) {
			if size.Height > 0 {
				a.mainHeight, a.measuredOpen = size.Height, a.open
				switch {
				case !a.motion.listsSettled():
					a.elseBase = 0 // of a list on its way, and wrong once that is there
				case a.motion.elsePicker.settled():
					a.elseBase = size.Height - a.motion.elsePicker.x*a.elseHeight
				}
				a.measuredStar = a.starPromptInLayout()
				if a.motion.servers.x == 0 && a.motion.rules.x == 0 {
					a.recordClosedHeight(size.Height)
				}
				if pageOf(a.path).main {
					a.settleHeight()
				}
			}
		})
	})
	if pageOf(a.path).main {
		a.settleHeight()
	}
}

// ---- header ----

func (a *app) statusText() (title, subtitle string, color style.Color, pulse bool) {
	return a.statusTextAt(time.Now())
}

func (a *app) statusTextAt(now time.Time) (title, subtitle string, color style.Color, pulse bool) {
	p := a.palette
	switch {
	case !a.reachable && a.status.GetServiceInstalled() && !a.status.GetServiceRunning():
		// A stopped service is the supervisor: nothing will answer until it is started,
		// and the connect switch is the way to start it.
		if a.busy != "" {
			return a.busy, "Starting the background service", p.degraded, true
		}
		return "Disconnected", "The background service is stopped", p.neutral, false
	case !a.reachable && a.startError != "" && a.busy == "":
		return "Couldn't start Masir", "Retrying…", p.degraded, false
	case !a.reachable:
		return "Starting…", "Waiting for the masir daemon", p.degraded, true
	case a.powerSettling() && !a.switchOn():
		return "Disconnected", "Ready to connect", p.neutral, false
	case a.powerSettling() && !a.connected():
		return "Connected", sessionClock(0), p.healthy, false
	case a.busy != "" && a.powerSettling(): // back on before the daemon turned it off
		return "Connected", sessionClock(now.Sub(a.since)), p.healthy, false
	case a.busy == "Disconnecting…":
		return a.busy, "Stopping core...", p.degraded, true
	case a.busy != "":
		return a.busy, "Starting core...", p.degraded, true
	case a.connectFailed():
		// The banner says why. A pulse would promise an end that may never come.
		if a.switchOn() {
			return "Couldn't connect", "Retrying…", p.degraded, false
		}
		return "Disconnected", "Ready to connect", p.neutral, false
	case a.switchOn() != a.connected():
		// The daemon took the choice, and its status is a moment behind.
		if a.switchOn() {
			return "Connecting…", "Starting core...", p.degraded, true
		}
		return "Disconnected", "Ready to connect", p.neutral, false
	case a.connected():
		sub := sessionClock(now.Sub(a.since))
		if a.since.IsZero() {
			sub = sessionClock(0)
		}
		if a.connection.testing {
			return "Connected", "Checking connection…", p.healthy, false
		}
		if a.connection.checked && a.connection.identity == a.connectionIdentity() {
			_, healthy := a.connectionMessage()
			if now.Before(a.connection.resultUntil) {
				sub = a.connectionResult()
			}
			if !healthy {
				return "Connection issue", sub, p.degraded, false
			}
		}
		return "Connected", sub, p.healthy, false
	case a.wantsOn():
		return "Connecting...", "Starting core...", p.degraded, true
	}
	return "Disconnected", "Ready to connect", p.neutral, false
}

// header holds the status, which is made anew as it changes, and the controls, which are
// not: a switch made anew on the click that moves it has nowhere to slide from.
func (a *app) header(p palette) {
	ui.Row().Style(style.Padding(0, tw(0.5), tw(0.5))).Style(style.Gap(tw(2)), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
		a.headerStatus(p)
		ui.Row().Style(style.Align(style.Center), style.Gap(tw(2.5)), style.NoShrink(true)).Children(func() {
			a.powerSwitch(p)
			a.subscriptionsButton(p)
			iconButton("add", iconPlus, "Add Config", p, iconSM, variantGhost, 18).OnClick(func() {
				defer a.refreshUI()
				a.openPage(addSubscriptionPath)
			})
		})
	})
}

func (a *app) powerSwitch(p palette) {
	shown := binding(a, a.switchOn)
	value := ui.NewSignal(a.switchOn())
	ui.Watch(shown, func(on, _ bool) { value.Set(on) })
	nativeSwitchOn(value, "power", "Connect", switchDefault, false, false, p, func(next bool) {
		a.setPower(next)
		a.refreshUI()
		value.Set(a.switchOn()) // a refused choice goes back
	}).Disabled(binding(a, func() bool {
		a.uiSubs.Get()
		// With the daemon down the server list is unknown, but connect can bring it
		// up (starting a stopped service, or a root daemon when none is installed);
		// only a list known to be empty while the daemon answers keeps the switch off. A
		// running connection can always be ended, even once its last server was removed.
		return a.serviceBusy || (!a.switchOn() && a.serversState() == serversNone)
	}))
}

func (a *app) headerStatus(p palette) {
	ui.Dynamic(func() {
		a.uiRevision.Get()
		a.uiStatus.Get()
		c := ui.Current()
		now := c.Now()
		title, _, color, pulse := a.statusTextAt(now)
		if a.connected() {
			if remaining := a.connection.resultUntil.Sub(now); remaining > 0 {
				ui.OnCleanup(c.After(remaining, a.refreshStatus))
			}
		}
		connecting := pulse
		on := a.connected()
		if a.powerSettling() {
			on = a.switchOn()
		}
		detail, _ := a.connectionMessage()
		status := ui.ButtonBase().Key("test-connection").Label("Test connection").Style(style.Align(style.Start), style.Gap(tw(2)), style.Grow(1), style.Basis(0), style.MinWidth(0))
		// A check says something about a connection. Without one, its result shows nowhere.
		canTest := a.connected() && a.reachable && a.busy == ""
		if canTest {
			status.Tooltip(detail + "\nClick to check connection").Style(style.Cursor(style.CursorPointer))
		} else {
			status.Tooltip(detail).Disabled(true)
			if a.busy == "" && !pulse {
				// "Disconnected" is the state, not a control waiting for something.
				status.Style(style.Disabled(style.Opacity(1)))
			}
		}
		status.Children(func() {
			dot := ui.Box().Style(style.Width(tw(2.5)), style.Height(tw(2.5))).Style(style.Radius(tw(1.25)), style.NoShrink(true)).Style(style.Margin(tw(1.5), 0, 0))
			statusDot(dot, color, connecting, on, p)
			ui.Column().Style(style.MinHeight(31), style.Justify(style.Center), style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				label(title, sizeTitle, 17, 600, p.text).Style(style.TextAlign(style.Start), style.SingleLine(true))
				ui.Dynamic(func() {
					a.uiClock.Get()
					c := ui.Current()
					now := c.Now()
					_, sub, _, _ := a.statusTextAt(now)
					if a.connected() && !a.since.IsZero() {
						// The frame scheduler wakes only for the next clock tick.
						ui.OnCleanup(c.After(time.Second-max(0, now.Sub(a.since))%time.Second, a.refreshClock))
					}
					subColor := p.muted
					if on && p.dark {
						subColor = p.text.Alpha(0.65)
					}
					if connecting {
						subColor = p.degraded
					}
					w := 400
					if connecting {
						w = 500
					}
					label(sub, sizeCaption, 14, w, subColor).Style(style.FontFeatures("tnum"), style.SingleLine(true))
				})
			})
		})
		status.OnClick(func() {
			defer a.refreshUI()
			if canTest {
				a.testConnection()
			}
		})
	})
}

// sessionClock keeps the subtitle useful even in the first minute.
func sessionClock(elapsed time.Duration) string {
	seconds := int64(max(0, elapsed) / time.Second)
	return fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
}

// triangle turns a rising 0 to 1 into 0 to 1 to 0, for motion that goes and comes back.
func triangle(t float32) float32 { return float32(1 - math.Abs(float64(2*t-1))) }

// banner shows what the daemon says is wrong with what runs.
func (a *app) banner(p palette) {
	ui.Dynamic(func() {
		a.uiRevision.Get()
		a.uiStatus.Get()
		a.connectionWarnings(p)
		if !a.reachable && a.startError != "" {
			errorBanner(p, "Couldn't start Masir", a.startError, nil)
			return
		}
		if a.status == nil || a.status.LastError == "" || a.status.LastError == a.dismissed {
			return
		}
		title := "Couldn't connect"
		if a.status.GetXrayRunning() {
			title = "Couldn't apply changes"
		}
		errorBanner(p, title, inlineHint(errors.New(a.status.LastError), "check your server and rules, then reconnect"), func() {
			defer a.refreshUI()
			a.dismissed = a.status.LastError
		}, func() {
			why := ui.ButtonBase().Key("banner-troubleshoot").Label("Check for Problems").Style(style.Padding(0), style.AlignSelf(style.Start), style.Cursor(style.CursorPointer))
			why.Children(func() { label("Check for Problems", sizeCaption, 14, 500, p.accent) })
			why.OnClick(func() {
				defer a.refreshUI()
				a.openTroubleshooting()
			})
		})
	})
}

// errorBanner is a card saying what is wrong, with a button to close it if dismiss is set,
// and below the text any more the caller adds.
func errorBanner(p palette, title, detail string, dismiss func(), more ...func()) {
	ui.Row().Style(style.Gap(tw(1.5)), style.Padding(tw(2.5), tw(3)), style.Radius(cardRadius), style.Background(p.errorSurface), style.BorderWidth(1), style.BorderColor(p.errorBorder), style.Align(style.Start)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Gap(tw(1.5))).Children(func() {
			label(title, sizeSubhead, 16, 600, p.errorC)
			label(detail, sizeCaption, 14, 400, p.text).Style(style.MaxLines(4)).Selectable()
			for _, fn := range more {
				fn()
			}
		})
		if dismiss != nil {
			iconButton("dismiss", iconX, "Dismiss", p, iconXS, variantGhost, 11).OnClick(dismiss)
		}
	})
}

// serversState is what the main page knows about the servers.
type serversState int

const (
	// serversShown: there are servers, or it isn't known yet whether there are. Until the
	// first list arrives the page keeps the shape it will most likely have.
	serversShown serversState = iota
	serversNone
	serversFailed // the first list couldn't be loaded; a later one keeps the servers shown
)

func (a *app) serversState() serversState {
	switch {
	case !a.reachable || len(a.subscriptions.servers) > 0:
		return serversShown
	case a.listsLoaded:
		return serversNone
	case a.listsFailed:
		return serversFailed
	}
	return serversShown
}

// serversUnknown reports that no servers show because none have arrived yet, which says
// nothing about whether there are any.
func (a *app) serversUnknown() bool {
	return (!a.reachable || !a.listsLoaded) && len(a.subscriptions.servers) == 0
}

// serversAwaited stands in for the servers while serversUnknown.
const serversAwaited = "Waiting for available servers"

func (a *app) emptyState(p palette) {
	mainNotice(p, iconLayers, p.accent, p.accentSurface, "No Servers Yet", "Add your subscription link, or import a single config.", func() {
		btn := ui.ButtonBase().Key("empty-add").Style(style.Height(36), style.Padding(0, tw(3.5)), style.Radius(tw(2)), style.Background(p.accent), style.Gap(tw(1.5)), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer)).Style(style.Margin(tw(1), 0, 0))
		btn.Children(func() {
			ui.Icon(iconPlus).Style(style.FontSize(15), style.TextColor(style.Hex("#ffffff")))
			label("Add Config", sizeBody, 18, 500, style.Hex("#ffffff"))
		})
		btn.OnClick(func() {
			defer a.refreshUI()
			a.openPage(addSubscriptionPath)
		})
	})
}

// loadFailedState stands where the servers would: the daemon may well have some, so this
// must not read as there being none.
func (a *app) loadFailedState(p palette) {
	mainNotice(p, iconWarning, p.degraded, p.degradedSurface, "Couldn't load your servers", "The background service didn't send the list.", func() {
		ui.DynamicOn(binding(a, func() bool { a.uiSubs.Get(); return a.listsLoading }), func(loading bool) {
			button("retry-lists", "Try Again", true, false, loading, p).Style(style.Margin(tw(1), 0, 0)).OnClick(func() {
				defer a.refreshUI()
				a.refreshLists()
			})
		})
	})
}

// mainNotice is the card in place of the servers and rules when there are none to show.
func mainNotice(p palette, icon *ui.SVG, color, surface style.Color, title, detail string, action func()) {
	ui.Column().Style(style.Align(style.Center), style.Gap(tw(3.5)), style.Padding(tw(6)), style.Radius(cardRadius), style.Background(p.card), style.BorderWidth(1), style.BorderColor(p.borderDefault)).Children(func() {
		ui.Box().Style(style.Width(tw(12)), style.Height(tw(12))).Style(style.Radius(tw(4)), style.Background(surface), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Icon(icon).Style(style.FontSize(24), style.TextColor(color))
		})
		label(title, sizeTitle, 17, 600, p.text)
		label(detail, sizeCaption, 15, 400, p.muted).Style(style.TextAlign(style.Center))
		action()
	})
}

func (a *app) subscriptionsButton(p palette) {
	iconButton("manage-subscriptions", iconLayers, "Subscriptions", p, iconSM, variantGhost, 15).OnClick(func() {
		defer a.refreshUI()
		a.subscriptionPage = subscriptionPageState{}
		a.openPage(subscriptionsPath)
	})
}

// ---- routing card ----

func (a *app) routingCard(p palette) {
	card := ui.Column().Style(style.Radius(cardRadius), style.Background(p.card), style.BorderWidth(1), style.BorderColor(p.borderDefault), style.Overflow(style.Clip), style.NoShrink(true))
	if p.dark {
		card.Style(style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 4, Spread: 0, Color: style.RGBA(0, 0, 0, 0.2)}))
	} else {
		card.Style(style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 3, Spread: 0, Color: style.RGBA(0, 0, 0, 0.05)}))
	}
	card.Children(func() {
		a.serverRow(p)
		a.accordion("servers", a.open == sectionServers, func() { a.serverPicker(p) })
		ui.Box().Style(style.Height(0.7), style.Background(p.borderSubtle), style.NoShrink(true))
		a.rulesHeader(p)
		a.accordion("rules", a.open == sectionRules, func() { a.rulesPanel(p) })
	})
}

// keepOpenListInItsCard lets a list be marked open only while the page has the card it
// unfolds in. That is the card of the servers and the rules, which the page has only while
// it has servers to show (serversState): otherwise a notice is in its place, with no list
// and no header to fold one with. A list still marked open then has its spring run and the
// window grow for rows nobody sees, and come back once the page is measured.
//
// So without the card nothing is open and nothing is on its way, whichever page shows. A
// list that was open in the card is closed as a click on its header closes it: its search,
// its scroll position and the choices under the rules go with the rows, and it stays closed
// when the servers come back, because a list unfolding then would move the window for
// something nobody asked for just now. A list asked for while there is no card is another
// matter: a first subscription is added, and its servers arrive a moment after the page
// that added it asked to show them. That list opens with the card, if the panel is still
// open then (resetForOpen forgets it).
//
// It runs after every change (refreshUI) and before a frame aims the springs, and reports
// whether it changed anything.
func (a *app) keepOpenListInItsCard() bool {
	if a.serversState() == serversShown {
		asked := a.open == sectionNone && a.openAsked != sectionNone
		if asked {
			a.open = a.openAsked
		}
		a.openAsked, a.openInCard = sectionNone, a.open
		return asked
	}
	m := &a.motion
	changed := a.open != sectionNone || a.choosingElse || m.servers != (spring{}) || m.rules != (spring{}) || m.elsePicker != (spring{})
	switch a.open {
	case sectionNone:
	case a.openInCard:
		a.onSectionClosed(a.open)
		a.clearSearch(a.open)
		if pageOf(a.path).main {
			a.closeMenu() // of a row that went with the card
		}
	default:
		a.openAsked = a.open
	}
	a.open, a.openInCard, a.choosingElse = sectionNone, sectionNone, false
	// There is nothing to fold: the card went in one frame, and the window follows the page.
	m.servers, m.rules, m.elsePicker = spring{}, spring{}, spring{}
	if changed {
		// The window may be wherever a list on its way had taken it, which is not what
		// was last asked for at rest: the page's next measurement is asked for again.
		a.askedHeight = 0
	}
	return changed
}

func (a *app) onSectionClosed(s section) {
	a.rememberListScroll(s)
	switch s {
	case sectionServers:
		a.stopFastest()
		a.serverScrollRestored = false
		a.lastServerTop = -1
		a.lastServerQuery = ""
		a.saveGUISettingsDebounced()
	case sectionRules:
		a.choosingElse = false
		a.ruleScrollRestored = false
		a.lastRuleTop = -1
		a.lastRuleEnd = -1
		a.lastRuleQuery = ""
		a.saveGUISettingsDebounced()
	}
}

func (a *app) toggle(s section) {
	defer a.refreshUI()
	if a.open == s {
		a.onSectionClosed(s)
		a.open = sectionNone
		a.clearSearch(s)
	} else {
		if a.open != sectionNone {
			a.onSectionClosed(a.open)
		}
		a.clearSearch(a.open)
		a.open = s
	}
	// The window takes the list's height as it unfolds, and gives it back as it folds: it
	// is one resize with the list's movement, not one after it.
	a.requestHeight()
}

// clearSearch empties the search of a list when it closes, so it opens on the whole list
// next time.
func (a *app) clearSearch(s section) {
	switch s {
	case sectionServers:
		a.query = ""
	case sectionRules:
		a.ruleQuery = ""
	}
}

// maxMainListHeight caps the main view's collapsible server and rules lists; below it,
// each list keeps its no-search height while filtering narrows its rows.
const maxMainListHeight float32 = 300

// panelBar is the search row at the top of the open panels: the field and a button.
func panelBar(p palette, field func(), button func()) {
	ui.Column().Children(func() {
		ui.Box().Style(style.Height(1), style.Background(p.borderSubtle), style.NoShrink(true))
		ui.Row().Style(style.Padding(tw(2)), style.Gap(tw(1)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			field()
			button()
		})
		ui.Box().Style(style.Height(1), style.Background(p.borderSubtle), style.NoShrink(true))
	})
}

// The footer's height and the room under it: toasts keep clear of both.
const (
	mainFooterInset  float32 = 10
	mainFooterHeight float32 = 19.5 // tw(6)
	upToDateFor              = 3 * time.Second
)

// footerStatus is the version, or how a manual update check is going.
func (a *app) footerStatus(p palette) {
	c := ui.Current()
	const upToDate = "Masir is up to date"
	ui.DynamicOn(binding(a, func() string {
		st := &a.updates.state
		switch {
		case st.manualActive || st.manualQueued:
			return "Checking for updates…"
		case st.upToDate:
			return upToDate
		}
		return ""
	}), func(status string) {
		text := status
		if status == "" {
			text = "Masir " + versionLabel(a.version)
		} else {
			c.Announce(status)
		}
		label(text, sizeCaption, 15, 400, p.muted).Style(style.LetterSpacing(0.275))
		if status == upToDate {
			cancel := c.After(upToDateFor, func() {
				a.updates.state.upToDate = false
				a.refreshUI()
			})
			ui.OnCleanup(func() {
				cancel()
				a.updates.state.upToDate = false // said once, wherever the footer went
			})
		}
	})
}

func (a *app) footer(p palette) {
	ui.DynamicOn(binding(a, func() bool { return a.showUpdateControl() }), func(bool) {
		ui.Column().Style(style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Padding(0, tw(0.5), 0)).Style(style.MinHeight(mainFooterHeight), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				if a.showUpdateControl() {
					ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center)).Children(func() {
						a.updateControl(p, false)
					})
				} else {
					a.footerStatus(p)
				}
				ui.Row().Style(style.Gap(tw(2)), style.Align(style.Center)).Children(func() {
					ui.Row().Style(style.Gap(tw(2)), style.Align(style.Center)).Children(func() {
						a.speedLabel(p, "down", a.down, "↓")
						label("•", sizeMicro, 14, 400, p.quaternary)
						a.speedLabel(p, "up", a.up, "↑")
					})
					iconButton("settings", iconSettings, "Settings", p, iconXS, variantGhost, 14).OnClick(func() {
						defer a.refreshUI()
						a.openPage(settingsPath)
					})
				})
			})
		})
	})
}

func versionLabel(v string) string {
	if v == "" || v == "dev" {
		return "dev"
	}
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

// speedLabel shows a speed as the footer does: the number rolls, the unit and arrow stay.
func (a *app) speedLabel(p palette, key string, bps uint64, arrow string) {
	num, unit := speedParts(bps)
	ui.Row().Style(style.Align(style.Center), style.NoShrink(true)).Children(func() {
		rollingNumber(key, num, sizeMicro, 14, 400, p.muted, true, func() string {
			a.uiTraffic.Get()
			v := a.up
			if key == "down" {
				v = a.down
			}
			n, _ := speedParts(v)
			return n
		})
		_ = unit
		ui.Text(func() string {
			a.uiTraffic.Get()
			v := a.up
			if key == "down" {
				v = a.down
			}
			_, u := speedParts(v)
			return u + arrow
		}).Style(style.Font("monospace"), style.FontSize(sizeMicro), style.FixedLineHeight(14), style.TextColor(p.muted))
	})
}

func (a *app) rememberListScroll(s section) {
	switch s {
	case sectionServers:
		if a.query != "" {
			return
		}
		first, last := a.serversList.Visible()
		if first >= 0 && last > first && first < len(a.serverItems) {
			a.serversList.rememberPosition(first)
			a.serverScrollRow = first
			a.serverScrollKey = serverItemKey(a.serverItems[first])
		}
	case sectionRules:
		if a.ruleQuery != "" {
			return
		}
		first, last := a.rulesList.Visible()
		if first >= 0 && last > first && first < len(a.ruleItems) {
			a.rulesList.rememberPosition(first)
			a.ruleScrollRow = first
			a.ruleScrollKey = ruleItemKey(a.ruleItems[first])
		}
	}
}

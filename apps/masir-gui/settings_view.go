package main

import (
	"fmt"
	"runtime"
	"strconv"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (a *app) settingsView(p palette) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Padding(pageInset, tw(4), 0, tw(4)), style.NoShrink(true)).Children(func() {
			a.pageHeader(p, "Settings")
		})
		// The scroll itself runs to the panel's edge, so its bar sits beside the cards
		// instead of over them; the sections keep the same margins inside it.
		ui.ScrollView().Key("settings-scroll").Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).
			ScrollbarInsets(style.Pad(0, 2, 0)).Children(func() {
			ui.Column().Style(style.Gap(tw(3)), style.Padding(0, tw(4), tw(0), tw(4)), style.NoShrink(true)).Children(func() {
				a.advancedSection(p)
				a.dnsSection(p)
				a.loggingSection(p)
				a.troubleshootingSection(p)
				a.privacySection(p)
				a.systemSection(p)
				ui.Column().Key("app").Style(style.Gap(tw(3)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					// Inset a little: text at the very edge looks wider than the cards, whose corners are round.
					ui.Column().Style(style.Width(style.Fill), style.Padding(0, tw(1)), style.Gap(tw(0.5))).Children(func() {
						line := func(build func()) {
							ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Align(style.Center), style.Gap(tw(2))).Children(build)
						}
						version := func(text func() string) ui.Element {
							return ui.Text(func() string { a.uiRevision.Get(); a.uiStatus.Get(); return text() }).Style(style.SingleLine(true), style.MinWidth(0), style.Shrink(1))
						}
						line(func() {
							for _, text := range []func() string{
								func() string { return "GUI " + versionLabel(a.version) },
								func() string { return "Daemon " + versionLabel(a.status.GetVersion()) },
							} {
								version(text).Style(style.FontSize(sizeCaption), style.FixedLineHeight(16), style.FontWeight(500), style.TextColor(p.text))
							}
						})
						line(func() {
							version(func() string {
								if v := a.status.GetXrayVersion(); v != "" {
									return "Xray " + versionLabel(v)
								}
								return "" // unknown until the daemon has answered
							}).Style(style.FontSize(sizeMicro), style.FixedLineHeight(14), style.TextColor(p.muted))
							ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								ui.Link("GitHub ↗", repoURL).Style(style.FontSize(sizeMicro), style.FixedLineHeight(14), style.FontWeight(400), style.TextColor(p.accent))
								label("·", sizeMicro, 14, 400, p.muted).Role(ui.RoleNone)
								licenses := ui.ButtonBase().Key("licenses").Label("Licenses").Style(style.Padding(0), style.Cursor(style.CursorPointer))
								licenses.Children(func() { label("Licenses", sizeMicro, 14, 400, p.accent) })
								licenses.OnClick(func() {
									defer a.refreshUI()
									a.openLicenses()
								})
							})
						})
					})
					ui.Show(binding(a, a.showUpdateControl), func() {
						ui.Row().Style(style.Width(style.Fill), style.Gap(tw(1)), style.Align(style.Center)).Children(func() {
							a.updateControl(p, true)
						})
					})
				})
				ui.Column().Style(style.Padding(0, 0, tw(4))).Children(func() {
					thinButton("quit", "Quit Masir", false, false, false, p).OnClick(func() {
						defer a.refreshUI()
						quit()
					})
				})
			})
		})
	})
}

func (a *app) advancedSection(p palette) {
	titled(p, "ADVANCED", nil, func() {
		cardBox(p, func() {
			always := a.alwaysOnProxy()
			a.settingToggle(p, "always", "Always-on Proxy Port", "A local proxy port always available for apps you configure manually, using your active outbound.", always, func(on bool) {
				a.setAlwaysOnProxy(on)
			})
			cardDivider(p)
			ui.Column().Key("port-row").Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1)), style.NoShrink(true)).Children(func() {
				in := labeledInput(p, "port", "Port Number", &a.portText, "7890", iconHash, p.muted, inputHeight, nil, a)
				in.OnChange(func() { a.portText, a.portErr = digitsOnly(a.portText), ""; a.refreshUI() })
				in.OnSubmit(func() { a.applyPort(); a.refreshUI() })
				in.OnFocus(func(on bool) {
					if on {
						a.portEdited = true
					} else if a.portEdited {
						a.applyPort()
					}
					a.refreshUI()
				})

				a.fieldHint(p, "Mixed SOCKS5 / HTTP", func() string { return a.portErr })
			})
			cardDivider(p)
			lan := a.allowLAN()
			a.settingToggle(p, "lan", "Share on the Network", "Let other devices on your network use the local proxy.", lan, func(on bool) {
				a.setAllowLAN(on)
			})
			cardDivider(p)
			login := a.loginEnabled()
			a.settingToggle(p, "login", "Open at Login", "Start Masir in the "+trayLocation()+" when you sign in.", login, func(on bool) {
				a.setLoginEnabled(on)
			}, func() string {
				if a.loginNeedsApproval {
					return "Allow Masir in Login Items to start at login."
				}
				return ""
			})
			ui.Dynamic(func() {
				a.uiRevision.Get()
				a.uiStatus.Get()
				if a.loginNeedsApproval && runtime.GOOS == "darwin" {
					ui.Row().Style(style.Padding(0, tw(3), tw(2.5))).Children(func() {
						button("login-items", "Open Login Items", false, false, false, p).OnClick(func() {
							defer a.refreshUI()
							if err := openLoginItems(); err != nil {
								a.fail("Couldn't open Login Items: ", err)
							}
						})
					})
				}
			})
			cardDivider(p)
			a.settingToggle(p, "connect-launch", "Connect on Launch", "Reconnect to your last selected server when Masir opens.", a.connectOnLaunchEnabled(), func(on bool) {
				a.setConnectOnLaunch(on)
			}, a.connectOnLaunchHint)
			cardDivider(p)
			a.settingToggle(p, "disconnect-quit", "Disconnect on Quit", "Turn off the connection when you quit Masir.", a.disconnectOnQuitEnabled(), func(on bool) {
				a.setDisconnectOnQuit(on)
			})
			cardDivider(p)
			minutes := a.subInterval()
			a.selectRow(p, "interval", "Refresh Subscriptions",
				"How often masir checks each subscription for new servers.",
				strconv.Itoa(int(minutes)), intervalChoices(minutes), false, func(v string) {
					n, err := strconv.Atoi(v)
					if err != nil {
						return
					}
					a.setSubInterval(uint32(n))
				})
		})
	})
}

// connectOnLaunchHint explains why Connect on Launch is unavailable until the
// background service is installed, enabled and running and Open at Login is on.
func (a *app) connectOnLaunchHint() string {
	if a.connectOnLaunchAvailable() {
		return ""
	}
	st := a.status
	switch {
	case !st.GetServiceInstalled():
		return "Install the Background Service below to connect automatically when Masir opens."
	case !a.loginOn:
		return "Turn on Open at Login above to connect automatically when Masir opens."
	case !st.GetServiceEnabled():
		return "Enable the Background Service below to connect automatically when Masir opens."
	case !st.GetServiceRunning():
		return "Start the Background Service below to connect automatically when Masir opens."
	default:
		return ""
	}
}

// settingToggle is a card row with a title, a subdued switch and a hint under them.
func (a *app) settingToggle(p palette, key, title, hint string, on bool, set func(bool), liveHint ...func() string) {
	ui.Row().Key("toggle-"+key).Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(3)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Column().Style(style.Gap(tw(0.5)), style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(tw(2)), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				label(title, sizeSubhead, 18, 500, p.text)
				sw := nativeSwitch(key, title, on, switchSubdued, false, false, p, func(next bool) {
					defer a.refreshUI()
					set(next)
				}, binding(a, func() bool { return a.settingOn(key, on) }))
				if key == "beta" {
					sw.Disabled(binding(a, func() bool {
						return a.busyUpdate() || a.updates.state.restarting || a.pend.updateChannel.inFlight()
					}))
				}
				if key == "connect-launch" {
					sw.Disabled(binding(a, func() bool {
						return !a.connectOnLaunchAvailable() || a.serviceBusy
					}))
				}
			})
			if len(liveHint) > 0 {
				ui.Dynamic(func() {
					a.uiRevision.Get()
					a.uiStatus.Get()
					text := liveHint[0]()
					if text == "" {
						text = hint
					}
					color := p.muted
					if key == "connect-launch" && !a.connectOnLaunchAvailable() {
						color = p.degraded
					}
					label(text, sizeCaption, 14.85, 400, color)
				})
			} else {
				label(hint, sizeCaption, 14.85, 400, p.muted)
			}
		})
	})
}

// ---- dns, logging and privacy ----

// choice is one option of a drop-down: the value saved, and how it reads.
type choice struct{ value, label string }

var (
	defaultGatewayChoices = []choice{
		{defaultGateway, defaultGateway},
		{"172.19.0.1/30", "172.19.0.1/30"},
		{"192.168.127.1/30", "192.168.127.1/30"},
		{"10.10.10.1/30", "10.10.10.1/30"},
		{"10.0.0.1/30", "10.0.0.1/30"},
		{"10.10.20.1/24", "10.10.20.1/24"}, // the default until 198.18.0.1/30
	}
	defaultIntervalChoices = []choice{
		{"15", "Every 15 minutes"},
		{"30", "Every 30 minutes"},
		{"60", "Every hour"},
		{"180", "Every 3 hours"},
		{"720", "Every 12 hours"},
		{"1440", "Every 24 hours"},
	}
	defaultLogLevelChoices = []choice{
		{"none", "Off"},
		{"error", "Error"},
		{"warning", "Warning"},
		{"info", "Info"},
		{"debug", "Debug"},
	}
	defaultDohChoices = []choice{
		{"https://1.1.1.1/dns-query", "https://1.1.1.1/dns-query"},
		{"https://dns.google/dns-query", "https://dns.google/dns-query"},
		{"https://dns.quad9.net/dns-query", "https://dns.quad9.net/dns-query"},
		{"https://dns.adguard-dns.com/dns-query", "https://dns.adguard-dns.com/dns-query"},
	}
)

// gatewayChoices is the default address, others for a network that uses it, and the earlier
// default. The current value is kept as an option of its own when it is none of them: it came
// from the command line, or from a version that offered others.
func gatewayChoices(current string) []choice {
	for _, o := range defaultGatewayChoices {
		if o.value == current {
			return defaultGatewayChoices
		}
	}
	if current != "" {
		out := make([]choice, 0, len(defaultGatewayChoices)+1)
		out = append(out, choice{current, current})
		return append(out, defaultGatewayChoices...)
	}
	return defaultGatewayChoices
}

// intervalChoices is the subscription refresh interval, in minutes.
func intervalChoices(current uint32) []choice {
	s := strconv.Itoa(int(current))
	for _, o := range defaultIntervalChoices {
		if o.value == s {
			return defaultIntervalChoices
		}
	}
	out := make([]choice, 0, len(defaultIntervalChoices)+1)
	out = append(out, choice{s, intervalLabel(current)})
	return append(out, defaultIntervalChoices...)
}

// intervalLabel reads a refresh interval as the choice row shows it.
func intervalLabel(minutes uint32) string {
	switch {
	case minutes == 720:
		return "Every 12 hours"
	case minutes%1440 == 0:
		return fmt.Sprintf("Every %d day(s)", minutes/1440)
	case minutes%60 == 0:
		return fmt.Sprintf("Every %d hour(s)", minutes/60)
	default:
		return fmt.Sprintf("Every %d minutes", minutes)
	}
}

// logLevelChoices is Xray's log level, quietest first.
func logLevelChoices() []choice { return defaultLogLevelChoices }

// dohChoices is the DNS-over-HTTPS resolvers the app offers; a resolver set from the
// command line is kept as an option of its own.
func dohChoices(current string) []choice {
	for _, o := range defaultDohChoices {
		if o.value == current {
			return defaultDohChoices
		}
	}
	if current != "" {
		out := make([]choice, 0, len(defaultDohChoices)+1)
		out = append(out, choice{current, current})
		return append(out, defaultDohChoices...)
	}
	return defaultDohChoices
}

// labelOf is the label of a choice, or the value itself when it isn't one of them.
func labelOf(opts []choice, value string) string {
	for _, o := range opts {
		if o.value == value {
			return o.label
		}
	}
	return value
}

// selectRow is a card row with a title, a hint and a drop-down of choices. Inline puts the
// value at the row's end; otherwise the drop-down spans the row under the hint, for a
// value too wide to share the line.
func (a *app) selectRow(p palette, key, title, hint, current string, opts []choice, inline bool, set func(string)) {
	selected := ui.NewSignal(labelOf(opts, current))
	ui.Watch(binding(a, func() string { return labelOf(opts, a.settingChoice(key, current)) }), func(v, _ string) { selected.Set(v) })
	draw := func() {
		sel := ui.SelectBase(selected)
		sel.Trigger.Label(title).Style(style.Cursor(style.CursorPointer)).Style(style.Height(inputHeight)).Style(style.Padding(0, 10)).Style(style.Radius(inputRadius)).Style(style.Gap(6)).Style(style.Align(style.Center)).Style(style.Background(p.subdued)).Style(style.BorderWidth(1), style.BorderColor(p.borderDefault))
		if inline {
			sel.Trigger.Style(style.Shrink(0))
		} else {
			sel.Trigger.Style(style.Justify(style.SpaceBetween))
		}
		bg, border, _ := inputColors(p, sel.Trigger.Focused())
		sel.Trigger.Style(style.Background(bg)).Style(style.BorderWidth(1), style.BorderColor(border))
		sel.Trigger.Children(func() {
			glyph := iconGlobe
			switch key {
			case "interval":
				glyph = iconClock
			case "gateway":
				glyph = iconLayers
			case "loglevel":
				glyph = iconTerminal
			}
			ui.Icon(glyph).Style(style.FontSize(14), style.TextColor(p.muted), style.NoShrink(true))
			ui.Text(selected).Style(style.FontSize(sizeSubhead), style.FixedLineHeight(16), style.FontWeight(400), style.TextColor(p.text)).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.SingleLine(true))
			ui.Icon(iconChevronDown).Style(style.FontSize(11), style.TextColor(p.tertiary), style.NoShrink(true))
		})
		sel.Popup(func(panel ui.Element) {
			panel.Style(style.Padding(tw(1))).Style(style.Radius(tw(2))).Style(style.Background(p.popup)).Style(style.BorderWidth(1), style.BorderColor(p.borderDefault))
			if p.dark {
				panel.Style(style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 20, Spread: 0, Color: style.RGBA(0, 0, 0, 0.35)}))
			} else {
				panel.Style(style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 20, Spread: 0, Color: style.RGBA(0, 0, 0, 0.12)}))
			}
			if inline {
				panel.Style(style.MinWidth(tw(40)))
			}
			for _, o := range opts {
				item := sel.Item(o.label).Style(style.Padding(tw(1.5), tw(2))).Style(style.Radius(6)).Style(style.Gap(tw(1.5))).Style(style.Align(style.Center)).Style(style.Cursor(style.CursorPointer))
				item.Style(style.Hover(style.Background(p.accentSurface)))
				item.Children(func() {
					ui.Box().Style(style.Width(12), style.Height(12)).Style(style.NoShrink(true)).Children(func() {
						ui.Show(func() bool { return selected.Get() == o.label }, func() { ui.Icon(iconCheck).Style(style.FontSize(12), style.TextColor(p.accent)) })
					})
					label(o.label, sizeCaption, 16, 500, p.text).Style(style.SingleLine(true))
				})
			}
		})
		sel.Trigger.OnChange(func() {
			defer a.refreshUI()
			for _, o := range opts {
				if o.label == selected.Peek() {
					set(o.value)
					break
				}
			}
		})
	}
	ui.Column().Key("select-"+key).Style(style.Padding(tw(2.5), tw(3)), style.Gap(inputLabelGap), style.NoShrink(true)).Children(func() {
		inputLabel(p, title)
		draw()
		if hint != "" {
			label(hint, sizeCaption, 15, 400, p.muted)
		}
	})
}

// fieldHint is the line under a field: what the field is for, or why its last text wasn't
// saved.
func (a *app) fieldHint(p palette, hint string, problem func() string) {
	c := ui.Current()
	ui.DynamicOn(binding(a, problem), func(problem string) {
		if problem != "" {
			label(problem, sizeCaption, 15, 400, p.errorC)
			c.Announce(problem)
			return
		}
		if hint != "" {
			label(hint, sizeCaption, 15, 400, p.muted)
		}
	})
}

// settingField is a card row with a title, a hint and a text field under them.
func (a *app) settingField(p palette, key, title, hint, placeholder string, f *textSetting, commit func(string)) {
	ui.Column().Key("field-"+key).Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1)), style.NoShrink(true)).Children(func() {
		in := labeledInput(p, key, title, &f.text, placeholder, iconGlobe, p.muted, inputHeight, nil, a)
		a.fieldHint(p, hint, func() string { return f.err })

		in.OnChange(func() { f.err = ""; a.refreshUI() })
		in.OnSubmit(func() { commit(f.text); a.refreshUI() })
		in.OnFocus(func(on bool) {
			if on {
				f.edited = true
			} else if f.edited {
				commit(f.text)
			}
			a.refreshUI()
		})
	})
}

func (a *app) dnsSection(p palette) {
	gateway := a.gateway()
	titled(p, "DNS & GATEWAY", nil, func() {
		cardBox(p, func() {
			a.selectRow(p, "gateway", "TUN Gateway",
				"The tunnel's own address. Pick one that doesn't clash with your network.",
				gateway, gatewayChoices(gateway), false, a.setGateway)
			cardDivider(p)
			doh := a.dohURL()
			a.selectRow(p, "doh", "DNS over HTTPS",
				"Resolves names for proxied traffic, through the proxy.",
				doh, dohChoices(doh), false, a.setDoH)
			cardDivider(p)
			a.settingField(p, "dns", "Bootstrap DNS", "Plain DNS for proxy server names, sent direct. Separate addresses with commas.",
				"1.1.1.1, 8.8.8.8", &a.dns, a.saveBootstrapDNS)
			cardDivider(p)
			a.settingField(p, "tundns", "TUN DNS", "Deprecated: the tunnel advertises Masir's loopback resolver.",
				"Ignored", &a.tunDNS, a.saveTunDNS)
		})
	})
}

// logFollowCommand is how the person watches the daemon's log, which carries Xray's own
// warnings and errors too. It is the v1 panel's live tail, without needing root.
const logFollowCommand = "masir logs --follow"

func (a *app) loggingSection(p palette) {
	level := a.logLevel()
	titled(p, "LOGGING", nil, func() {
		cardBox(p, func() {
			a.selectRow(p, "loglevel", "Xray Log Level", "",
				level, logLevelChoices(), true, a.setLogLevel)
			cardDivider(p)
			ui.Column().Key("follow-log").Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1)), style.NoShrink(true)).Children(func() {
				label("Follow the Log", sizeSubhead, 18, 500, p.text)
				ui.Dynamic(func() {
					a.uiRevision.Get()
					a.uiStatus.Get()
					hint := "Run this command in Terminal to see recent errors and follow new activity."
					if a.logLevel() == "none" {
						hint = "Xray logging is off. You can still follow Masir’s own errors."
					}
					label(hint, sizeCaption, 14.85, 400, p.muted)
				})
				ui.Column().Style(style.Margin(4, 0, 0)).Children(func() {
					commandRow(p, "log", logFollowCommand, "Copy the log command", func() {
						iconButton("log-terminal", iconTerminal, "Open in Terminal", p, iconSM, variantSubtle, 13).OnClick(func() {
							defer a.refreshUI()
							if err := openTerminalIn(logFollowCommand); err != nil {
								a.fail("Couldn't open a terminal: ", err)
							}
						})
					})
				})
				ui.Dynamic(func() {
					a.uiRevision.Get()
					a.uiStatus.Get()
					if !a.cliState().installed {
						label("Install the command line tool below to run it.", sizeCaption, 14, 400, p.degraded)
					}
				})
			})
			cardDivider(p)
			ui.Column().Key("xray-config").Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1)), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(tw(2))).Children(func() {
					label("Xray Config", sizeSubhead, 18, 500, p.text)
					thinButton("open-config", "Open JSON", false, false, false, p).OnClick(func() {
						defer a.refreshUI()
						a.openXrayConfig()
					})
				})
				label("The configuration the daemon is running right now, as masir get-config prints it.",
					sizeCaption, 14.85, 400, p.muted)
			})
		})
	})
}

func (a *app) privacySection(p palette) {
	titled(p, "PRIVACY", nil, func() {
		cardBox(p, func() {
			a.settingToggle(p, "analytics", "Anonymous Analytics",
				"Sends anonymous usage and crash data to help improve Masir. It never includes addresses, names, or the sites you visit.",
				a.analyticsOn(), a.setAnalytics)
			a.analyticsPendingWarning(p, true)
		})
	})
}

type systemSectionKey struct {
	installed, running, enabled, privileged bool
	serviceBusy, serviceBlocked             bool
	cliInstalled, cliOurs, cliOnPath        bool
	cliNeedsShell                           bool
	cliPath, cliDir                         string
	cliBusy                                 bool
}

func (a *app) systemSectionKey() systemSectionKey {
	a.uiRevision.Get()
	a.uiStatus.Get()
	st := a.status
	cli := a.cliState()
	return systemSectionKey{
		installed:      st.GetServiceInstalled(),
		running:        st.GetServiceRunning(),
		enabled:        st.GetServiceEnabled(),
		privileged:     st.GetPrivileged(),
		serviceBusy:    a.serviceBusy,
		serviceBlocked: a.serviceActionBlocked(),
		cliInstalled:   cli.installed,
		cliOurs:        cli.ours,
		cliOnPath:      cli.onPath,
		cliNeedsShell:  cli.needsShell,
		cliPath:        cli.path,
		cliDir:         cli.dir,
		cliBusy:        a.cliBusy,
	}
}

func (a *app) systemSection(p palette) {
	ui.DynamicOn(a.systemSectionKey, func(systemSectionKey) {
		a.systemSectionBody(p)
	})
}
func (a *app) systemSectionBody(p palette) {
	st := a.status
	cli := a.cliState()
	serviceBlocked := a.serviceActionBlocked()
	titled(p, "SYSTEM", nil, func() {
		cardBox(p, func() {
			ui.Column().Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1.5)), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
					label("Background Service", sizeSubhead, 18, 500, p.text)
					switch {
					case st.GetServiceInstalled() && st.GetServiceRunning():
						badge("Active", nil, p.healthy, p.healthySurface, 0, 0)
					case st.GetServiceInstalled() && !st.GetServiceEnabled():
						badge("Disabled", nil, p.degraded, p.degradedSurface, 0, 0)
					case st.GetServiceInstalled():
						badge("Stopped", nil, p.degraded, p.degradedSurface, 0, 0)
					case st.GetPrivileged():
						badge("This Session", nil, p.degraded, p.degradedSurface, 0, 0)
					default:
						badge("Not Installed", nil, p.muted, p.neutralSurface, 0, 0)
					}
				})
				label("Starts the daemon at boot, so connecting in tunnel mode never asks for permission again.", sizeCaption, 14.85, 400, p.muted)
				if st.GetServiceInstalled() && !st.GetServiceEnabled() {
					text := "The system has it turned off, so it won't start at boot."
					if runtime.GOOS == "darwin" {
						text = "The system has it turned off. Allow Masir in Login Items, or start it here."
					}
					label(text, sizeCaption, 14.85, 400, p.degraded)
				}
				ui.Column().Style(style.Gap(tw(1))).Style(style.Margin(4, 0, 0)).Children(func() {
					if st.GetServiceInstalled() {
						if !st.GetServiceRunning() {
							thinButton("service-start", "Start Service", true, serviceBlocked, a.serviceBusy, p).OnClick(func() {
								defer a.refreshUI()
								a.startDaemonService()
							})
						}
						if runtime.GOOS == "darwin" && !st.GetServiceEnabled() {
							thinButton("service-login-items", "Open Login Items", false, false, false, p).OnClick(func() {
								defer a.refreshUI()
								if err := openLoginItems(); err != nil {
									a.fail("Couldn't open Login Items: ", err)
								}
							})
						}
						thinButton("service-remove", "Remove Service", false, serviceBlocked, a.serviceBusy, p).OnClick(func() {
							defer a.refreshUI()
							a.removeDaemonService()
						})
					} else {
						thinButton("service-install", "Install Service", true, serviceBlocked, a.serviceBusy, p).OnClick(func() { a.installDaemonService(); a.refreshUI() })
					}
				})
			})
			cardDivider(p)
			ui.Column().Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1.5)), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
					label("Command Line Tool", sizeSubhead, 18, 500, p.text)
					if cli.installed {
						badge("Installed", nil, p.healthy, p.healthySurface, 0, 0)
					} else {
						badge("Not Installed", nil, p.muted, p.neutralSurface, 0, 0)
					}
				})
				switch {
				case cli.installed && cli.ours:
					label("Use masir in your terminal; the app keeps this command up to date.", sizeCaption, 14.85, 400, p.muted)
				case cli.installed:
					label("masir is already installed at "+cli.path+"; Masir leaves it unchanged.", sizeCaption, 14.85, 400, p.muted)
				default:
					label("Use masir in your terminal; the app sets it up automatically.", sizeCaption, 14.85, 400, p.muted)
				}
				if !cli.installed {
					ui.Column().Style(style.Gap(tw(1))).Style(style.Margin(4, 0, 0)).Children(func() {
						thinButton("cli-install", "Install", true, a.cliBusy, a.cliBusy, p).OnClick(func() {
							defer a.refreshUI()
							a.installCommandLine()
						})
					})
				}
				if cli.needsShell {
					label("Open a new terminal to use masir.", sizeCaption, 14, 400, p.degraded)
				} else if cli.installed && cli.ours && !cli.onPath {
					label("Add "+cli.dir+" to your PATH to run it by name.", sizeCaption, 14, 400, p.degraded)
					mono(cli.path, sizeMicro, 13, 400, p.muted).Style(style.MaxLines(2)).Selectable()
				}
			})
			cardDivider(p)
			a.settingToggle(p, "beta", "Beta Updates",
				"Get pre-releases to try upcoming changes early. Turn off to stay on stable releases.",
				a.betaUpdatesOn(), a.setBetaUpdates)
			cardDivider(p)
			ui.Column().Style(style.Padding(tw(2.5), tw(3)), style.Gap(tw(1.5)), style.NoShrink(true)).Children(func() {
				ui.DynamicOn(binding(a, func() bool { return a.restoreAsked }), func(asked bool) { a.restoreDefaultsControl(p, asked) })
			})
		})
	})
}

// restoreDefaultsControl asks before it overwrites the settings: there is no way back. The
// button that keeps them stands where the first click was, and nothing above it moves.
func (a *app) restoreDefaultsControl(p palette, asked bool) {
	if !asked {
		thinButton("reset-settings", "Restore Defaults", false, false, false, p).OnClick(func() {
			defer a.refreshUI()
			a.restoreAsked, a.restoreAt = true, ui.Current().Now()
		})
		label("Keeps your servers, power state, privacy choice and update channel.", sizeCaption, 14, 400, p.muted)
		return
	}
	thinButton("keep-settings", "Keep Settings", false, false, false, p).OnClick(func() {
		defer a.refreshUI()
		a.restoreAsked = false
	})
	label("Restore all settings? Your servers, power state, privacy choice and update channel stay.", sizeCaption, 14, 500, p.errorC)
	thinButton("confirm-reset-settings", "Restore", false, false, false, p).Style(style.Background(p.errorSurface), style.BorderWidth(1), style.BorderColor(p.errorBorder), style.TextColor(p.errorC), style.Hover(style.Background(p.errorBorder))).OnClick(func() {
		if !confirmReady(a.restoreAt) {
			return
		}
		defer a.refreshUI()
		a.restoreAsked = false
		a.restoreDefaults()
	})
}

func (a *app) settingOn(key string, fallback bool) bool {
	switch key {
	case "always":
		return a.alwaysOnProxy()
	case "lan":
		return a.allowLAN()
	case "login":
		return a.loginEnabled()
	case "connect-launch":
		return a.connectOnLaunchEnabled()
	case "disconnect-quit":
		return a.disconnectOnQuitEnabled()
	case "analytics":
		return a.analyticsOn()
	case "beta":
		return a.betaUpdatesOn()
	}
	return fallback
}
func (a *app) settingChoice(key, fallback string) string {
	switch key {
	case "interval":
		return strconv.Itoa(int(a.subInterval()))
	case "gateway":
		return a.gateway()
	case "doh":
		return a.dohURL()
	case "loglevel":
		return a.logLevel()
	}
	return fallback
}

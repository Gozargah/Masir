package main

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	onboardingCLICommand = "masir --help"
	onboardingInset      = 14
	onboardingControl    = 26
)

func (a *app) onboardingView(p palette) {
	step := binding(a, func() int { return a.onboardingStep })
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		position := func() float32 { return float32(step()) }
		if !a.motion.instant {
			position = ui.Spring(position, ui.SpringOptions{Duration: pageMotionDuration}).Get
		}
		onboardingHeader(position, p)
		// Keep the brand, progress indicator and navigation in place. Only the
		// contents of the scroll viewport move when the current slide changes.
		ui.ScrollView().Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
			ui.DynamicOn(step, func(index int) {
				body := ui.Column().Key(index).Style(style.Padding(4, onboardingInset, 4), style.Gap(6), style.NoShrink(true))
				if !a.motion.instant {
					// Welcome enters and leaves on the left, setup on the right.
					// Continue moves both slides left and Back moves both right.
					offset := float32(6)
					if index == 0 {
						offset = -offset
					}
					body.Style(
						style.Enter(style.X(offset), style.Opacity(0)),
						style.Exit(style.X(offset), style.Opacity(0)),
						ui.Animate(&ui.Transition{
							Animation:    ui.Animation{Spring: ui.SpringOptions{Duration: pageMotionDuration}},
							ExitDuration: pageMotionDuration / 4, ExitEase: easeApp,
							Pose: true, Opacity: true,
						}),
					)
				}
				body.Children(func() {
					if index == 0 {
						a.welcomeSlide(p)
					} else {
						a.setupSlide(p)
					}
				})
			})
		})
		a.onboardingFooter(step, p)
	})
}

func onboardingHeader(position func() float32, p palette) {
	ui.Row().Key("onboarding-header").Style(style.Padding(onboardingInset, onboardingInset, 10), style.Gap(10), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Box().Style(style.Width(34), style.Height(34), style.Radius(9), style.Background(p.accent), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
			ui.Icon(iconMasir).Style(style.FontSize(21), style.TextColor(style.Hex("#ffffff")))
		})
		label("Masir", 20, 24, 600, p.text).Style(style.Grow(1))
		ui.Row().Key("onboarding-progress").Label("Setup progress").Style(style.Align(style.Center), style.Gap(5), style.NoShrink(true)).Children(func() {
			// Both segments follow one spring so their combined width stays
			// constant even if the user goes back before it settles.
			for i := 0; i < onboardingStepCount; i++ {
				weight := func() float32 { return max(0, 1-abs32(position()-float32(i))) }
				ui.Box().Style(
					style.Width(func() float32 { return 5 + 11*weight() }),
					style.Height(5), style.Radius(3),
					style.Background(func() style.Color { return p.quaternary.Mix(p.accent, weight()) }),
				)
			}
		})
	})
}

func onboardingIconButton(key string, icon *ui.SVG, title string, p palette) ui.Element {
	return iconButton(key, icon, title, p, iconSM, variantSubtle, 14).Style(style.Width(onboardingControl), style.Height(onboardingControl), style.Radius(5))
}

func (a *app) onboardingFooter(step func() int, p palette) {
	ui.Row().Style(style.Padding(8, onboardingInset, onboardingInset), style.Align(style.Center), style.Gap(8), style.NoShrink(true)).Children(func() {
		ui.DynamicOn(step, func(index int) {
			if index != 0 {
				onboardingIconButton("onboarding-back", iconBack, "Back", p).OnClick(a.onboardingBack)
			}
		})
		ui.DynamicOn(func() string {
			if step() != 0 && a.needsFirstServer() {
				return "Set up later"
			}
			return "Skip"
		}, func(title string) {
			skip := ui.ButtonBase().Key("onboarding-skip").Label(title).Style(style.Height(onboardingControl), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer))
			skip.Children(func() { label(title, sizeSubhead, 18, 500, p.muted) })
			skip.OnClick(a.skipOnboarding)
		})
		ui.Box().Style(style.Grow(1))
		ui.DynamicOn(func() string {
			if step() == 0 {
				return "Continue"
			}
			if a.needsFirstServer() {
				return "Add Config"
			}
			return "Open Masir"
		}, func(title string) {
			thinButton("onboarding-next", title, true, false, false, p).OnClick(a.onboardingNext)
		})
	})
}

// needsFirstServer reports that there is no server to connect to yet. Until the list has
// arrived nobody knows, and the main page is the one that waits for it.
func (a *app) needsFirstServer() bool {
	a.uiSubs.Get()
	return a.listsLoaded && len(a.subscriptions.servers) == 0
}

func (a *app) welcomeSlide(p palette) {
	ui.Column().Style(style.Padding(4, 0, 8), style.Gap(6)).Children(func() {
		label("Welcome!", 24, 29, 600, p.text)
		label("Closing this panel keeps you connected. Click Masir in the "+trayLocation()+" to reopen it. Quitting disconnects you by default.", sizeSubhead, 17, 400, p.muted)
	})

	cardBox(p, func() {
		feature := func(icon *ui.SVG, fg, bg style.Color, title, detail string, links func()) {
			ui.Row().Style(style.Padding(9, 12, 10), style.Gap(10), style.Align(style.Start)).Children(func() {
				ui.Box().Style(style.Width(24), style.Height(24), style.AlignSelf(style.Start), style.Margin(4, 0, 0), style.Radius(6), style.Background(bg), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Icon(icon).Style(style.FontSize(14), style.TextColor(fg))
				})
				ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
					label(title, sizeSubhead, 16, 600, p.text)
					label(detail, sizeCaption, 15, 400, p.muted)
					if links != nil {
						links()
					}
				})
			})
		}
		feature(iconLayers, p.accent, p.accentSurface, "Subscriptions", "Add a subscription link to import servers and keep them up to date.", nil)
		cardDivider(p)
		feature(iconShuffle, p.healthy, p.healthySurface, "Advanced routing", "Route each app or site separately with full support for Xray routing rules.", func() {
			ui.Link("Create your first rule ↗", "").Style(style.FontSize(sizeCaption), style.FixedLineHeight(17), style.FontWeight(500), style.TextColor(p.accent)).OnClick(func() { a.openGitHubPage(repoURL + "#routing-rules") })
		})
		cardDivider(p)
		feature(iconStar, p.degraded, p.degradedSurface, "Open source", "Your ideas, bug reports and contributions keep Masir going.", func() {
			ui.Row().Style(style.Gap(14), style.Align(style.Center)).Children(func() {
				ui.Link("GitHub ↗", "").Style(style.FontSize(sizeCaption), style.FixedLineHeight(17), style.FontWeight(500), style.TextColor(p.accent)).OnClick(a.openGitHub)
				ui.Link("Issues ↗", "").Style(style.FontSize(sizeCaption), style.FixedLineHeight(17), style.FontWeight(500), style.TextColor(p.accent)).OnClick(func() { a.openGitHubPage(repoURL + "/issues") })
			})
		})
	})
}

func (a *app) onboardingTerminal(p palette) {
	ui.Column().Style(style.Padding(7, 12), style.Gap(3)).Children(func() {
		label("Prefer the terminal?", sizeSubhead, 18, 600, p.text)
		label("Run this to list all commands and options.", sizeCaption, 15, 400, p.muted)
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(onboardingControl), style.Align(style.Center), style.Padding(0, 8), style.Radius(5), style.Background(p.subdued), style.BorderWidth(1), style.BorderColor(p.borderDefault)).Children(func() {
				mono(onboardingCLICommand, sizeCaption, 16, 400, p.text).Style(style.SingleLine(true)).Selectable()
			})
			copyButton("Copy command", onboardingCLICommand, func(icon *ui.SVG, title string) ui.Element {
				return onboardingIconButton("onboarding-cli-copy", icon, title, p)
			})
			onboardingIconButton("onboarding-cli-terminal", iconTerminal, "Open in Terminal", p).OnClick(func() {
				a.async(func() {
					if err := openTerminalIn(onboardingCLICommand); err != nil {
						a.postUI(func() { a.fail("Couldn't open a terminal: ", err) })
					}
				})
			})
		})
	})
}

func (a *app) setupSlide(p palette) {
	label("Connect smoothly", 20, 25, 600, p.text).Style(style.Padding(4, 0, 6))
	cardBox(p, func() { a.onboardingService(p) })
	cardBox(p, func() { a.onboardingTerminal(p) })
	cardBox(p, func() { a.onboardingAnalytics(p) })
	ui.Dynamic(func() {
		next := "Next, open Masir and choose a server to connect."
		switch {
		case a.needsFirstServer():
			next = "Next, add your first subscription to start."
		case len(a.subscriptions.servers) == 0:
			next = "" // the list hasn't arrived, so there is no next step to name
		}
		label(next, sizeCaption, 15, 400, p.muted).Style(style.Padding(4, 2, 0))
	})
}

// serviceHint explains the service below its title; the install action sits
// under the reason it is there.
func (a *app) serviceHint() string {
	switch {
	case !a.status.GetServiceInstalled():
		return "For the best experience, install once to skip repeated Tunnel permission prompts."
	case a.status.GetServiceRunning():
		return "You’re all set. Tunnel can connect without asking for permission each time."
	default:
		return "The service is stopped. Start it in Settings → System to use Tunnel."
	}
}

func (a *app) onboardingService(p palette) {
	ui.Column().Style(style.Padding(8, 12, 10), style.Gap(5)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
			label("Background Service", sizeSubhead, 18, 600, p.text)
			ui.Dynamic(func() {
				a.uiStatus.Get()
				if a.status.GetServiceInstalled() {
					badge("Installed", iconCheck, p.healthy, p.healthySurface, 0, 12)
				}
			})
		})
		ui.Dynamic(func() {
			a.uiStatus.Get()
			label(a.serviceHint(), sizeCaption, 15, 400, p.muted)
		})
		ui.Dynamic(func() {
			a.uiRevision.Get()
			a.uiStatus.Get()
			a.uiUpdates.Get()
			if a.status.GetServiceInstalled() {
				return
			}
			disabled := a.serviceBusy || a.busyUpdate() || a.updates.state.restarting || a.binary == ""
			thinButton("onboarding-service", "Install", true, disabled, a.serviceBusy, p).Style(style.Width(style.Fill)).OnClick(func() {
				a.installDaemonService()
				a.refreshUI()
			})
		})
	})
}

// What Settings says about analytics, and the walkthrough, whose last step has room for two
// lines. docs/telemetry.md, which analyticsDetails opens, lists all that is sent: what these
// promise has to be true there.
const (
	analyticsHint      = "Share anonymous usage and error reports to help fix problems. Never includes the sites you visit or any personal data."
	analyticsShortHint = "Share anonymous usage and error reports. Never the sites you visit or personal data."
)

func analyticsDetails(p palette) {
	ui.Link("What is sent ↗", docsTelemetryURL).Style(style.FontSize(sizeCaption), style.FixedLineHeight(15), style.FontWeight(500), style.TextColor(p.accent))
}

func (a *app) onboardingAnalytics(p palette) {
	ui.Column().Style(style.Padding(7, 12), style.Gap(3)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
			label("Anonymous Analytics", sizeSubhead, 18, 500, p.text)
			nativeSwitch("onboarding-analytics", "Anonymous Analytics", a.analyticsOn(), switchSubdued, false, false, p, func(next bool) {
				a.setAnalytics(next)
				a.refreshUI()
			}, binding(a, a.analyticsOn))
		})
		label(analyticsShortHint, sizeCaption, 15, 400, p.muted)
		analyticsDetails(p)
		a.analyticsPendingWarning(p, false)
	})
}

func (a *app) analyticsPendingWarning(p palette, padded bool) {
	ui.Dynamic(func() {
		a.uiRevision.Get()
		a.uiStatus.Get()
		if !a.analyticsSaveFailed || a.pendingAnalytics == nil {
			return
		}
		row := ui.Row().Key("analytics-pending-warning").Style(style.Align(style.Center), style.Gap(8))
		if padded {
			row.Style(style.Padding(0, tw(3), tw(2.5), tw(3)))
		}
		row.Children(func() {
			label("Not saved to the daemon yet.", sizeCaption, 15, 500, p.errorC)
			ui.Link("Retry", "").Style(style.FontSize(sizeCaption), style.FixedLineHeight(15), style.FontWeight(500), style.TextColor(p.accent)).OnClick(a.retryPendingAnalytics)
		})
	})
}

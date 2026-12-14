package main

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const starPromptHeight = 42

func (a *app) starPromptDelay() time.Duration {
	if a.starPromptUpgrade {
		return 5 * time.Minute
	}
	return 30 * time.Minute
}

func (a *app) healthyConnection(now time.Time) bool {
	if !a.reachable || !a.connected() || a.connection.testing || len(a.subscriptions.servers) == 0 ||
		a.status.GetLastError() != "" || len(a.connectionHealth(now)) > 0 {
		return false
	}
	if key, ok := a.activeLatencyTarget(); ok {
		if ms := a.latency[key]; ms < 0 || ms >= degradedLatencyMS {
			return false
		}
	}
	if a.connection.checked && a.connection.identity == a.connectionIdentity() {
		_, ok := a.connectionMessage()
		return ok
	}
	return true
}

// Only elapsed use is saved. Time with the app closed never counts.
func (a *app) starConnectedTime(now time.Time) time.Duration {
	if a.starConnectedSince.IsZero() {
		return a.starConnected
	}
	return min(a.starPromptDelay(), a.starConnected+max(0, now.Sub(a.starConnectedSince)))
}

// Observe existing connection changes without polling or running extra probes.
func (a *app) trackStarConnection() {
	if a.starPromptDemo || a.starHistory.Starred || a.starConnected >= a.starPromptDelay() {
		return
	}
	now := nowTime()
	if a.healthyConnection(now) {
		if a.starConnectedSince.IsZero() {
			a.starConnectedSince = now
		}
		return
	}
	if !a.starConnectedSince.IsZero() {
		a.starConnected = a.starConnectedTime(now)
		a.starConnectedSince = time.Time{}
		a.saveGUISettingsDebounced()
	}
}

// Decide once at open. Crossing the threshold or connecting while the panel
// is visible must never move the controls under the pointer.
func (a *app) prepareStarPromptForOpen() {
	if a.starPromptDemo {
		a.starPromptEligible = true
		return
	}
	now := nowTime()
	// Reserve the offer before the panel is sized, outside the rendering loop.
	a.starPromptEligible = !a.starPromptShown && a.onboardingDone &&
		a.starHistory.Eligible(now) && a.starConnectedTime(now) >= a.starPromptDelay() &&
		a.canShowStarPrompt() && a.starHistory.ClaimDesktop(a.starPromptDir, now)
}

func (a *app) canShowStarPrompt() bool {
	if a.starPromptDemo {
		return a.path == mainPath
	}
	return a.path == mainPath && a.busy == "" && !a.serviceBusy && !a.showUpdateControl() &&
		!a.updates.state.restarting && a.healthyConnection(nowTime())
}

func (a *app) showStarPrompt() bool {
	return a.starPromptEligible && a.canShowStarPrompt()
}

// The router switches paths before the outgoing main page slides away.
// Keep the row in that page's layout until it leaves the screen.
func (a *app) starPromptInLayout() bool {
	if a.path != mainPath {
		return a.measuredStar
	}
	return a.showStarPrompt()
}

func (a *app) recordStarPromptShown() {
	if a.starPromptDemo || a.starPromptShown || a.starHistory.Starred {
		return
	}
	a.starPromptShown = true
	a.saveGUISettings()
}

func (a *app) dismissStarPrompt() {
	a.starPromptEligible = false
	a.refreshUI()
}

func (a *app) openGitHub() { a.openGitHubPage(repoURL) }

func (a *app) openGitHubPage(url string) {
	a.async(func() {
		if err := openURL(url); err != nil {
			a.postUI(func() { a.fail("Couldn't open GitHub: ", err) })
		}
	})
}

func (a *app) starOnGitHub() {
	dir, history := a.starPromptDir, a.starHistory
	a.async(func() {
		err := openURL(repoURL)
		if err == nil && dir != "" {
			history.Starred = true
			history.Sync(dir)
		}
		a.postUI(func() {
			if err != nil {
				a.fail("Couldn't open GitHub: ", err)
				return
			}
			// A successful handoff to GitHub retires the invitation.
			a.starPromptEligible = false
			if !a.starPromptDemo {
				a.starHistory.Starred = true
				a.starHistory.NextAt = time.Time{}
				a.saveGUISettings()
				if a.onTrayMenuChanged != nil {
					a.onTrayMenuChanged()
				}
			}
			a.notifySuccess("Thank you for supporting Masir")
		})
	})
}

func (a *app) starPromptBanner(p palette) {
	ui.DynamicOn(func() bool {
		a.uiRevision.Get()
		a.uiStatus.Get()
		a.uiSubs.Get()
		a.uiUpdates.Get()
		a.uiLatency.Get()
		return a.starPromptInLayout()
	}, func(visible bool) {
		if !visible {
			if a.starPromptShown {
				a.starPromptEligible = false
			}
			return
		}
		a.recordStarPromptShown()
		ui.Row().Key("star-prompt").Style(style.Height(starPromptHeight), style.Padding(0, 8, 0, 12), style.Gap(7), style.Align(style.Center), style.Radius(cardRadius), style.Background(p.card), style.BorderWidth(1), style.BorderColor(p.borderDefault), style.NoShrink(true)).Children(func() {
			ui.Icon(iconStarFilled).Style(style.FontSize(15), style.TextColor(p.degraded))
			label("Enjoying Masir?", sizeSubhead, 18, 500, p.text).Style(style.Grow(1), style.SingleLine(true))
			thinButton("star-prompt-open", "Star on GitHub ↗", false, false, false, p).Style(style.Padding(0, 8)).OnClick(a.starOnGitHub)
			iconButton("star-prompt-dismiss", iconX, "Dismiss", p, iconSM, variantGhost, 12).OnClick(a.dismissStarPrompt)
		})
	})
}

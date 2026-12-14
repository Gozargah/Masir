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

func (a *app) activeSubscriptionExpiry() (time.Time, bool) {
	id := a.status.GetActiveSubscriptionId()
	if id == "" {
		return time.Time{}, false
	}
	for _, sub := range a.subscriptions.subscriptions {
		if sub.Id == id {
			if ms := sub.GetUsage().GetExpireAtMs(); ms > 0 {
				return time.UnixMilli(ms), true
			}
			return time.Time{}, false
		}
	}
	return time.Time{}, false
}

// Only elapsed use is saved. Time with the app closed or past the active
// subscription's expiry never counts.
func (a *app) starConnectedTime(now time.Time) time.Duration {
	if a.starConnectedSince.IsZero() {
		return a.starConnected
	}
	end := now
	if exp := a.starExpiry; !exp.IsZero() && exp.Before(end) {
		end = exp
	}
	return min(a.starPromptDelay(), a.starConnected+max(0, end.Sub(a.starConnectedSince)))
}

// Observe existing connection changes without polling or running extra probes.
func (a *app) trackStarConnection() {
	if a.starPromptDemo || a.starHistory.Starred || a.starConnected >= a.starPromptDelay() {
		return
	}
	now := nowTime()
	id := a.status.GetActiveSubscriptionId()
	expiry, _ := a.activeSubscriptionExpiry()
	healthy := a.healthyConnection(now)
	if !a.starConnectedSince.IsZero() {
		if healthy && id == a.starSubscription && expiry.Equal(a.starExpiry) {
			return
		}
		// A refresh can reveal an earlier expiry for this same subscription.
		if id == a.starSubscription && !expiry.IsZero() && (a.starExpiry.IsZero() || expiry.Before(a.starExpiry)) {
			a.starExpiry = expiry
		}
		a.starConnected = a.starConnectedTime(now)
		a.starConnectedSince = time.Time{}
		a.saveGUISettingsDebounced()
	}
	if healthy && a.starConnected < a.starPromptDelay() {
		a.starConnectedSince, a.starSubscription, a.starExpiry = now, id, expiry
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
	return a.starPromptEligible && a.path == mainPath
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

var starSyncRetryDelay = 250 * time.Millisecond

func (a *app) retryStarSync(attempts int) {
	if !a.starSyncPending || a.starSyncInFlight || a.starPromptDir == "" || attempts <= 0 {
		return
	}
	a.starSyncInFlight = true
	dir, history := a.starPromptDir, a.starHistory
	a.async(func() {
		synced := false
		for i := range attempts {
			if i > 0 {
				time.Sleep(starSyncRetryDelay)
			}
			if history.Sync(dir) {
				synced = true
				break
			}
		}
		a.postUI(func() {
			a.starSyncInFlight = false
			if history != a.starHistory {
				a.retryStarSync(attempts)
			} else if synced {
				a.starSyncPending = false
			}
		})
	})
}

func (a *app) openGitHub() {
	if a.starSyncPending {
		a.retryStarSync(3)
	}
	a.openGitHubPage(repoURL)
}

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
		synced := dir == ""
		if err == nil && dir != "" {
			history.Starred = true
			synced = history.Sync(dir)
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
				a.starSyncPending = !synced && dir != ""
				a.saveGUISettings()
				if a.starSyncPending {
					a.retryStarSync(5)
				}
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
		return a.starPromptInLayout()
	}, func(visible bool) {
		if !visible {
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

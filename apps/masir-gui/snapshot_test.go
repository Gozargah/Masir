package main

import (
	"bytes"
	"cmp"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// TestSnapshots writes what the panel looks like to PNG files when MASIR_SNAPSHOTS names
// a directory, for looking at without running the app. It checks nothing itself.
func TestSnapshots(t *testing.T) {
	dir := os.Getenv("MASIR_SNAPSHOTS")
	if dir == "" {
		t.Skip("set MASIR_SNAPSHOTS to a directory to write the pictures to")
	}
	tourStep := func(step int) func(*app, *ui.Tester) {
		return func(a *app, _ *ui.Tester) {
			a.onboardingDone = false
			a.onboardingStep = step
			a.status.Settings.Analytics = true
			a.subscriptions.servers = nil
			a.openPage(onboardingPath)
			a.binary = "masir"
			a.refreshUI()
		}
	}
	supportRow := func(a *app, _ *ui.Tester) {
		a.onboardingDone = true
		a.status.Settings.Power = true
		a.status.XrayRunning = true
		a.since = time.Now().Add(-a.starPromptDelay())
		a.starConnected = a.starPromptDelay()
		a.latency[serverKey{"s1", "c1"}] = 95
		bump(a.uiLatency)
		a.prepareStarPromptForOpen()
		a.refreshUI()
	}
	shots := []struct {
		name string
		dark bool
		do   func(a *app, tt *ui.Tester)
	}{
		{"daemon-update", true, func(a *app, tt *ui.Tester) {
			a.version = "0.2.0"
			a.refreshUI()
			a.status.Version = "0.1.0"
			a.refreshUI()
			a.updates.state.bundleOffer = true
			a.refreshUI()
			a.updates.state.phase = updateAvailable
			a.refreshUI()
		}},
		{"update-enter-password", true, func(a *app, tt *ui.Tester) {
			a.updates.state.bundleSync = true
			a.refreshUI()
			a.updates.state.phase = updateAuthorizing
			a.refreshUI()
		}},
		{"rolling-mid", true, func(a *app, tt *ui.Tester) {
			a.latency[serverKey{"s1", "c1"}] = 2075
			a.refreshUI()
			a.rules.rules = append(a.rules.rules, a.rules.rules[0])
			a.refreshUI()
			tt.Frame()
			tt.Advance(110 * time.Millisecond) // part way through the roll
		}},

		{"latency-testing", true, func(a *app, tt *ui.Tester) {
			a.open = sectionServers
			a.refreshUI()
			for _, s := range a.subscriptions.servers {
				a.testing[s.key] = true
				a.refreshUI()
			}
			tt.Frame()
			tt.Advance(latencyPulsePeriod / 2)
		}},
		{"servers-latency-expired", true, func(a *app, tt *ui.Tester) {
			a.open = sectionServers
			a.expireLatency(time.Now())
			a.refreshUI()
		}},
		{"connected-breathe", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Power, a.status.XrayRunning = true, true
			a.refreshUI()
			tt.Frame()
			tt.Advance(1200 * time.Millisecond)
		}},
		{"connecting-pulse", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Power, a.status.XrayRunning = true, false
			a.refreshUI()
			tt.Frame()
			tt.Advance(time.Second)
		}},
		{"connection-disconnected", true, func(a *app, tt *ui.Tester) {}},
		{"header-session-dark", true, headerSessionSnapshot},
		{"header-session-light", false, headerSessionSnapshot},
		{"header-result-expired", true, func(a *app, tt *ui.Tester) {
			headerSessionSnapshot(a, tt)
			a.connection = connectionState{checked: true, internetOK: true, proxyOK: true, proxyTested: true, identity: a.connectionIdentity(), resultUntil: time.Now().Add(-time.Second)}
			a.refreshUI()
		}},
		{"connection-tunnel", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Power = true
			a.refreshUI()
			a.status.Settings.Tun = true
			a.refreshUI()
			a.status.XrayRunning = true
			a.refreshUI()
			a.status.TunRunning = true
			a.refreshUI()
			a.status.ProxyRunning = true
			a.refreshUI()
			a.status.ProxyAddress = "127.0.0.1:7890"
			a.refreshUI()
			a.status.UptimeSeconds = 3661
			a.refreshUI()
		}},
		{"connection-healthy", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Power = true
			a.refreshUI()
			a.status.XrayRunning = true
			a.refreshUI()
			a.status.TunRunning = true
			a.refreshUI()
			a.status.ProxyRunning = true
			a.refreshUI()
			a.status.ProxyAddress = "127.0.0.1:7890"
			a.refreshUI()
			a.connection = connectionState{resultUntil: time.Now().Add(3 * time.Second), checked: true, internetOK: true, proxyOK: true, proxyTested: true, identity: a.connectionIdentity()}
			a.refreshUI()
		}},
		{"connection-proxy-failed", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Power = true
			a.refreshUI()
			a.status.XrayRunning = true
			a.refreshUI()
			a.status.TunRunning = true
			a.refreshUI()
			a.status.ProxyRunning = true
			a.refreshUI()
			a.status.ProxyAddress = "127.0.0.1:7890"
			a.refreshUI()
			a.connection = connectionState{resultUntil: time.Now().Add(3 * time.Second), checked: true, internetOK: true, proxyTested: true, identity: a.connectionIdentity()}
			a.refreshUI()
		}},
		{"connection-names-fail", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Power = true
			a.status.XrayRunning, a.status.TunRunning = true, true
			a.status.ProxyRunning, a.status.ProxyAddress = true, "127.0.0.1:7890"
			a.refreshUI()
			a.connection = connectionState{resultUntil: time.Now().Add(3 * time.Second), checked: true, internetOK: true, proxyOK: true, proxyTested: true, namesFail: true, identity: a.connectionIdentity()}
			a.refreshUI()
		}},
		{"connection-testing", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Power = true
			a.refreshUI()
			a.status.XrayRunning = true
			a.refreshUI()
			a.connection.testing = true
			a.refreshUI()
		}},
		{"servers-refresh-failed", true, func(a *app, tt *ui.Tester) {
			a.subscriptions.subscriptions[0].LastError = "Provider could not be reached"
			a.refreshUI()
			a.open = sectionServers
			a.refreshUI()
		}},
		{"subscriptions-scrollbar", true, func(a *app, tt *ui.Tester) {
			subscriptionSnapshotData(a)
			a.openPage(subscriptionsPath)
			tt.Frame()
			tt.Advance(time.Second)
			tt.MoveTo(ui.Point{X: panelWidth - 5, Y: 200})
		}},

		{"rule-pinned-dark", true, func(a *app, tt *ui.Tester) {
			a.newRule()
			a.rulePage.target = "config:s1/c2"
			a.refreshUI()
		}},
		{"rule-pinned-light", false, func(a *app, tt *ui.Tester) {
			a.newRule()
			a.rulePage.target = "config:s1/c2"
			a.refreshUI()
		}},
		{"rule-pinned-choice", true, func(a *app, tt *ui.Tester) {
			a.newRule()
			a.rulePage.target = "config:s1/c2"
			a.rulePage.expanded = "destination"
			a.refreshUI()
		}},
		{"rule-server-gone", true, func(a *app, tt *ui.Tester) {
			r := a.rules.rules[0]
			r.Target, r.TargetName, r.FellBack, r.ResolvedOutboundTag = "config:s1/gone", "Berlin", true, "block"
			a.openRule(r)
		}},
		{"rules-server-gone", false, func(a *app, tt *ui.Tester) {
			r := a.rules.rules[0]
			r.Target, r.TargetName, r.FellBack, r.ResolvedOutboundTag = "config:s1/gone", "Berlin", true, "block"
			_ = tt.Click("RULES")
		}},
		{"rule-new-dark", true, func(a *app, tt *ui.Tester) { a.newRule() }},
		{"rule-new-light", false, func(a *app, tt *ui.Tester) { a.newRule() }},
		{"rule-edit-dark", true, func(a *app, tt *ui.Tester) { a.editRule(a.rules.rules[0]) }},
		{"rule-edit-light", false, func(a *app, tt *ui.Tester) { a.editRule(a.rules.rules[0]) }},
		{"rule-delete-confirmation", true, func(a *app, tt *ui.Tester) {
			a.editRule(a.rules.rules[0])
			a.rulePage.removing = true
			a.refreshUI()
		}},
		{"rule-swipe-confirmation", true, func(a *app, tt *ui.Tester) {
			_ = tt.Click("RULES")
			sw := a.swipeFor("r1")
			sw.x, sw.open, sw.confirmRemove = -swipeWidth, true, true
		}},
		{"rule-tooltip-dark", true, func(a *app, tt *ui.Tester) { a.editRule(a.rules.rules[0]) }},
		{"rule-tooltip-light", false, func(a *app, tt *ui.Tester) { a.editRule(a.rules.rules[0]) }},
		{"rule-details", true, func(a *app, tt *ui.Tester) { a.openRule(a.rules.rules[0]) }},
		{"rule-condition", true, func(a *app, tt *ui.Tester) {
			a.newRule()
			a.rulePage.expanded = "domain"
			a.refreshUI()
			a.rulePage.domainMode = 1
			a.refreshUI()
			a.rulePage.values["domain"] = "domain:example.com\nfull:work.example.org"
			a.refreshUI()
		}},
		{"rule-destination", true, func(a *app, tt *ui.Tester) {
			a.newRule()
			a.rulePage.expanded = "destination"
			a.refreshUI()
		}},
		{"rule-apps", true, func(a *app, tt *ui.Tester) {
			a.newRule()
			a.ruleApps = ruleAppState{selected: map[string]bool{"/Applications/Safari.app/": true}, all: []ruleApp{{Name: "Safari", Path: "/Applications/Safari.app/", Icon: "/Applications/Safari.app", Running: true}, {Name: "Terminal", Path: "/System/Applications/Utilities/Terminal.app/", Icon: "/System/Applications/Utilities/Terminal.app", Running: true}}}
			a.refreshUI()
			a.filterRuleApps()
			a.rulePage.expanded = "process"
			a.refreshUI()
		}},
		{"subscriptions-overview-dark", true, func(a *app, tt *ui.Tester) { subscriptionSnapshotData(a); a.openPage(subscriptionsPath) }},
		{"subscriptions-overview-light", false, func(a *app, tt *ui.Tester) { subscriptionSnapshotData(a); a.openPage(subscriptionsPath) }},
		{"subscriptions-order-dark", true, subscriptionOrderSnapshot},
		{"subscriptions-order-light", false, subscriptionOrderSnapshot},
		{"subscription-skipped", true, func(a *app, tt *ui.Tester) {
			s := a.subscriptions.subscriptions[0]
			s.Configs = s.Configs[:min(2, len(s.Configs))]
			s.Configs[1].Warning = "This server needs the obfs-local plugin, which Masir doesn't support, so it probably won't connect."
			s.SkippedCount = 2
			s.Skipped = []*pb.SkippedServer{{Name: "Paris TUIC", Protocol: "tuic", Reason: "Masir doesn't support TUIC"}, {Reason: "it asks to skip certificate checks, which Masir doesn't allow"}}
			a.openSubscription(s.Id)
		}},
		{"subscriptions-healthy", true, func(a *app, tt *ui.Tester) {
			s := a.subscriptions.subscriptions[0]
			s.Url = "https://provider.example/sub"
			s.UpdateIntervalMinutes = 720
			s.Usage = &pb.Usage{DownloadBytes: 40e9, TotalBytes: 100e9, ExpireAtMs: time.Now().Add(30 * 24 * time.Hour).UnixMilli()}
			a.openPage(subscriptionsPath)
		}},
		{"subscriptions-empty", true, func(a *app, tt *ui.Tester) {
			a.subscriptions.subscriptions = nil
			a.refreshUI()
			a.openPage(subscriptionsPath)
		}},
		{"subscriptions-failing", true, func(a *app, tt *ui.Tester) {
			a.subscriptions.subscriptions[0].LastError = "Provider could not be reached. Existing nodes kept."
			a.refreshUI()
			a.openPage(subscriptionsPath)
		}},
		{"subscriptions-expired", true, func(a *app, tt *ui.Tester) {
			a.subscriptions.subscriptions[0].Usage = &pb.Usage{ExpireAtMs: 1, DownloadBytes: 100e9, TotalBytes: 100e9}
			a.refreshUI()
			a.openPage(subscriptionsPath)
		}},
		{"subscription-details", true, func(a *app, tt *ui.Tester) { a.openSubscription("s1") }},
		{"subscription-details-light", false, func(a *app, tt *ui.Tester) { a.openSubscription("s1") }},
		{"subscription-details-inactive", true, func(a *app, tt *ui.Tester) {
			a.status.ActiveSubscriptionId = "other"
			a.refreshUI()
			a.subscriptions.subscriptions[0].UpdateIntervalMinutes = 15
			a.refreshUI()
			a.openSubscription("s1")
		}},
		{"subscription-details-failed", true, func(a *app, tt *ui.Tester) {
			a.subscriptions.subscriptions[0].LastError = "The provider could not be reached. Existing servers have been kept."
			a.refreshUI()
			a.openSubscription("s1")
		}},
		{"subscription-details-populated", true, func(a *app, tt *ui.Tester) {
			s := a.subscriptions.subscriptions[0]
			s.Url = "https://primary.example/sub"
			s.UpdateIntervalMinutes = 15
			s.UpdatedAtMs = time.Now().Add(-3 * time.Minute).UnixMilli()
			s.Usage = &pb.Usage{DownloadBytes: 42e9, TotalBytes: 100e9, ExpireAtMs: time.Now().Add(30 * 24 * time.Hour).UnixMilli()}
			s.Configs = append(s.Configs, manyConfigs(20)...)
			a.openSubscription("s1")
		}},
		{"subscription-details-order-dark", true, subscriptionServersOrderSnapshot},
		{"subscription-details-order-light", false, subscriptionServersOrderSnapshot},
		{"subscription-details-reset-dark", true, subscriptionResetSnapshot},
		{"subscription-details-reset-light", false, subscriptionResetSnapshot},
		{"subscription-order-reset", true, func(a *app, tt *ui.Tester) {
			a.openSubscription("s1")
			tt.Frame()
			a.raiseNotice("Order reset", notice{title: "Order reset", kind: "success", timeout: time.Minute})
			tt.Frame()
		}},
		{"subscriptions-refresh-failed", true, func(a *app, tt *ui.Tester) {
			a.openPage(subscriptionsPath)
			tt.Frame()
			a.reportFailedRefreshes([]failedRefresh{
				{"s1", "Primary", "Couldn't reach the provider. Your saved servers are still available."},
				{"s2", "Work", "Couldn't reach the provider. Your saved servers are still available."},
			})
			tt.Frame()
		}},
		{"subscriptions-refreshing", true, func(a *app, tt *ui.Tester) {
			subscriptionSnapshotData(a)
			a.subscriptionRefreshing = map[string]bool{"s1": true}
			a.refreshUI()
			a.openPage(subscriptionsPath)
		}},
		{"subscription-edit", true, func(a *app, tt *ui.Tester) {
			a.openSubscription("s1")
			a.openSubscriptionEdit()
			a.subscriptionPage.name = "marzban"
			a.refreshUI()
			a.subscriptionPage.url = "https://provider.example/sub"
			a.refreshUI()
			a.subscriptionPage.interval = "0"
			a.refreshUI()
		}},
		{"subscription-edit-error", true, func(a *app, tt *ui.Tester) {
			a.openSubscription("s1")
			a.openSubscriptionEdit()
			a.subscriptionPage.err = "Enter an interval in whole minutes, or 0 for automatic."
			a.refreshUI()
		}},
		{"local-servers-menu-dark", true, func(a *app, tt *ui.Tester) { localServersSnapshot(a, tt, "Use Home VPS") }},
		{"local-servers-menu-light", false, func(a *app, tt *ui.Tester) { localServersSnapshot(a, tt, "Use Home VPS") }},
		{"provider-server-menu", true, func(a *app, tt *ui.Tester) { localServersSnapshot(a, tt, "Use 🇩🇪 Deutschland") }},
		{"edited-server-rows-dark", true, func(a *app, tt *ui.Tester) { editedServerSnapshot(a, tt); tt.Advance(time.Second) }},
		{"edited-server-rows-light", false, func(a *app, tt *ui.Tester) { editedServerSnapshot(a, tt); tt.Advance(time.Second) }},
		{"edited-server-menu", true, func(a *app, tt *ui.Tester) {
			localServersSnapshot(a, tt, editedServerSnapshot(a, tt))
		}},
		{"add-config-dark", true, func(a *app, tt *ui.Tester) {
			a.localServers = true
			a.openPage(addSubscriptionPath)
		}},
		{"add-config-light", false, func(a *app, tt *ui.Tester) {
			a.localServers = true
			a.openPage(addSubscriptionPath)
		}},
		{"add-config-filled-dark", true, func(a *app, tt *ui.Tester) {
			a.localServers = true
			a.configText = "vless://id@example.com:443#Home"
			a.openPage(addSubscriptionPath)
		}},
		{"add-config-error-light", false, func(a *app, tt *ui.Tester) {
			a.localServers = true
			a.configText = "vless://id@example.com?security=tls#Home"
			a.configError = "VLESS link is missing server port."
			a.openPage(addSubscriptionPath)
		}},
		{"removed-disconnected", true, func(a *app, tt *ui.Tester) { removeSelected(a, false) }},
		{"removed-connected", true, func(a *app, tt *ui.Tester) { removeSelected(a, true) }},
		{"main-light", false, func(a *app, tt *ui.Tester) {}},
		{"main-dark", true, func(a *app, tt *ui.Tester) {}},
		{"main-direct-dark", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Fallback = pb.Fallback_FALLBACK_DIRECT
			a.refreshUI()
		}},
		{"main-rule-icons-dark", true, func(a *app, tt *ui.Tester) {
			a.rules.rules = iconRules(`{"domain":["geosite:category-ads-all"]}`, `{"domain":["domain:bank.test"]}`, `{"domain":["geosite:category-ir"]}`, `{"ip":["geoip:de"]}`, `{"port":"25"}`, `{"domain":["domain:netflix.com"]}`, `{"domain":["domain:telegram.org"]}`)
			a.rulesRev++
			a.refreshUI()
		}},
		{"main-rule-icons-light", false, func(a *app, tt *ui.Tester) {
			a.rules.rules = iconRules(`{"domain":["geosite:category-ads-all"]}`, `{"domain":["domain:bank.test"]}`, `{"domain":["geosite:category-ir"]}`, `{"ip":["geoip:de"]}`, `{"port":"25"}`, `{"domain":["domain:netflix.com"]}`, `{"domain":["domain:telegram.org"]}`)
			a.rulesRev++
			a.refreshUI()
		}},
		{"main-rule-pictures-dark", true, func(a *app, tt *ui.Tester) { withRulePictures(a) }},
		{"rules-pictures-dark", true, func(a *app, tt *ui.Tester) { withRulePictures(a); tt.Frame(); _ = tt.Click("RULES") }},
		{"main-paused-dark", true, func(a *app, tt *ui.Tester) { a.setRulesEnabled(false) }},
		{"rules-else-choices-dark", true, func(a *app, tt *ui.Tester) { _ = tt.Click("RULES"); tt.Frame(); _ = tt.Click("Everything else") }},
		{"rules-else-choices-direct-dark", true, func(a *app, tt *ui.Tester) {
			a.status.Settings.Fallback = pb.Fallback_FALLBACK_DIRECT
			_ = tt.Click("RULES")
			a.choosingElse = true
			a.refreshUI()
		}},
		{"rules-else-choices-light", false, func(a *app, tt *ui.Tester) {
			a.status.Settings.Fallback = pb.Fallback_FALLBACK_DIRECT
			_ = tt.Click("RULES")
			a.choosingElse = true
			a.refreshUI()
		}},
		{"rules-paused-dark", true, func(a *app, tt *ui.Tester) {
			a.setRulesEnabled(false)
			tt.Frame()
			_ = tt.Click("RULES, PAUSED")
		}},
		{"rules-none-direct-dark", true, func(a *app, tt *ui.Tester) {
			a.rules.rules = nil
			a.rulesRev++
			a.status.Settings.Fallback = pb.Fallback_FALLBACK_DIRECT
			a.refreshUI()
			tt.Frame()
			_ = tt.Click("NO RULES")
		}},
		{"servers-dark", true, func(a *app, tt *ui.Tester) { _ = tt.Click(ltr("United Kingdom")) }},
		{"servers-favourites-dark", true, func(a *app, tt *ui.Tester) {
			a.toggleFavourite(serverKey{"s1", "c2"})
			_ = tt.Click(ltr("United Kingdom"))
			tt.Frame()
			tt.Advance(50 * time.Millisecond)
		}},
		{"servers-favourites-light", false, func(a *app, tt *ui.Tester) {
			a.toggleFavourite(serverKey{"s1", "c2"})
			_ = tt.Click(ltr("United Kingdom"))
			tt.Frame()
			tt.Advance(50 * time.Millisecond)
		}},
		{"servers-drag-dark", true, serverOrderSnapshot},
		{"servers-drag-light", false, serverOrderSnapshot},
		{"rules-dark", true, rulesSnapshot(nil)},
		{"rules-light", false, rulesSnapshot(nil)},
		{"rules-search", true, rulesSnapshot(func(a *app, tt *ui.Tester) { a.ruleQuery = "ir"; a.refreshUI() })},
		{"rules-end-dark", true, rulesSnapshot(endOfRulesSnapshot)},
		{"rules-end-light", false, rulesSnapshot(endOfRulesSnapshot)},
		{"rules-drag-dark", true, rulesSnapshot(dragRuleSnapshot)},
		{"rules-drag-light", false, rulesSnapshot(dragRuleSnapshot)},
		{"settings-dark", true, func(a *app, tt *ui.Tester) { _ = tt.Click("Settings") }},
		{"settings-middle", true, func(a *app, tt *ui.Tester) {
			_ = tt.Click("Settings")
			tt.Advance(time.Second)
			tt.Scroll(ui.Point{X: panelWidth / 2, Y: 300}, 0, 430)
			tt.Advance(time.Second)
		}},
		{"settings-logging", true, func(a *app, tt *ui.Tester) {
			_ = tt.Click("Settings")
			tt.Advance(time.Second)
			tt.Scroll(ui.Point{X: panelWidth / 2, Y: 300}, 0, 780)
			tt.Advance(time.Second)
		}},
		{"settings-select", true, func(a *app, tt *ui.Tester) {
			_ = tt.Click("Settings")
			tt.Advance(time.Second)
			tt.Scroll(ui.Point{X: panelWidth / 2, Y: 300}, 0, 780)
			tt.Advance(time.Second)
			_ = tt.Click("Warning") // the log level select's trigger
			tt.Advance(100 * time.Millisecond)
		}},
		{"update-available", true, func(a *app, tt *ui.Tester) {
			a.updates.state.rel = &pb.ReleaseInfo{CurrentVersion: "0.1.0", LatestVersion: "v0.2.0", Available: true, CheckedAtMs: time.Now().UnixMilli()}
			a.refreshUI()
			a.updates.state.phase = updateAvailable
			a.refreshUI()
		}},
		{"update-downloading", true, func(a *app, tt *ui.Tester) {
			a.updates.state.rel = &pb.ReleaseInfo{CurrentVersion: "0.1.0", LatestVersion: "v0.2.0", Available: true, CheckedAtMs: time.Now().UnixMilli()}
			a.refreshUI()
			a.updates.state.job = &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesDone: 42, BytesTotal: 100}
			a.refreshUI()
			a.updates.state.parts, a.updates.state.phase = 2, updateDownloading
			a.refreshUI()
		}},
		{"update-paused", true, func(a *app, tt *ui.Tester) {
			a.updates.state.rel = &pb.ReleaseInfo{CurrentVersion: "0.1.0", LatestVersion: "v0.2.0", Available: true, CheckedAtMs: time.Now().UnixMilli()}
			a.refreshUI()
			a.updates.state.job = &pb.UpdateJob{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, State: pb.UpdateState_UPDATE_STATE_PAUSED, BytesDone: 42, BytesTotal: 100}
			a.refreshUI()
			a.updates.state.parts, a.updates.state.phase = 2, updatePaused
			a.refreshUI()
		}},
		{"update-app-downloading", true, func(a *app, tt *ui.Tester) {
			a.updates.state.rel = &pb.ReleaseInfo{CurrentVersion: "0.1.0", LatestVersion: "v0.2.0", Available: true, CheckedAtMs: time.Now().UnixMilli()}
			a.refreshUI()
			a.updates.state.parts, a.updates.state.phase = 2, updateAppDownloading
			a.refreshUI()
			a.updates.state.progress, a.updates.state.total = 74, 100
			a.refreshUI()
		}},
		{"update-downloading-single", true, func(a *app, tt *ui.Tester) {
			a.updates.state.parts, a.updates.state.phase = 1, updateAppDownloading
			a.refreshUI()
			a.updates.state.progress, a.updates.state.total = 42, 100
			a.refreshUI()
		}},
		{"update-downloading-full", true, func(a *app, tt *ui.Tester) {
			a.updates.state.parts, a.updates.state.phase = 1, updateAppDownloading
			a.refreshUI()
			a.updates.state.progress, a.updates.state.total = 100, 100
			a.refreshUI()
		}},
		{"update-package-downloading", true, func(a *app, tt *ui.Tester) {
			a.updates.state.block, a.updates.state.pkgSync, a.updates.state.parts = blockPackageDeb, true, 1
			a.refreshUI()
			a.updates.state.phase = updateAppDownloading
			a.refreshUI()
			a.updates.state.progress, a.updates.state.total = 42, 100
			a.refreshUI()
		}},
		{"update-package-verifying", true, func(a *app, tt *ui.Tester) {
			a.updates.state.block, a.updates.state.pkgSync, a.updates.state.parts = blockPackageDeb, true, 1
			a.refreshUI()
			a.updates.state.phase = updateVerifying
			a.refreshUI()
		}},
		{"update-ready", true, func(a *app, tt *ui.Tester) {
			a.updates.state.phase = updateReady
			a.refreshUI()
		}},
		{"update-package-password", true, func(a *app, tt *ui.Tester) {
			a.updates.state.block, a.updates.state.pkgSync, a.updates.state.parts = blockPackageDeb, true, 1
			a.refreshUI()
			a.updates.state.phase = updateAuthorizing
			a.refreshUI()
		}},
		{"update-package-installing", true, func(a *app, tt *ui.Tester) {
			a.updates.state.block, a.updates.state.pkgSync, a.updates.state.parts = blockPackageDeb, true, 1
			a.refreshUI()
			a.updates.state.phase = updateAppInstalling
			a.refreshUI()
		}},
		{"update-package-restarting", true, func(a *app, tt *ui.Tester) {
			a.updates.state.block, a.updates.state.pkgSync, a.updates.state.parts = blockPackageDeb, true, 1
			a.refreshUI()
			a.updates.state.phase = updateRestarting
			a.refreshUI()
		}},
		{"update-package-failed", true, func(a *app, tt *ui.Tester) {
			a.updates.state.block, a.updates.state.pkgSync, a.updates.state.parts = blockPackageDeb, true, 1
			a.refreshUI()
			a.updates.state.pkgSync = false
			a.refreshUI()
			a.updates.state.phase = updateFailed
			a.refreshUI()
			a.updates.state.err = "Another installer is running. Try again in a minute."
			a.refreshUI()
		}},
		{"settings-update", true, func(a *app, tt *ui.Tester) {
			_ = tt.Click("Settings")
			tt.Advance(time.Second)
			a.updates.state.rel = &pb.ReleaseInfo{CurrentVersion: "0.1.0", LatestVersion: "v0.2.0", Available: true, CheckedAtMs: time.Now().UnixMilli()}
			a.refreshUI()
			a.updates.state.phase = updateAvailable
			a.refreshUI()
			tt.Scroll(ui.Point{X: panelWidth / 2, Y: 400}, 0, 1200)
			tt.Advance(time.Second)
		}},
		{"system-dark", true, func(a *app, tt *ui.Tester) {
			_ = tt.Click("Settings")
			tt.Advance(time.Second)
			tt.Scroll(ui.Point{X: panelWidth / 2, Y: 420}, 0, 1200)
			tt.Advance(100 * time.Millisecond)
		}},
		{"add-dark", true, func(a *app, tt *ui.Tester) { a.openPage(addSubscriptionPath) }},
		{"troubleshooting-healthy-dark", true, troubleshootingSnapshot(true, nil)},
		{"troubleshooting-healthy-light", false, troubleshootingSnapshot(true, nil)},
		{"troubleshooting-off-dark", true, troubleshootingSnapshot(false, offResults)},
		{"troubleshooting-problems-dark", true, troubleshootingSnapshot(true, brokenResults)},
		{"troubleshooting-problems-light", false, troubleshootingSnapshot(true, brokenResults)},
		{"troubleshooting-problems-end-dark", true, func(a *app, tt *ui.Tester) {
			troubleshootingSnapshot(true, brokenResults)(a, tt)
			troubleshootingScrollToEnd(tt)
		}},
		{"troubleshooting-problems-end-light", false, func(a *app, tt *ui.Tester) {
			troubleshootingSnapshot(true, brokenResults)(a, tt)
			troubleshootingScrollToEnd(tt)
		}},
		{"troubleshooting-running-dark", true, troubleshootingRunningSnapshot},
		{"troubleshooting-running-light", false, troubleshootingRunningSnapshot},
		{"settings-troubleshooting-dark", true, settingsTroubleshootingSnapshot},
		{"settings-troubleshooting-light", false, settingsTroubleshootingSnapshot},
		{"main-connection-error-dark", true, connectionErrorSnapshot},
		{"main-connection-error-light", false, connectionErrorSnapshot},
		{"add-error", false, func(a *app, tt *ui.Tester) {
			a.subURL = "https://provider.example/sub"
			a.refreshUI()
			a.subError = "Couldn't reach the provider. Check the link and try again."
			a.refreshUI()
			a.openPage(addSubscriptionPath)
		}},
		{"onboarding-step-0-dark", true, tourStep(0)},
		{"onboarding-step-0-light", false, tourStep(0)},
		{"onboarding-step-1-dark", true, tourStep(1)},
		{"onboarding-step-1-light", false, tourStep(1)},
		{"onboarding-service-installed", true, func(a *app, tt *ui.Tester) {
			tourStep(1)(a, tt)
			a.status.ServiceInstalled = true
			a.status.ServiceRunning = true
			a.status.ServiceEnabled = true
			a.refreshStatus()
		}},
		{"main-star-prompt-dark", true, supportRow},
		{"main-star-prompt-light", false, supportRow},
		{"settings-footer-dark", true, func(a *app, tt *ui.Tester) {
			a.status.Version, a.status.XrayVersion = "0.1.15-beta.9", "26.12.22"
			_ = tt.Click("Settings")
			tt.Advance(time.Second)
			tt.Resize(float32(panelWidth), float32(settingsHeight))
			tt.Frame()
			tt.Scroll(ui.Point{X: panelWidth / 2, Y: settingsHeight / 2}, 0, 1600)
			tt.Advance(100 * time.Millisecond)
		}},
		{"settings-privacy", true, func(a *app, tt *ui.Tester) {
			_ = tt.Click("Settings")
			tt.Advance(time.Second)
			tt.Resize(float32(panelWidth), float32(settingsHeight))
			tt.Frame()
			tt.Scroll(ui.Point{X: panelWidth / 2, Y: settingsHeight / 2}, 0, 900)
			tt.Advance(100 * time.Millisecond)
		}},
		{"settings-footer-light", false, func(a *app, tt *ui.Tester) {
			_ = tt.Click("Settings")
			tt.Advance(time.Second)
			tt.Resize(float32(panelWidth), float32(settingsHeight))
			tt.Frame()
			tt.Scroll(ui.Point{X: panelWidth / 2, Y: settingsHeight / 2}, 0, 1600)
			tt.Advance(100 * time.Millisecond)
		}},
	}

	for _, dark := range []bool{true, false} {
		themeName := "light"
		if dark {
			themeName = "dark"
		}
		for _, d := range ruleConditions {
			shots = append(shots, struct {
				name string
				dark bool
				do   func(*app, *ui.Tester)
			}{
				"rule-expanded-" + d.key + "-" + themeName, dark, func(a *app, tt *ui.Tester) {
					a.newRule()
					a.rulePage.more = true
					a.refreshUI()
					a.rulePage.expanded = d.key
					a.refreshUI()
					switch d.key {
					case "domain":
						a.rulePage.domainMode = 1
						a.rulePage.values[d.key] = "domain:example.com\nfull:www.example.org"
					case "ip":
						a.rulePage.ipMode = 1
						a.rulePage.values[d.key] = "1.1.1.1\n10.0.0.0/8"
					case "source":
						a.rulePage.values[d.key] = "192.168.1.0/24"
					case "port", "sourcePort":
						a.rulePage.values[d.key] = "443"
					case "network":
						a.rulePage.values[d.key] = "tcp"
					case "protocol":
						a.rulePage.values[d.key] = "tls"
					case "process":
						a.rulePage.values[d.key] = "/Applications/Safari.app/"
						a.ruleApps = ruleAppState{selected: map[string]bool{"/Applications/Safari.app/": true}, all: []ruleApp{{Name: "Safari", Path: "/Applications/Safari.app/", Icon: "/Applications/Safari.app", Running: true}}}
						a.filterRuleApps()
					}
					if d.key != "process" && d.key != "domain" {
						tt.Resize(float32(panelWidth), float32(620))
						tt.Frame()
						tt.Advance(time.Second)
						tt.Scroll(ui.Point{X: 285, Y: 420}, 0, 1000)
						tt.Frame()
					}
				},
			})
		}
		shots = append(shots, struct {
			name string
			dark bool
			do   func(*app, *ui.Tester)
		}{
			"geoip-picker-" + themeName, dark, func(a *app, tt *ui.Tester) {
				a.newRule()
				a.rulePage.expanded = "ip"
				a.refreshUI()
				a.rulePage.values["ip"] = "geoip:ir\n1.1.1.1"
				a.refreshUI()
				a.ruleGeoIP = ruleGeoState{loaded: true, dirty: true, known: map[string]bool{}}
				a.refreshUI()
				for _, code := range []string{"ir", "cn", "de", "private", "telegram"} {
					a.ruleGeoIP.all = append(a.ruleGeoIP.all, geoCatalogOption("ip", code, 240))
					a.refreshUI()
					a.ruleGeoIP.known[code] = true
					a.refreshUI()
				}
			},
		})
		for _, view := range []string{"all", "search", "loading", "error"} {
			shots = append(shots, struct {
				name string
				dark bool
				do   func(*app, *ui.Tester)
			}{"geo-picker-" + view + "-" + themeName, dark, func(a *app, tt *ui.Tester) {
				a.newRule()
				a.rulePage.expanded, a.rulePage.domainMode = "domain", 0
				a.refreshUI()
				a.rulePage.values["domain"] = "geosite:category-ads-all\ngeosite:google"
				a.refreshUI()
				a.ruleGeo = ruleGeoState{loaded: true, dirty: true, known: map[string]bool{}}
				a.refreshUI()
				for _, code := range []string{"category-ads-all", "category-ai-!cn", "apple", "google", "ir", "netflix", "youtube"} {
					a.ruleGeo.all = append(a.ruleGeo.all, geoWebsiteOption(code, 1200))
					a.refreshUI()
					a.ruleGeo.known[code] = true
					a.refreshUI()
				}
				switch view {
				case "search":
					a.ruleGeo.query = "iran"
				case "loading":
					a.ruleGeo.all = nil
					a.ruleGeo.loaded = false
					a.ruleGeo.loading = true
				case "error":
					a.ruleGeo.all = nil
					a.ruleGeo.err = "Couldn't load website lists. Try refreshing the list."
				}
				a.refreshUI()
				tt.Resize(float32(panelWidth), float32(620))
			}})
		}
		shots = append(shots, struct {
			name string
			dark bool
			do   func(*app, *ui.Tester)
		}{"rule-then-" + themeName, dark, func(a *app, tt *ui.Tester) {
			a.newRule()
			a.rulePage.expanded = "destination"
			a.refreshUI()
			tt.Resize(float32(panelWidth), float32(620))
			tt.Frame()
			tt.Advance(time.Second)
			tt.Scroll(ui.Point{X: 285, Y: 420}, 0, 1000)
			tt.Frame()
		}})
	}

	for _, dark := range []bool{true, false} {
		themeName := "light"
		if dark {
			themeName = "dark"
		}
		for _, mode := range []string{"apps", "selected", "manual", "search-empty", "loading", "error", "long-name"} {
			shots = append(shots, struct {
				name string
				dark bool
				do   func(*app, *ui.Tester)
			}{"app-picker-" + mode + "-" + themeName, dark, func(a *app, tt *ui.Tester) {
				a.newRule()
				appPickerTestFixture(a)
				a.ruleApps.all = append(a.ruleApps.all, ruleApp{Name: "Terminal", Path: "/System/Applications/Utilities/Terminal.app/", Icon: "/System/Applications/Utilities/Terminal.app", Running: true})
				a.refreshUI()
				a.rulePage.values["process"] = "/Applications/Browser.app/"
				a.refreshUI()
				a.syncRuleAppSelection()
				switch mode {
				case "selected":
					a.addPickedRuleApps([]string{"/Tools/Worker"}, true)
				case "manual":
					a.ruleApps.tab = ruleAppsManual
					a.rulePage.values["process"] += "\n/Tools/Worker/\nmy-worker"
					a.syncRuleAppSelection()
				case "search-empty":
					a.ruleApps.query = "nothing-matches"
				case "loading":
					a.ruleApps.all = nil
					a.ruleApps.loading = true
				case "error":
					a.ruleApps.all = nil
					a.ruleApps.err = "Couldn't read installed applications. Choose an app or folder, or use Manual."
				case "long-name":
					a.ruleApps.all[0].Name = "An application with a very long name that must stay inside its row"
				}
				a.filterRuleApps()
				a.refreshUI()
			}})
		}
	}
	for _, dark := range []bool{true, false} {
		themeName := "light"
		if dark {
			themeName = "dark"
		}
		list := func(a *app) {
			a.favourites = map[string]bool{"s1/c1": true, "s1/c2": true}
			a.favouritesRev++
			a.open = sectionServers
		}
		for name, do := range map[string]func(a *app, tt *ui.Tester){
			"idle": func(*app, *ui.Tester) {},
			"running": func(a *app, _ *ui.Tester) {
				k := serverKey{"s1", "c1"}
				a.testing[k] = true
				a.fastest = &fastestPick{cancel: func() {}, waiting: map[serverKey]bool{k: true}, total: 2}
			},
			"unmatched": func(a *app, _ *ui.Tester) {
				a.fastest = &fastestPick{cancel: func() {}, waiting: map[serverKey]bool{{"s1", "c1"}: true}, total: 2}
				a.query = "nowhere"
			},
			"none": func(a *app, _ *ui.Tester) {
				a.fastestNote = fastestNote{title: "No server responded", problem: true}
			},
			"expired": func(a *app, _ *ui.Tester) {
				a.expireLatency(time.Now())
				a.fastestNote = fastestNote{title: "The results are too old now. Try again."}
			},
			"refused": func(a *app, _ *ui.Tester) {
				a.fastestNote = fastestNote{title: "Couldn't test the servers", hint: "Try again in a moment.", problem: true}
			},
			"filtered": func(a *app, _ *ui.Tester) { a.query = "Germany" },
			"long": func(a *app, tt *ui.Tester) {
				a.d.(*fakeDaemon).configs["s1"] = append(ukServers().configs["s1"], manyConfigs(30)...)
				a.refreshLists()
				a.refreshUI()
				tt.Frame()
				tt.Advance(time.Second)
				a.serversList.ScrollToEnd()
			},
		} {
			shots = append(shots, struct {
				name string
				dark bool
				do   func(*app, *ui.Tester)
			}{"servers-fastest-" + name + "-" + themeName, dark, func(a *app, tt *ui.Tester) {
				list(a)
				do(a, tt)
				a.refreshUI()
			}})
		}
	}
	for _, s := range shots {
		a := newTestApp(ukServers())
		a.down, a.up = 120<<10, 8<<10
		a.refreshUI()
		tt := newTestUI(a.view, panelWidth, 600)
		dark := s.dark
		switch os.Getenv("MASIR_SNAPSHOT_THEME") {
		case "light":
			dark = false
		case "dark":
			dark = true
		}
		tt.SetDark(dark)
		s.do(a, tt)
		// From here the frames are the snapshot's, not setup: queue async work
		// (an icon wake must not rebuild a row inside its build) and drain it
		// between frames.
		var work []func()
		a.async = func(fn func()) { work = append(work, fn) }
		drain := func() {
			for len(work) > 0 {
				fn := work[0]
				work = work[1:]
				fn()
			}
		}
		drain()
		if s.name != "rolling-mid" {
			tt.Frame() // fixtures change state directly; paint-only animations do not rebuild it
			drain()
			tt.Advance(time.Second) // let the panels finish opening
			drain()
		}
		tt.Resize(float32(panelWidth), float32(int(a.restHeight())))
		drain()
		if s.name != "rolling-mid" {
			tt.Advance(time.Second)
			drain()
		} else {
			tt.Frame()
			drain()
		}
		if s.name == "rule-tooltip-dark" || s.name == "rule-tooltip-light" {
			if b, ok := tt.Find("Delete rule"); ok {
				tt.MoveTo(ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2})
				tt.Advance(time.Second)
				drain()
			}
		}
		tt.Frame()
		drain()
		tt.Frame()
		f, err := os.Create(filepath.Join(dir, s.name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

// Keep documentation providers fictional, with subscription URLs under .example.
func subscriptionSnapshotData(a *app) {
	now := time.Now()
	a.subscriptions.subscriptions = []*pb.Subscription{
		{Id: "s1", Name: "Primary", Url: "https://primary.example/sub", ConfigCount: 8, UpdateIntervalMinutes: 15, UpdatedAtMs: now.Add(-3 * time.Minute).UnixMilli(), Usage: &pb.Usage{DownloadBytes: 794.1e9}},
		{Id: "s2", Name: "Work", Url: "https://work.example/sub", ConfigCount: 5, UpdateIntervalMinutes: 15, UpdatedAtMs: now.Add(-time.Minute).UnixMilli(), Usage: &pb.Usage{DownloadBytes: 82.4e9, TotalBytes: 100e9, ExpireAtMs: now.Add(3 * 24 * time.Hour).UnixMilli()}},
		{Id: "s3", Name: "Backup", Url: "https://backup.example/sub", ConfigCount: 9, UpdateIntervalMinutes: 60, UpdatedAtMs: now.Add(-2 * time.Hour).UnixMilli(), LastError: "The provider could not be reached"},
		{Id: "s4", Name: "My subscription with a very long descriptive name", Url: "https://example.com/sub", ConfigCount: 1},
	}
	a.refreshUI()
}

// subscriptionOrderSnapshot is a daemon that keeps the order, so My Servers is on the page,
// with the last subscription being dragged above it.
func subscriptionOrderSnapshot(a *app, tt *ui.Tester) {
	subscriptionSnapshotData(a)
	subs := a.subscriptions.subscriptions
	a.subscriptions.subscriptions = []*pb.Subscription{subs[0], {Id: "local", Name: "My Servers", Local: true, ConfigCount: 3}, subs[1], subs[2]}
	a.movableSubs = true
	a.subscriptionOrder.fetched(subscriptionIDs(a.subscriptions.subscriptions))
	a.subsRev++
	a.openPage(subscriptionsPath)
	tt.Frame()
	tt.Advance(time.Second)
	subs = a.subscriptions.subscriptions
	from, _ := tt.Find("Open " + subs[3].Name)
	to, _ := tt.Find("Open " + subs[1].Name)
	tt.Press(from.Center(), 0)
	tt.MoveTo(ui.Point{X: from.Center().X, Y: to.Y + 5})
	tt.Frame()
}

// serverOrderSnapshot is the server list with the last server of the second group being
// dragged above the group's first.
func serverOrderSnapshot(a *app, tt *ui.Tester) {
	subs := []*pb.Subscription{
		{Id: "s1", Name: "Primary", Configs: []*pb.SubscriptionConfig{{Id: "c1", Name: "🇬🇧 London", Protocol: "vless"}, {Id: "c2", Name: "🇩🇪 Frankfurt", Protocol: "trojan"}}},
		{Id: "s2", Name: "Work", Configs: []*pb.SubscriptionConfig{{Id: "w1", Name: "🇫🇷 Paris", Protocol: "vless"}, {Id: "w2", Name: "🇳🇱 Amsterdam", Protocol: "vmess"}, {Id: "w3", Name: "🇯🇵 Tokyo", Protocol: "vless"}}},
	}
	a.subscriptions.subscriptions, a.subscriptions.servers = subs, nil
	for _, sub := range subs {
		for _, cfg := range sub.Configs {
			srv := server{key: serverKey{sub.Id, cfg.Id}, subName: sub.Name, cfg: cfg}
			a.subscriptions.servers = append(a.subscriptions.servers, srv)
			a.subscriptions.byKey[srv.key] = srv
		}
	}
	a.movableServers = true
	a.serverRowsRev++
	a.open = sectionServers
	a.refreshUI()
	tt.Frame()
	tt.Advance(time.Second)
	rows := serverRows(a, tt)
	from, to := rows["w3"], rows["w1"]
	tt.Press(from.Center(), 0)
	tt.MoveTo(ui.Point{X: from.Center().X, Y: to.Y + 5})
	tt.Frame()
}

// subscriptionResetSnapshot is the end of the servers of a subscription with an order to reset.
func subscriptionResetSnapshot(a *app, tt *ui.Tester) {
	s := a.subscriptions.subscriptions[0]
	s.Url = "https://primary.example/sub"
	s.Configs = append(s.Configs, manyConfigs(20)...)
	s.CustomConfigOrder = true
	a.openSubscription("s1")
	tt.Resize(panelWidth, a.restHeight()) // a later resize would leave the end out of sight
	tt.Frame()
	tt.Advance(time.Second)
	a.subscriptionNodes.ScrollToEnd()
	tt.Frame()
	tt.Advance(time.Second)
}

// subscriptionServersOrderSnapshot is the page of a subscription with an order to reset, and
// a server being dragged.
func subscriptionServersOrderSnapshot(a *app, tt *ui.Tester) {
	s := a.subscriptions.subscriptions[0]
	s.Url = "https://primary.example/sub"
	s.UpdatedAtMs = time.Now().Add(-3 * time.Minute).UnixMilli()
	s.Configs = append(s.Configs, manyConfigs(20)...)
	s.CustomConfigOrder = true
	a.movableServers = true
	a.openSubscription("s1")
	tt.Frame()
	tt.Advance(time.Second)
	from, _ := tt.Find("Use Node 2")
	to, _ := tt.Find("Use Node 0")
	tt.Press(from.Center(), 0)
	tt.MoveTo(ui.Point{X: from.Center().X, Y: to.Y + 5})
	tt.Frame()
}

// rulesSnapshot is a list of rules of every kind, long enough for numbers of two digits and
// to scroll, then what then does to it.
func rulesSnapshot(then func(a *app, tt *ui.Tester)) func(a *app, tt *ui.Tester) {
	return func(a *app, tt *ui.Tester) {
		a.rules.rules = []*pb.RoutingRule{
			{RuleTag: "ads", RuleJson: `{"domain":["geosite:category-ads-all"]}`, Target: "block"},
			{RuleTag: "bank", RuleJson: `{"domain":["full:bank.test"]}`, Target: "direct"},
			{RuleTag: "music", RuleJson: `{"process":["/Applications/Spotify.app/"]}`, Target: "proxy", Disabled: true},
			{RuleTag: "ir-sites", RuleJson: `{"domain":["geosite:category-ir"]}`, Target: "direct"},
			{RuleTag: "ir-ips", RuleJson: `{"ip":["geoip:ir"]}`, Target: "direct"},
			{RuleTag: "video", RuleJson: `{"domain":["domain:a-very-long-name-of-a-video-site.example","domain:b.test"]}`, Target: "config:s1/c2"},
			{RuleTag: "mail", RuleJson: `{"port":["25"],"network":"tcp"}`, Target: "block"},
		}
		a.rules.rules = append(a.rules.rules, manyRules(8)...)
		a.movableRules = true
		a.ruleOrder.fetched(ruleTags(a.rules.rules))
		a.indexRules()
		a.refreshUI()
		_ = tt.Click("RULES")
		tt.Advance(time.Second)
		if then != nil {
			then(a, tt)
		}
	}
}

// endOfRulesSnapshot scrolls the rules to their end, where the hint about the order is.
func endOfRulesSnapshot(a *app, tt *ui.Tester) {
	tt.Scroll(ui.Point{X: panelWidth / 2, Y: 400}, 0, 2000)
	tt.Advance(time.Second)
}

func dragRuleSnapshot(a *app, tt *ui.Tester) {
	from, _ := tt.Find(ltr("Iran"))
	to, _ := tt.Find(ltr("bank.test"))
	tt.Press(from.Center(), 0)
	tt.MoveTo(ui.Point{X: from.Center().X, Y: to.Y - 2})
	tt.Frame()
}

func headerSessionSnapshot(a *app, tt *ui.Tester) {
	a.status.Settings.Power = true
	a.refreshUI()
	a.status.XrayRunning = true
	a.refreshUI()
	a.status.ProxyRunning = true
	a.refreshUI()
	a.status.ProxyAddress = "127.0.0.1:7890"
	a.refreshUI()
	a.since = time.Now().Add(-81 * time.Second)
	a.refreshUI()
}

func localServersSnapshot(a *app, tt *ui.Tester, row string) {
	cfg := &pb.SubscriptionConfig{Id: "own", Name: "Home VPS", Protocol: "vless"}
	srv := server{key: serverKey{"local", "own"}, subName: "My Servers", cfg: cfg}
	a.localServers = true
	a.subscriptions.subscriptions = append([]*pb.Subscription{{Id: "local", Name: "My Servers", Local: true, Configs: []*pb.SubscriptionConfig{cfg}}}, a.subscriptions.subscriptions...)
	a.subscriptions.servers = append([]server{srv}, a.subscriptions.servers...)
	a.subscriptions.byKey[srv.key] = srv
	a.serverRowsRev++
	a.open = sectionServers
	a.refreshUI()
	tt.Frame()
	tt.Advance(time.Second)
	if err := tt.RightClick(row); err != nil {
		panic(err)
	}
	tt.Advance(time.Second)
}

// editedServerSnapshot edits the first servers, one of them with a long name, and returns
// the label of a row it marked.
func editedServerSnapshot(a *app, tt *ui.Tester) string {
	var servers []server
	names := []string{"🇩🇪 Frankfurt with a name longer than its row has room for", "🇬🇧 London | Streaming and some more words behind it", ""}
	for i, srv := range a.subscriptions.servers {
		if i < len(names) {
			theirs := srv
			theirs.cfg = proto.Clone(srv.cfg).(*pb.SubscriptionConfig)
			theirs.cfg.Id += "-theirs"
			theirs.key.cfg = theirs.cfg.Id
			cfg := proto.Clone(srv.cfg).(*pb.SubscriptionConfig)
			cfg.Name, cfg.EditedFrom = cmp.Or(names[i], cfg.Name), theirs.cfg.Id
			srv.cfg = cfg
			srv.flag, srv.title, srv.detail = serverTitle(cfg.Name)
			a.latency[srv.key], a.latency[theirs.key] = 1095, 210
			servers = append(servers, srv, theirs)
			a.subscriptions.byKey[srv.key], a.subscriptions.byKey[theirs.key] = srv, theirs
			continue
		}
		servers = append(servers, srv)
	}
	a.subscriptions.servers = servers
	a.serverRowsRev++
	a.subsRev++
	a.open = sectionServers
	a.refreshUI()
	tt.Frame()
	return "Use " + servers[0].cfg.Name
}

// withRulePictures gives the rules a website's icon, which fills its square, and an
// application's, which has the empty edge macOS icons come with.
func withRulePictures(a *app) {
	picture := func(c color.NRGBA, edge int) *ui.Bitmap {
		img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
		for y := edge; y < 64-edge; y++ {
			for x := edge; x < 64-edge; x++ {
				img.SetNRGBA(x, y, c)
			}
		}
		var raw bytes.Buffer
		_ = png.Encode(&raw, img)
		bmp, _ := ui.DecodeBitmap(raw.Bytes())
		return bmp
	}
	a.rules.rules = iconRules(`{"domain":["domain:github.com"]}`, `{"process":["/Applications/Spotify.app/"]}`, `{"domain":["geosite:category-ir"]}`, `{"domain":["domain:bank.test"]}`, `{"port":"25"}`)
	a.siteIcons.known["github.com"] = picture(color.NRGBA{245, 245, 245, 255}, 0)
	a.apps.known["/Applications/Spotify.app/"] = &appMeta{name: "Spotify", icon: picture(color.NRGBA{30, 215, 96, 255}, 6)}
	a.rulesRev++
	a.refreshUI()
}

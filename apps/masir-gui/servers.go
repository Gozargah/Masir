package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
)

// serverDisplay returns the precomputed flag, title, and detail for s, computing
// on demand only when s was built without refreshLists (e.g. in tests).
func serverDisplay(s server) (flag, title, detail string) {
	if s.title != "" || s.flag != "" {
		return s.flag, s.title, s.detail
	}
	return serverTitle(s.cfg.GetName())
}

// active is the selected server, if the lists have it.
func (a *app) active() (server, bool) {
	st := a.status
	k, ok := a.activeKey()
	if !ok {
		return server{}, false
	}
	if s, found := a.subscriptions.byKey[k]; found {
		return s, true
	}
	for _, s := range a.subscriptions.servers {
		if s.key == k {
			return s, true
		}
	}
	// The selection is gone from its subscription: the daemon keeps running a copy.
	flag, title, detail := serverTitle(st.GetActiveConfigName())
	return server{key: k, subName: "", cfg: &pb.SubscriptionConfig{Id: k.cfg, Name: st.GetActiveConfigName()}, flag: flag, title: title, detail: detail}, true
}

// serverSearchText is everything the picker's search matches: the provider's own name,
// the country its flag stands for, the subscription, protocol, address and country code.
// It is built when the lists load, not on every frame of typing.
func serverSearchText(name, sub string, cfg *pb.SubscriptionConfig) string {
	flag, title, detail := serverTitle(name)
	return serverSearchTextParts(name, sub, cfg, flag, title, detail)
}

func serverSearchTextParts(name, sub string, cfg *pb.SubscriptionConfig, flag, title, detail string) string {
	parts := []string{name, title, detail, sub, cfg.GetProtocol(), cfg.GetAddress()}
	if code := emojiCode(flag); code != "" {
		parts = append(parts, code)
	}
	return strings.ToLower(strings.Join(parts, " "))
}

// filteredServers are the servers matching the search, in the order of their subscriptions.
func (a *app) filteredServers() []server {
	return a.serversMatching(strings.ToLower(strings.TrimSpace(a.query)))
}

func (a *app) serversMatching(q string) []server {
	if q == "" {
		return a.subscriptions.servers
	}
	var out []server
	for _, s := range a.subscriptions.servers {
		hay := s.search
		if hay == "" { // a server made without the list, as in a test
			hay = serverSearchText(s.cfg.GetName(), s.subName, s.cfg)
		}
		if strings.Contains(hay, q) {
			out = append(out, s)
		}
	}
	return out
}

// latencyOf is a result as one number: milliseconds, or -1 when the probe failed.
func latencyOf(r *pb.LatencyResult) int64 {
	if r.GetError() != "" {
		return -1
	}
	return r.GetLatencyMs()
}

func (a *app) recordLatency(key serverKey, result *pb.LatencyResult) {
	a.latency[key] = latencyOf(result)
	a.latencyAt[key] = result.GetTestedAtMs()
	if active, ok := a.activeLatencyTarget(); ok && active == key {
		a.trackStarConnection()
	}
	bump(a.uiLatency)
}

const degradedLatencyMS = 500

const activeLatencyInterval = 30 * time.Second

// watchActiveLatency runs for the lifetime of the tray app, including while hidden.
func (a *app) watchActiveLatency(ctx context.Context) {
	ticker := time.NewTicker(activeLatencyInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.post(func() { a.refreshActiveLatency(ctx) })
		}
	}
}

// activeLatencyTarget follows the confirmed selection. The subscription probe needs
// a config that still exists in its subscription.
func (a *app) activeLatencyTarget() (serverKey, bool) {
	st := a.status
	if !a.reachable || st.GetActiveStale() || st.GetActiveSubscriptionId() == "" || st.GetActiveConfigId() == "" {
		return serverKey{}, false
	}
	return serverKey{st.GetActiveSubscriptionId(), st.GetActiveConfigId()}, true
}

// activeProbeTarget is the server to measure without being asked. There is none while
// masir is off: "off" must not contact a server.
func (a *app) activeProbeTarget() (serverKey, bool) {
	if !a.wantsOn() {
		return serverKey{}, false
	}
	return a.activeLatencyTarget()
}

func (a *app) refreshActiveLatency(ctx context.Context) {
	if key, ok := a.activeProbeTarget(); ok && ctx.Err() == nil {
		a.probeServers(ctx, true, []server{{key: key}})
	}
}

// testServers measures the given servers, or all of them when none are given; results
// arrive as they finish.
func (a *app) testServers(only ...server) { a.testFrom("", only) }

// testFrom is testServers for a control that can stop what it started: origin names it.
func (a *app) testFrom(origin string, only []server) {
	targets := only
	if len(targets) == 0 {
		targets = a.subscriptions.servers
	}
	if slices.ContainsFunc(targets, func(s server) bool { return !a.testing[s.key] }) {
		a.releaseFastest() // the person has moved on to a test of their own
	}
	a.probeFor(nil, origin, context.Background(), false, targets)
}

// testAllButton is the one above the list: it tests every server, and stops what is testing.
func (a *app) testAllButton(p palette) {
	// Only a change of state rebuilds this button. Results bump uiLatency once per node;
	// rebuilding on each would drop its tooltip and restart its hover while the test is running.
	ui.DynamicOn(func() [2]bool {
		a.uiLatency.Get()
		return [2]bool{len(a.testing) > 0, a.canStopTests()}
	}, func(state [2]bool) {
		busy := state[0]
		if state[1] {
			iconButton("test-all", iconStop, "Stop testing latency", p, iconMD, variantSubtle, 10).OnClick(func() {
				defer a.refreshUI()
				a.stopTests()
			})
			return
		}
		iconButton("test-all", iconZap, map[bool]string{true: "Testing latency...", false: "Test Latency (All nodes)"}[busy], p, iconMD, variantSubtle, 12).OnClick(func() {
			if !busy {
				a.testServers()
			}
		})
	})
}

// groupTestButton is a group header's: it tests the group, and stops the test it started.
func (a *app) groupTestButton(p palette, id, title string) {
	ui.DynamicOn(func() bool { a.uiLatency.Get(); return a.testingFrom(id) }, func(testing bool) {
		if testing {
			iconButton("group-test-"+id, iconStop, "Stop testing "+title, p, iconXS, variantGhost, 9).OnClick(func() {
				defer a.refreshUI()
				a.stopTestsFrom(id)
			})
			return
		}
		iconButton("group-test-"+id, iconZap, "Test all "+title+" configs", p, iconXS, variantGhost, 10).OnClick(func() {
			defer a.refreshUI()
			var targets []server
			if id == favouritesGroupID {
				targets = a.favouriteServers()
			} else {
				for _, s := range a.subscriptions.servers {
					if s.key.sub == id || (id == customGroupID && s.key.sub == "") {
						targets = append(targets, s)
					}
				}
			}
			if len(targets) > 0 {
				a.testFrom(id, targets)
			}
		})
	})
}

// latencyRun is a test the person started, while it can be stopped.
type latencyRun struct {
	origin  string // the group whose button started it, or ""
	pick    *fastestPick
	cancel  context.CancelFunc
	waiting map[serverKey]bool // the servers it still measures
	streams int                // subscriptions that haven't ended
	stopped bool               // UI thread: what arrives now is ignored
}

// stoppable reports whether r has a Stop of ours: the current search for the fastest server
// has its own.
func (a *app) stoppable(r *latencyRun) bool { return r.pick == nil || r.pick != a.fastest }

// canStopTests reports whether a test the person started is running.
func (a *app) canStopTests() bool { return slices.ContainsFunc(a.testRuns, a.stoppable) }

// testingFrom reports whether a test that origin's button started is running.
func (a *app) testingFrom(origin string) bool {
	return slices.ContainsFunc(a.testRuns, func(r *latencyRun) bool { return r.origin == origin })
}

// stopTests ends every test the person started, the search for the fastest server too.
func (a *app) stopTests() {
	a.stopFastest()
	for _, r := range slices.Clone(a.testRuns) {
		a.stopTest(r)
	}
}

// stopTestsFrom ends the tests that origin's button started.
func (a *app) stopTestsFrom(origin string) {
	for _, r := range slices.Clone(a.testRuns) {
		if r.origin == origin {
			a.stopTest(r)
		}
	}
}

// stopTest ends r's streams. Its rows stop at once, so a new test can have them before the
// old streams have wound down.
func (a *app) stopTest(r *latencyRun) {
	r.stopped = true
	r.cancel()
	for k := range r.waiting {
		delete(a.testing, k)
	}
	a.testRuns = slices.DeleteFunc(a.testRuns, func(other *latencyRun) bool { return other == r })
	bump(a.uiLatency)
}

// quietProbeLimit bounds a probe nobody asked for.
const quietProbeLimit = 2 * time.Minute

// latencyIdleLimit ends a test the person started, or a search for the fastest server, once
// nothing has answered for this long.
// The whole test has no limit: a server that doesn't answer holds one of the daemon's few
// probe slots for up to 16 seconds, so a long list of them takes many minutes.
const latencyIdleLimit = limits.Stall

func (a *app) probeServers(parent context.Context, quiet bool, targets []server) {
	a.probeFor(nil, "", parent, quiet, targets)
}

// probeFor measures targets, skipping the ones being measured already. pick is the
// search for the fastest server that asked for it, or nil for a plain test; origin is as in
// testFrom.
func (a *app) probeFor(pick *fastestPick, origin string, parent context.Context, quiet bool, targets []server) {
	bySub := map[string][]string{}
	generation := make(map[serverKey]uint64, len(targets))
	started, startedAt := false, time.Now().UnixMilli()
	for _, s := range targets {
		if a.testing[s.key] {
			continue
		}
		a.testing[s.key] = true
		generation[s.key] = a.latencyGen[s.key]
		started = true
		bySub[s.key.sub] = append(bySub[s.key.sub], s.key.cfg)
	}
	if started {
		bump(a.uiLatency)
	}
	subIDs := make([]string, 0, len(bySub))
	for id := range bySub {
		subIDs = append(subIDs, id)
	}
	if len(subIDs) == 0 {
		return
	}
	sort.Strings(subIDs)
	if !quiet {
		a.latencyTests += len(subIDs)
	}
	// The subscriptions share the daemon's slots, so one can wait while another's servers
	// are measured: a result from any of them shows that the test is moving.
	ctx, cancel := context.WithCancel(parent)
	limit := latencyIdleLimit
	if quiet {
		limit = quietProbeLimit
	}
	var timedOut atomic.Bool
	timer := time.AfterFunc(limit, func() {
		timedOut.Store(true)
		cancel()
	})
	if pick != nil {
		pick.idle = append(pick.idle, timer)
	}
	var running atomic.Int32
	running.Store(int32(len(subIDs)))
	run := &latencyRun{origin: origin, pick: pick, cancel: cancel, waiting: make(map[serverKey]bool, len(generation)), streams: len(subIDs)}
	if !quiet {
		for k := range generation {
			run.waiting[k] = true
		}
		a.testRuns = append(a.testRuns, run)
		bump(a.uiLatency)
	}
	for _, id := range subIDs {
		cfgs := bySub[id]
		a.async(func() {
			defer func() {
				if running.Add(-1) == 0 {
					timer.Stop()
					cancel()
				}
			}()
			stream, err := a.d.TestSubscriptionLatency(ctx, &pb.TestSubscriptionLatencyRequest{SubscriptionId: id, ConfigIds: cfgs})
			done := map[string]bool{}
			var saved map[string]*pb.LatencyResult
			if err == nil {
				for {
					res, recvErr := stream.Recv()
					if recvErr != nil {
						err = recvErr
						break
					}
					if !quiet {
						timer.Reset(limit)
					}
					k := serverKey{id, res.ConfigId}
					done[res.ConfigId] = true
					a.post(func() {
						if pick.over() || run.stopped {
							return
						}
						delete(run.waiting, k)
						result := res.Result
						if a.latencyGen[k] == generation[k] {
							a.recordLatency(k, result)
						} else {
							result = nil // it measured settings the server no longer has
						}
						delete(a.testing, k)
						bump(a.uiLatency)
						if active, ok := a.activeProbeTarget(); ok && active == k && res.Result.GetError() == "" {
							a.loadSiteIcons() // the connection works
						}
						a.settleFastest(k, result)
					})
				}
				if len(done) < len(cfgs) {
					saved = a.savedLatencies(parent, id)
				}
			}
			if err != nil && !errors.Is(err, io.EOF) && timedOut.Load() {
				err = context.DeadlineExceeded // not a cancellation, which is what gRPC saw
			}
			a.post(func() { // whatever didn't answer is no longer being measured
				if !quiet {
					defer a.latencyTestEnded() // also for a search that is over
				}
				if run.streams--; run.streams == 0 && !run.stopped {
					a.testRuns = slices.DeleteFunc(a.testRuns, func(other *latencyRun) bool { return other == run })
					bump(a.uiLatency)
				}
				if pick.over() || run.stopped {
					return
				}
				if errors.Is(err, io.EOF) {
					err = nil
				}
				// A search reports once, for all its subscriptions. One the person
				// left for a test of their own reports as that test does.
				reported := pick != nil && a.fastest == pick
				if reported && pick.err == nil {
					pick.err = err
				}
				var left []server
				for _, cfg := range cfgs {
					if !done[cfg] {
						key := serverKey{id, cfg}
						var late *pb.LatencyResult
						if a.latencyGen[key] == generation[key] {
							if result := saved[cfg]; a.newerLatency(key, result.GetTestedAtMs()) {
								a.recordLatency(key, result)
								if result.GetTestedAtMs() >= startedAt {
									late = result // else it is from an earlier test
								}
							}
						}
						delete(a.testing, key)
						if s, listed := a.subscriptions.byKey[key]; listed && err != nil && late == nil && a.borrowsFastest(key) {
							left = append(left, s)
							continue
						}
						a.settleFastest(key, late)
					}
				}
				if len(left) > 0 {
					a.takeOverFastest(left) // and it reports what becomes of them
				} else if !quiet && !reported && err != nil {
					a.fail("Couldn't complete the latency test: ", err)
				}
				bump(a.uiLatency)
			})
		})
	}
}

// A stream can end after the daemon saves a result but before it delivers it.
func (a *app) savedLatencies(parent context.Context, id string) map[string]*pb.LatencyResult {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	sub, err := a.d.GetSubscription(ctx, &pb.GetSubscriptionRequest{Id: id})
	if err != nil {
		return nil
	}
	results := make(map[string]*pb.LatencyResult, len(sub.GetConfigs()))
	for _, cfg := range sub.GetConfigs() {
		results[cfg.GetId()] = cfg.GetLatency()
	}
	return results
}

// Refresh state is per subscription, so cards and Details share progress without
// coupling background completions to whichever page is currently open.
func (a *app) refreshSubscription(id string) { a.refreshSubscriptions(id) }

// refreshSubscriptions refreshes those that aren't being refreshed already. What fails is
// reported once, when all have answered.
func (a *app) refreshSubscriptions(ids ...string) {
	if a.subscriptionRefreshing == nil {
		a.subscriptionRefreshing = make(map[string]bool)
	}
	var started []string
	for _, id := range ids {
		if a.subscriptionRefreshing[id] || (a.subscriptionPage.id == id && a.subscriptionPage.busy) {
			continue
		}
		a.subscriptionRefreshing[id] = true
		if a.subscriptionPage.id == id {
			a.subscriptionPage.err, a.subscriptionPage.refreshFailed = "", false
		}
		started = append(started, id)
	}
	left := len(started)
	var failed []failedRefresh
	for _, id := range started {
		a.async(func() {
			ctx, cancel := rpc()
			defer cancel()
			_, err := a.d.UpdateSubscription(ctx, &pb.UpdateSubscriptionRequest{Id: id})
			a.postUI(func() {
				sub := a.subscriptionByID(id) // nil if it was removed meanwhile, which says enough
				delete(a.subscriptionRefreshing, id)
				a.refreshLists() // failed fetches also change last_error and checked_at
				if hint := a.refreshAnswered(id, err); hint != "" && sub != nil {
					failed = append(failed, failedRefresh{id, subscriptionName(sub), hint})
				}
				if left--; left == 0 {
					// The page of one that failed early may have been opened since.
					a.reportFailedRefreshes(slices.DeleteFunc(failed, func(f failedRefresh) bool { return a.showsRefreshError(f.id) }))
				}
			})
		})
	}
}

// failedRefresh is a subscription that couldn't be refreshed, and why.
type failedRefresh struct{ id, name, hint string }

// refreshAnswered takes the daemon's answer. It returns why a refresh failed, unless the
// page of that subscription is open, which says so itself.
func (a *app) refreshAnswered(id string, err error) (hint string) {
	sub := a.subscriptionByID(id)
	if err != nil {
		recordFailure("Refresh subscription", err.Error())
		hint = failure.RefreshHint(err, len(sub.GetConfigs()) > 0)
	}
	if a.subscriptionPage.id != id || a.path != subscriptionDetailsPath {
		return hint
	}
	st := &a.subscriptionPage
	if st.err != "" && !st.refreshFailed {
		return hint // a reset of the order failed meanwhile, and the page says that
	}
	st.err, st.refreshFailed = hint, err != nil
	if err != nil {
		st.refreshCheckedAt = sub.GetCheckedAtMs()
	}
	return ""
}

// showsRefreshError reports whether the page that is open says that the refresh failed.
func (a *app) showsRefreshError(id string) bool {
	st := &a.subscriptionPage
	return a.path == subscriptionDetailsPath && st.id == id && (st.refreshFailed || st.err == "") && a.subscriptionError(a.subscriptionByID(id)) != ""
}

// reportFailedRefreshes names the subscriptions in one toast.
func (a *app) reportFailedRefreshes(failed []failedRefresh) {
	switch len(failed) {
	case 0:
		return
	case 1:
		f := failed[0]
		a.actionErrorFor("refresh-"+f.id+"-"+f.hint, "Couldn't refresh "+f.name, f.hint)
		return
	}
	const named = 3 // more would fill the panel
	names, hint := "", failed[0].hint
	for i, f := range failed {
		if f.hint != hint {
			hint = "Open one to see why."
		}
		switch {
		case i == 0:
			names = f.name
		case i < named && i < len(failed)-1:
			names += ", " + f.name
		case i < named:
			names += " and " + f.name
		}
	}
	if more := len(failed) - named; more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	a.actionErrorFor("refresh-several", fmt.Sprintf("Couldn't refresh %d subscriptions", len(failed)), names+". "+hint)
}

func (a *app) addSubscription() {
	url, name, interval := strings.TrimSpace(a.subURL), strings.TrimSpace(a.subName), a.subCustomInterval
	if url == "" || a.subBusy {
		return
	}
	if a.localServers && isShareLink(url) {
		// One server's link, pasted where a subscription's goes.
		a.subURL, a.subError, a.configText = "", "", url
		a.importServers(url)
		return
	}
	nav := a.navRev
	a.subBusy, a.subError = true, ""
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		res, err := a.d.AddSubscription(ctx, &pb.AddSubscriptionRequest{
			Url:                         url,
			Name:                        name,
			CustomUpdateIntervalMinutes: interval,
		})
		a.postUI(func() {
			a.subBusy = false
			same := a.navRev == nav && a.path == addSubscriptionPath
			if err != nil {
				hint := reportError("Add subscription", err, "check the subscription link and try again")
				if same {
					a.subError = hint
				} else {
					a.actionError("Couldn't add the subscription", hint)
				}
				return
			}
			var newSubID string
			if res != nil && res.Subscription != nil {
				newSubID = res.Subscription.Id
			}
			if !same {
				a.refreshLists()
				return
			}
			a.subURL, a.subName, a.subCustomInterval, a.subFromLink = "", "", 0, false
			a.query = ""
			a.open = sectionServers
			if newSubID != "" {
				a.scrollToSubID = newSubID
				if a.collapsedSubs != nil {
					delete(a.collapsedSubs, newSubID)
				}
			}
			a.goBack() // the form opened over the main page
			a.refreshLists()
		})
	})
}

func (a *app) isGroupCollapsed(subID string) bool {
	if a.collapsedSubs == nil {
		return false
	}
	return a.collapsedSubs[subID]
}

func (a *app) toggleGroupCollapse(subID string) {
	if a.collapsedSubs == nil {
		a.collapsedSubs = map[string]bool{}
	}
	a.collapsedSubs[subID] = !a.collapsedSubs[subID]
	a.serverFoldRev++
	a.saveGUISettings()
}

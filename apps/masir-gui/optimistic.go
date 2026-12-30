package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Every change on the main page shows at once, before the daemon has answered: the person
// sees what they did, and if the daemon refuses, it goes back and a toast says why. An
// opt is one such change waiting to be confirmed.

// holdAfter is how long a change that the daemon accepted stays shown on its own, for the
// status that carries it to arrive.
const holdAfter = 1500 * time.Millisecond

// opt is a value shown in place of the daemon's, from the moment it is chosen until the
// daemon's own status has caught up.
type opt[T any] struct {
	on    bool
	v     T
	until time.Time // zero while the call is in flight
	gen   uint64    // ownership token of the latest set
	// sending says a call for this value is out; choose sends a newer choice after it.
	sending bool
}

func (o *opt[T]) set(v T) uint64 {
	o.gen++
	o.on, o.v, o.until = true, v, time.Time{}
	return o.gen
}

// done is the daemon accepting it: it is held a moment more, until the status shows it.
func (o *opt[T]) done() { o.until = time.Now().Add(holdAfter) }

// revert is the daemon refusing it: the daemon's value shows again.
func (o *opt[T]) revert() { o.on = false }

// doneFor settles only the request that still owns the pending value, so an
// earlier reply cannot hold or release a newer choice.
func (o *opt[T]) doneFor(gen uint64) bool {
	if o.gen != gen || !o.on {
		return false
	}
	o.done()
	return true
}

// revertFor rolls back only the request that still owns the pending value.
func (o *opt[T]) revertFor(gen uint64) bool {
	if o.gen != gen || !o.on {
		return false
	}
	o.revert()
	return true
}

// get returns the value to show in place of the daemon's, if there is one.
func (o *opt[T]) get() (T, bool) {
	var zero T
	if !o.on {
		return zero, false
	}
	if !o.until.IsZero() && time.Now().After(o.until) {
		o.on = false
		return zero, false
	}
	return o.v, true
}

// inFlight reports whether an optimistic change is still waiting for the daemon's RPC answer.
func (o *opt[T]) inFlight() bool {
	return o.on && o.until.IsZero()
}

// caughtUp drops the value once the daemon has accepted it and said something since.
func (o *opt[T]) caughtUp() {
	if o.on && !o.until.IsZero() {
		o.on = false
	}
}

// pending is everything shown ahead of the daemon.
type pending struct {
	fallback      opt[pb.Fallback]
	rulesEnabled  opt[bool]
	power         opt[bool]
	active        opt[serverKey]
	alwaysOn      opt[bool]
	allowLAN      opt[bool]
	doh           opt[string]
	logLevel      opt[string]
	gateway       opt[string]
	subInterval   opt[uint32]
	analytics     opt[bool]
	updateChannel opt[pb.UpdateChannel]
	exitHop       opt[pb.ExitHop]
	ruleEnabled   map[string]*opt[bool]
	ruleRemoved   map[string]*opt[bool]
}

func newPending() pending {
	return pending{ruleEnabled: map[string]*opt[bool]{}, ruleRemoved: map[string]*opt[bool]{}}
}

func perRule(m map[string]*opt[bool], tag string) *opt[bool] {
	o := m[tag]
	if o == nil {
		o = &opt[bool]{}
		m[tag] = o
	}
	return o
}

// caughtUp is called when the daemon says something new.
func (p *pending) caughtUp() {
	p.fallback.caughtUp()
	p.rulesEnabled.caughtUp()
	p.power.caughtUp()
	p.active.caughtUp()
	p.alwaysOn.caughtUp()
	p.allowLAN.caughtUp()
	p.doh.caughtUp()
	p.logLevel.caughtUp()
	p.gateway.caughtUp()
	p.subInterval.caughtUp()
	p.analytics.caughtUp()
	p.exitHop.caughtUp()
	for k, o := range p.ruleEnabled {
		o.caughtUp()
		if !o.on {
			delete(p.ruleEnabled, k)
		}
	}
	for k, o := range p.ruleRemoved {
		o.caughtUp()
		if !o.on {
			delete(p.ruleRemoved, k)
		}
	}
}

// caughtUpUpdateChannel drops the settled update channel once a status reflects it (or
// comes from an older daemon before update channels existed); a stale queued status
// carrying the previous channel lets holdAfter expire instead of reverting early.
func (p *pending) caughtUpUpdateChannel(st *pb.Status) {
	if !p.updateChannel.on || p.updateChannel.until.IsZero() {
		return
	}
	stCh := st.GetSettings().GetUpdateChannel()
	if stCh == p.updateChannel.v || stCh == pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED {
		p.updateChannel.on = false
	}
}

// ---- what the screen shows ----

func (a *app) fallback() pb.Fallback {
	if v, ok := a.pend.fallback.get(); ok {
		return v
	}
	return a.status.GetSettings().GetFallback()
}

func (a *app) rulesOn() bool {
	if v, ok := a.pend.rulesEnabled.get(); ok {
		return v
	}
	// A daemon from before the rules switch reports no revision and cannot turn rules off.
	return a.status == nil || a.status.Revision == 0 || a.status.Settings.GetRulesEnabled()
}

func (a *app) alwaysOnProxy() bool {
	if v, ok := a.pend.alwaysOn.get(); ok {
		return v
	}
	return a.status.GetSettings().GetAlwaysOnProxy()
}

func (a *app) allowLAN() bool {
	if v, ok := a.pend.allowLAN.get(); ok {
		return v
	}
	return a.status.GetSettings().GetAllowLan()
}

// dohURL is the DNS-over-HTTPS resolver as shown.
func (a *app) dohURL() string {
	if v, ok := a.pend.doh.get(); ok {
		return v
	}
	if v := a.status.GetSettings().GetDohDns(); v != "" {
		return v
	}
	return "https://1.1.1.1/dns-query"
}

// logLevel is Xray's log level as shown: normalized, and warning when unset, which is
// what a daemon from before the setting reports.
func (a *app) logLevel() string {
	if v, ok := a.pend.logLevel.get(); ok {
		return v
	}
	if v, ok := normalizeLogLevel(a.status.GetSettings().GetXrayLogLevel()); ok {
		return v
	}
	return "warning"
}

// normalizeLogLevel is the daemon's spelling of a level, and whether it was set at all.
func normalizeLogLevel(level string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "":
		return "", false
	case "warn":
		return "warning", true
	default:
		return strings.ToLower(strings.TrimSpace(level)), true
	}
}

func (a *app) gateway() string {
	if v, ok := a.pend.gateway.get(); ok {
		return v
	}
	if v := a.status.GetSettings().GetTunGateway(); v != "" {
		return v
	}
	return defaultGateway
}

func (a *app) subInterval() uint32 {
	if v, ok := a.pend.subInterval.get(); ok {
		return v
	}
	if v := a.status.GetSettings().GetSubIntervalMinutes(); v > 0 {
		return v
	}
	return 12 * 60
}

// analyticsOn is the person's choice as shown; analytics is on out of the box.
func (a *app) analyticsOn() bool {
	if a.pendingAnalytics != nil {
		return *a.pendingAnalytics
	}
	if v, ok := a.pend.analytics.get(); ok {
		return v
	}
	if s := a.status.GetSettings(); s != nil {
		return s.GetAnalytics()
	}
	return true
}

func normalizeUpdateChannel(ch pb.UpdateChannel) pb.UpdateChannel {
	if ch == pb.UpdateChannel_UPDATE_CHANNEL_BETA {
		return pb.UpdateChannel_UPDATE_CHANNEL_BETA
	}
	return pb.UpdateChannel_UPDATE_CHANNEL_STABLE
}

func updateChannelString(ch pb.UpdateChannel) string {
	if normalizeUpdateChannel(ch) == pb.UpdateChannel_UPDATE_CHANNEL_BETA {
		return "beta"
	}
	return "stable"
}

func parseUpdateChannelString(v string) pb.UpdateChannel {
	if strings.EqualFold(strings.TrimSpace(v), "beta") {
		return pb.UpdateChannel_UPDATE_CHANNEL_BETA
	}
	return pb.UpdateChannel_UPDATE_CHANNEL_STABLE
}

func (a *app) effectiveUpdateChannel() pb.UpdateChannel {
	if v, ok := a.pend.updateChannel.get(); ok {
		return normalizeUpdateChannel(v)
	}
	if !a.reachable || a.status.GetSettings().GetUpdateChannel() == pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED {
		return normalizeUpdateChannel(a.rememberedChannel)
	}
	return normalizeUpdateChannel(a.status.GetSettings().GetUpdateChannel())
}

// updateChannel is the update channel as shown; stable is the default.
func (a *app) updateChannel() string {
	return updateChannelString(a.effectiveUpdateChannel())
}

func (a *app) betaUpdatesOn() bool {
	return a.effectiveUpdateChannel() == pb.UpdateChannel_UPDATE_CHANNEL_BETA
}

func (a *app) setBetaUpdates(on bool) {
	if on {
		a.setUpdateChannel("beta")
		return
	}
	a.setUpdateChannel("stable")
}

// activeKey is the selected server, as shown.
func (a *app) activeKey() (serverKey, bool) {
	if v, ok := a.pend.active.get(); ok {
		return v, true
	}
	st := a.status
	if st == nil || st.ActiveConfigId == "" || a.selectionGone() {
		return serverKey{}, false
	}
	return serverKey{st.ActiveSubscriptionId, st.ActiveConfigId}, true
}

// selectionGone reports that the selected server was removed and nothing runs on it, so
// there is no selection to show. While something does run, the daemon keeps it going from
// its copy: removing a server must not cut the tunnel or send traffic outside it.
func (a *app) selectionGone() bool {
	st := a.status
	return st.GetActiveStale() && !a.wantsOn() && !st.GetProxyRunning()
}

// ruleList is the rules as shown: the daemon's, less those being removed, with those
// being switched on or off showing it already.
func (a *app) ruleList() []*pb.RoutingRule {
	if len(a.pend.ruleRemoved) == 0 && len(a.pend.ruleEnabled) == 0 {
		return a.rules.rules
	}
	out := make([]*pb.RoutingRule, 0, len(a.rules.rules))
	for _, r := range a.rules.rules {
		if o := a.pend.ruleRemoved[r.RuleTag]; o != nil {
			if gone, ok := o.get(); ok && gone {
				continue
			} else if !o.on {
				delete(a.pend.ruleRemoved, r.RuleTag)
			}
		}
		if o := a.pend.ruleEnabled[r.RuleTag]; o != nil {
			if on, ok := o.get(); ok && r.Disabled == on {
				c := proto.Clone(r).(*pb.RoutingRule) // a copy: the daemon's rule is not touched
				c.Disabled = !on
				r = c
			} else if !o.on {
				delete(a.pend.ruleEnabled, r.RuleTag)
			}
		}
		out = append(out, r)
	}
	return out
}

// ---- changes ----

// mutate asks the daemon for a change that already shows. If the daemon accepts it, the
// change is held until the status carries it; if not, revert puts the screen back.
//
// It fetches no lists: the daemon announces every change with a status of a new revision,
// and applyStatus fetches them for that.
func (a *app) mutate(failPrefix string, settle, revert func(), call func(ctx context.Context) error) {
	a.mutateThen(failPrefix, settle, func() bool {
		if revert != nil {
			revert()
		}
		return true
	}, nil, call)
}

// mutateThen is mutate for a change made outside the panel: failed also hears of a refusal,
// to report it where the change was made. revert reports whether the change was still the
// person's latest choice; a refusal of one they have replaced is not news to them.
func (a *app) mutateThen(failPrefix string, settle func(), revert func() bool, failed func(title string, err error), call func(ctx context.Context) error) {
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		err := call(ctx)
		a.postUI(func() {
			if err != nil {
				if !revert() {
					return
				}
				a.fail(failPrefix, err)
				if failed != nil {
					failed(strings.TrimSuffix(failPrefix, ": "), err)
				}
				return
			}
			if settle != nil {
				settle()
			}
		})
	})
}

// choose shows a setting's new value and saves it, one call at a time: a choice made while
// an earlier one is on its way goes out when that one returns, so the daemon hears the
// last choice last. An answer to an older choice is not the person's any more: it neither
// settles the newer one nor takes it back.
func choose[T comparable](a *app, o *opt[T], v T, failPrefix string, call func(ctx context.Context, v T) error) {
	o.set(v)
	if o.sending {
		return
	}
	o.sending = true
	sendChoice(a, o, failPrefix, call)
}

func sendChoice[T comparable](a *app, o *opt[T], failPrefix string, call func(ctx context.Context, v T) error) {
	v, token := o.v, o.gen
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		err := call(ctx, v)
		a.postUI(func() {
			if o.gen != token && (err != nil || o.v != v) {
				sendChoice(a, o, failPrefix, call)
				return
			}
			o.sending = false
			if err != nil {
				o.revert()
				a.fail(failPrefix, err)
				return
			}
			o.done()
		})
	})
}

func (a *app) setFallback(f pb.Fallback) { a.setFallbackThen(f, nil, nil) }

// setFallbackThen changes the fallback and runs success on the UI completion
// path only if this request still owns the pending choice when the daemon
// accepts it.
func (a *app) setFallbackThen(f pb.Fallback, success func(), failed func(title string, err error)) {
	token := a.pend.fallback.set(f)
	a.syncTrayMenu()
	revert := func() bool {
		if !a.pend.fallback.revertFor(token) {
			return false
		}
		a.syncTrayMenu()
		return true
	}
	settle := func() {
		if a.pend.fallback.doneFor(token) && success != nil {
			success()
		}
	}
	a.mutateThen("Couldn't change the mode: ", settle, revert, failed, func(ctx context.Context) error {
		_, err := a.d.SetFallback(ctx, &pb.SetFallbackRequest{Fallback: f})
		return err
	})
}

func (a *app) selectServer(s server) { a.selectServerThen(s, nil, nil) }

// selectServerThen selects a server and runs success on the UI completion path
// only if this request still owns the pending choice when the daemon accepts it.
func (a *app) selectServerThen(s server, success func(), failed func(title string, err error)) {
	a.selectServerFor("interactive", s, success, failed)
}

// selectServerFor is every selection the app makes. reason is what the daemon counts it
// as: a choice by hand, or the fastest, in the words the command line uses.
func (a *app) selectServerFor(reason string, s server, success func(), failed func(title string, err error)) {
	a.stopFastest() // the last choice is the one that counts
	if a.open == sectionServers {
		a.onSectionClosed(sectionServers)
		a.open = sectionNone
	}
	a.query = ""
	a.requestHeight() // the list folds away, and the window with it
	token := a.pend.active.set(s.key)
	a.syncTrayMenu()
	revert := func() bool {
		if !a.pend.active.revertFor(token) {
			return false
		}
		a.syncTrayMenu()
		return true
	}
	settle := func() {
		if a.pend.active.doneFor(token) && success != nil {
			success()
		}
	}
	a.mutateThen("Couldn't select that server: ", settle, revert, failed, func(ctx context.Context) error {
		_, err := a.d.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: s.key.sub, ConfigId: s.key.cfg, Reason: reason})
		return err
	})
}

func (a *app) setRulesEnabled(on bool) {
	choose(a, &a.pend.rulesEnabled, on, "Couldn't change the rules: ", func(ctx context.Context, on bool) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{RulesEnabled: &on})
		return err
	})
}

func (a *app) setRuleEnabled(tag string, on bool) {
	o := perRule(a.pend.ruleEnabled, tag)
	if o.inFlight() {
		return
	}
	a.rulePendingRev++
	o.set(on)
	a.mutate("Couldn't change that rule: ", func() {
		o.done()
		a.rulePendingRev++
	}, func() {
		o.revert()
		delete(a.pend.ruleEnabled, tag)
		a.rulePendingRev++
	}, func(ctx context.Context) error {
		_, err := a.d.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: []string{tag}, Enabled: on})
		return err
	})
}

func (a *app) removeRule(tag string) {
	a.rulePendingRev++
	o := perRule(a.pend.ruleRemoved, tag)
	o.set(true)
	a.ruleOrder.removing(tag)
	delete(a.swipes, tag)
	a.mutate("Couldn't remove that rule: ", func() {
		a.removalAnswered(&a.ruleOrder, tag, true)
		o.done()
		a.rulePendingRev++
	}, func() {
		a.removalAnswered(&a.ruleOrder, tag, false)
		o.revert()
		delete(a.pend.ruleRemoved, tag)
		a.rulePendingRev++
	}, func(ctx context.Context) error {
		_, err := a.d.RemoveRouting(ctx, &pb.RemoveRoutingRequest{RuleTag: tag})
		return err
	})
}

func (a *app) setAlwaysOnProxy(on bool) {
	choose(a, &a.pend.alwaysOn, on, "Couldn't save the setting: ", func(ctx context.Context, on bool) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{AlwaysOnProxy: &on})
		return err
	})
}

func (a *app) setAllowLAN(on bool) {
	choose(a, &a.pend.allowLAN, on, "Couldn't save the setting: ", func(ctx context.Context, on bool) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{AllowLan: &on})
		return err
	})
}

func (a *app) setDoH(url string) {
	choose(a, &a.pend.doh, url, "Couldn't save the setting: ", func(ctx context.Context, url string) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{DohDns: &url})
		return err
	})
}

func (a *app) setLogLevel(level string) {
	choose(a, &a.pend.logLevel, level, "Couldn't save the setting: ", func(ctx context.Context, level string) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{XrayLogLevel: &level})
		return err
	})
}

func (a *app) setGateway(gateway string) {
	choose(a, &a.pend.gateway, gateway, "Couldn't save the setting: ", func(ctx context.Context, gateway string) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{TunGateway: &gateway})
		return err
	})
}

func (a *app) setSubInterval(minutes uint32) {
	choose(a, &a.pend.subInterval, minutes, "Couldn't save the setting: ", func(ctx context.Context, minutes uint32) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{SubIntervalMinutes: &minutes})
		return err
	})
}

const maxAnalyticsRetries = 3

var analyticsRetryDelay = 15 * time.Second

func (a *app) setAnalytics(on bool) {
	// Keep the choice through a quit, even if the daemon is still starting
	// or the RPC has not returned. Each choice owns an immutable snapshot.
	a.pendingAnalytics = &on
	a.analyticsSaveFailed = false
	a.analyticsRetries = 0
	a.analyticsRetryAt = time.Time{}
	a.saveGUISettings()
	a.sendPendingAnalytics()
	a.refreshUI()
}

func (a *app) retryPendingAnalytics() {
	if a.pendingAnalytics == nil || a.pend.analytics.inFlight() {
		return
	}
	a.analyticsRetries = 0
	a.analyticsRetryAt = time.Time{}
	a.sendPendingAnalytics()
	a.refreshUI()
}

func (a *app) sendPendingAnalytics() {
	if !a.reachable || a.pendingAnalytics == nil || a.pend.analytics.inFlight() {
		return
	}
	choice := a.pendingAnalytics
	a.pend.analytics.set(*choice)
	a.mutate("Couldn't save the setting: ", func() {
		a.pend.analytics.done()
		if *choice {
			a.noticeMarked = true
		}
		if choice != a.pendingAnalytics {
			a.analyticsSaveFailed = false
			a.analyticsRetries = 0
			a.analyticsRetryAt = time.Time{}
			a.sendPendingAnalytics()
			return
		}
		a.pendingAnalytics = nil
		a.analyticsSaveFailed = false
		a.analyticsRetries = 0
		a.analyticsRetryAt = time.Time{}
		a.saveGUISettings()
	}, func() {
		a.pend.analytics.revert()
		// Retain the failed choice for reconnect and surface that it has not
		// been applied to the daemon yet. A newer choice can go immediately.
		if choice != a.pendingAnalytics {
			a.analyticsSaveFailed = false
			a.analyticsRetries = 0
			a.analyticsRetryAt = time.Time{}
			a.sendPendingAnalytics()
			return
		}
		a.analyticsSaveFailed = true
		a.analyticsRetries++
		if a.analyticsRetries < maxAnalyticsRetries {
			a.analyticsRetryAt = nowTime().Add(analyticsRetryDelay)
		} else {
			a.analyticsRetryAt = time.Time{}
		}
		a.refreshUI()
	}, func(ctx context.Context) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{Analytics: choice})
		return err
	})
}

func (a *app) setUpdateChannel(v string) {
	if a.busyUpdate() || a.updates.state.restarting || a.pend.updateChannel.inFlight() {
		return
	}
	ch := parseUpdateChannelString(v)
	if ch == a.effectiveUpdateChannel() {
		return
	}
	a.pend.updateChannel.set(ch)
	a.mutate("Couldn't save the setting: ", func() {
		a.pend.updateChannel.done()
		a.rememberUpdateChannel(ch)
		a.onUpdateChannelChanged(ch, true)
	}, func() {
		a.pend.updateChannel.revert()
		a.runQueuedManualCheck()
	}, func(ctx context.Context) error {
		res, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{UpdateChannel: &ch})
		if err != nil {
			return err
		}
		if res.GetSettings().GetUpdateChannel() == pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED {
			return errors.New("the running daemon predates update channels; update or restart it first")
		}
		if res.GetSettings().GetUpdateChannel() != ch {
			return errors.New("the daemon did not save the requested update channel")
		}
		return nil
	})
}

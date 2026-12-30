package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	masird "github.com/Gozargah/Masir/libs/masir-daemon"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// setupState is what the daemon has saved, as far as a setup file describes it.
type setupState struct {
	status             *pb.Status
	settings, defaults *pb.Settings
	subs               []*pb.Subscription       // a provider's, in the daemon's order
	own                []*pb.SubscriptionConfig // the person's own servers
	unreadable         int                      // subscriptions whose files are damaged
	outbounds          []*pb.TaggedConfig
	inbounds           []*pb.TaggedConfig
	rules              []*pb.RoutingRule
	active             *pb.GetActiveConfigResponse
}

func loadSetupState() (*setupState, error) {
	return callOnce(func(ctx context.Context, c pb.DaemonServiceClient) (*setupState, error) {
		st := &setupState{}
		status, err := c.GetStatus(ctx, &pb.GetStatusRequest{})
		if err != nil {
			return nil, err
		}
		st.status = status.Status
		settings, err := c.GetSettings(ctx, &pb.GetSettingsRequest{})
		if err != nil {
			return nil, err
		}
		st.settings, st.defaults = settings.Settings, settings.Defaults
		list, err := c.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: true})
		if err != nil {
			return nil, err
		}
		for _, s := range list.Subscriptions {
			if s.Local {
				st.own = append(st.own, s.Configs...)
			} else {
				st.subs = append(st.subs, s)
			}
		}
		st.unreadable = len(list.FailedSubscriptionIds)
		outbounds, err := c.ListOutbounds(ctx, &pb.ListOutboundsRequest{})
		if err != nil {
			return nil, err
		}
		st.outbounds = outbounds.Outbounds
		inbounds, err := c.ListInbounds(ctx, &pb.ListInboundsRequest{})
		if err != nil {
			return nil, err
		}
		st.inbounds = inbounds.Inbounds
		rules, err := c.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
		if err != nil {
			return nil, err
		}
		st.rules = rules.Rules
		st.active, err = c.GetActiveConfig(ctx, &pb.GetActiveConfigRequest{})
		return st, err
	})
}

// server finds a server the way the daemon does for a pinned rule: by its id, or else the
// provider's first one with that name.
func (st *setupState) server(subID, cfgID, name string) (key string, ok bool) {
	configs := st.own
	if subID != masird.OwnServersID {
		i := slices.IndexFunc(st.subs, func(s *pb.Subscription) bool { return s.Id == subID })
		if i < 0 {
			return "", false
		}
		configs = st.subs[i].Configs
	}
	if slices.ContainsFunc(configs, func(c *pb.SubscriptionConfig) bool { return c.Id == cfgID }) {
		return nodeKey(subID, cfgID), true
	}
	if subID == masird.OwnServersID || name == "" {
		return "", false
	}
	i := slices.IndexFunc(configs, func(c *pb.SubscriptionConfig) bool { return c.Name == name })
	if i < 0 {
		return "", false
	}
	return nodeKey(subID, configs[i].Id), true
}

// describe names a server in a way that means the same on another machine. name is what it
// was called when it was chosen, for one that is gone. ok is false for that one: its name is
// all that is left, and for a subscription that was removed, that one's id.
func (st *setupState) describe(subID, cfgID, name string) (ref setupRef, ok bool) {
	key, ok := st.server(subID, cfgID, name)
	ref = setupRef{Server: name}
	if subID != masird.OwnServersID {
		ref.Subscription = subID
		for _, s := range st.subs {
			if s.Id == subID {
				ref.Subscription = s.Name
			}
		}
	}
	if !ok {
		return ref, false
	}
	var same []string // the servers this name could mean
	named := func(id string, configs []*pb.SubscriptionConfig) {
		for _, c := range configs {
			if c.Name == ref.Server {
				same = append(same, nodeKey(id, c.Id))
			}
		}
	}
	for _, s := range append([]*pb.Subscription{{Id: masird.OwnServersID, Configs: st.own}}, st.subs...) {
		for _, c := range s.Configs {
			if nodeKey(s.Id, c.Id) == key {
				ref.Server = c.Name
			}
		}
	}
	if ref.Subscription == "" {
		named(masird.OwnServersID, st.own)
	} else {
		for _, s := range st.subs {
			if s.Name == ref.Subscription {
				named(s.Id, s.Configs)
			}
		}
	}
	if len(same) > 1 {
		ref.Number = slices.Index(same, key) + 1
	}
	return ref, true
}

// setupChange is one difference, for people and for --json. Detail never holds a secret.
type setupChange struct {
	Op     string `json:"op"` // add, change or remove
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// setupStep is what one request to the daemon changes. It happens as a whole or not at all.
type setupStep struct {
	changes []setupChange
	// source steps bring in the servers that rules and the selection can name. The rest is
	// planned again once they are done.
	source bool
	run    func(ctx context.Context, c pb.DaemonServiceClient) error
}

type setupPlan struct {
	steps      []setupStep
	extras     []setupChange   // here, not in the file, and left alone
	unresolved []string        // what in the file can't be applied, though the rest can
	problems   []string        // what makes the file unusable here
	touched    map[string]bool // what is added or changed, by kind and name
}

func (p *setupPlan) add(step setupStep) { p.steps = append(p.steps, step) }

func (p *setupPlan) step(op, kind, name, detail string, run func(context.Context, pb.DaemonServiceClient) error) {
	p.add(setupStep{changes: []setupChange{{op, kind, name, detail}}, run: run})
}

func (p *setupPlan) touch(kind, name string) { p.touched[kind+" "+name] = true }

// planner compares a setup with what the daemon has.
type planner struct {
	*setupPlan
	want  *setupWant
	st    *setupState
	prune bool

	subs      []*pb.Subscription // by index in the file; nil will be added
	extraSubs []*pb.Subscription
	own       []*pb.SubscriptionConfig
	extraOwn  []*pb.SubscriptionConfig
}

func planSetup(w *setupWant, st *setupState, prune bool) *setupPlan {
	p := &planner{setupPlan: &setupPlan{touched: map[string]bool{}}, want: w, st: st, prune: prune}
	p.pairSubs()
	p.pairServers()

	// Servers come first, for rules and the selection to name. What decides where unmatched
	// traffic goes comes last, once everything it relies on is there, and so does the removal
	// of what nothing in the file uses.
	p.planSubs()
	p.planServers()
	p.planItems()
	late := p.planSettings()
	p.planRules()
	p.steps = append(p.steps, late.rulesOn...)
	p.planActive()
	p.steps = append(p.steps, late.mode...)
	p.steps = append(p.steps, late.alwaysOn...)
	p.planRemovals()
	return p.setupPlan
}

// pairSubs finds which subscription here each one in the file is: the one with its address,
// or else the only one with its name, whose address changed.
func (p *planner) pairSubs() {
	p.subs = make([]*pb.Subscription, len(p.want.Subscriptions))
	p.extraSubs = slices.Clone(p.st.subs)
	take := func(i int, match func(*pb.Subscription) bool) {
		if p.subs[i] != nil {
			return
		}
		j := slices.IndexFunc(p.extraSubs, match)
		if j < 0 || slices.ContainsFunc(p.extraSubs[j+1:], match) {
			return
		}
		p.subs[i] = p.extraSubs[j]
		p.extraSubs = slices.Delete(p.extraSubs, j, j+1)
	}
	for i, s := range p.want.Subscriptions {
		take(i, func(have *pb.Subscription) bool { return have.Url == s.URL })
	}
	for i, s := range p.want.Subscriptions {
		named := 0
		for _, other := range p.want.Subscriptions {
			if strings.EqualFold(other.Name, s.Name) {
				named++
			}
		}
		if named == 1 {
			take(i, func(have *pb.Subscription) bool { return strings.EqualFold(have.Name, s.Name) })
		}
	}
}

// pairServers does the same for the person's own servers: the same server under the same
// name, else the only one with the name, else the same server under another name.
func (p *planner) pairServers() {
	want := p.want.servers
	p.own = make([]*pb.SubscriptionConfig, len(want))
	p.extraOwn = slices.Clone(p.st.own)
	pass := func(unique bool, same func(masird.SetupServer, *pb.SubscriptionConfig) bool) {
		for i := range want {
			if p.own[i] != nil {
				continue
			}
			match := func(c *pb.SubscriptionConfig) bool { return same(want[i], c) }
			j := slices.IndexFunc(p.extraOwn, match)
			if j < 0 {
				continue
			}
			if unique {
				rivals := 0
				for k := range want {
					if p.own[k] == nil && same(want[k], p.extraOwn[j]) {
						rivals++
					}
				}
				if rivals > 1 || slices.ContainsFunc(p.extraOwn[j+1:], match) {
					continue
				}
			}
			p.own[i] = p.extraOwn[j]
			p.extraOwn = slices.Delete(p.extraOwn, j, j+1)
		}
	}
	content := func(s masird.SetupServer, c *pb.SubscriptionConfig) bool { return s.ContentID == c.ContentId }
	name := func(s masird.SetupServer, c *pb.SubscriptionConfig) bool { return s.Name == c.Name }
	pass(false, func(s masird.SetupServer, c *pb.SubscriptionConfig) bool { return name(s, c) && content(s, c) })
	pass(true, name)
	pass(true, content)
}

func (p *planner) planSubs() {
	for i, s := range p.want.Subscriptions {
		have := p.subs[i]
		if have == nil {
			p.add(setupStep{source: true,
				changes: []setupChange{{"add", "subscription", s.Name, strings.Join([]string{hostOf(s.URL), intervalText(s.Interval)}, ", ")}},
				run: func(ctx context.Context, c pb.DaemonServiceClient) error {
					_, err := c.AddSubscription(ctx, &pb.AddSubscriptionRequest{Url: s.URL, Name: s.Name, CustomUpdateIntervalMinutes: s.Interval})
					return err
				}})
			continue
		}
		req := &pb.AlterSubscriptionRequest{Id: have.Id}
		var what []string
		if have.Name != s.Name {
			req.Name = &s.Name
			what = append(what, "renamed to "+quoted(s.Name))
		}
		if have.Url != s.URL {
			req.Url = &s.URL
			what = append(what, "a new address at "+hostOf(s.URL))
		}
		if have.CustomUpdateIntervalMinutes != s.Interval {
			req.CustomUpdateIntervalMinutes = &s.Interval
			what = append(what, intervalText(s.Interval))
		}
		if len(what) > 0 {
			p.add(setupStep{source: true, changes: []setupChange{{"change", "subscription", have.Name, strings.Join(what, ", ")}},
				run: func(ctx context.Context, c pb.DaemonServiceClient) error {
					_, err := c.AlterSubscription(ctx, req)
					return err
				}})
		}
	}
}

func intervalText(m uint32) string {
	if m == 0 {
		return "refreshed as the subInterval setting says"
	}
	return "refreshed every " + minutes(m)
}

func (p *planner) planServers() {
	var adds []setupStep
	for i, s := range p.want.servers {
		have := p.own[i]
		if have == nil {
			adds = append(adds, setupStep{source: true, changes: []setupChange{{"add", "server", s.Name, ""}},
				run: func(ctx context.Context, c pb.DaemonServiceClient) error {
					_, err := c.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: s.JSON, Name: s.Name})
					return err
				}})
			continue
		}
		req := &pb.AlterLocalConfigRequest{ConfigId: have.Id, ExpectedContentId: have.ContentId}
		var what []string
		if have.Name != s.Name {
			what = append(what, "renamed to "+quoted(s.Name))
		}
		if have.ContentId != s.ContentID {
			req.Json = &s.JSON
			what = append(what, "new settings")
		}
		if len(what) > 0 {
			req.Name = &s.Name
			p.add(setupStep{source: true, changes: []setupChange{{"change", "server", have.Name, strings.Join(what, ", ")}},
				run: func(ctx context.Context, c pb.DaemonServiceClient) error {
					_, err := c.AlterLocalConfig(ctx, req)
					return err
				}})
		}
	}
	// The daemon puts each new server first, so the last one in the file goes in first.
	slices.Reverse(adds)
	p.steps = append(p.steps, adds...)
}

func (p *planner) planItems() {
	plan := func(kind string, want []setupItem, have []*pb.TaggedConfig, add, alter func(context.Context, pb.DaemonServiceClient, string, string) error) {
		for _, it := range want {
			i := slices.IndexFunc(have, func(t *pb.TaggedConfig) bool { return t.Tag == it.Tag })
			op, save := "add", add
			if i >= 0 {
				if sameJSON(withoutTag([]byte(have[i].Json)), withoutTag(it.Config)) {
					continue
				}
				op, save = "change", alter
			}
			p.touch(kind, it.Tag)
			p.step(op, kind, it.Tag, "", func(ctx context.Context, c pb.DaemonServiceClient) error {
				return save(ctx, c, it.Tag, string(it.Config))
			})
		}
	}
	plan("outbound", p.want.Outbounds, p.st.outbounds,
		func(ctx context.Context, c pb.DaemonServiceClient, tag, raw string) error {
			_, err := c.AddOutbound(ctx, &pb.AddOutboundRequest{Tag: tag, OutboundJson: raw})
			return err
		}, func(ctx context.Context, c pb.DaemonServiceClient, tag, raw string) error {
			_, err := c.AlterOutbound(ctx, &pb.AlterOutboundRequest{Tag: tag, OutboundJson: raw})
			return err
		})
	plan("inbound", p.want.Inbounds, p.st.inbounds,
		func(ctx context.Context, c pb.DaemonServiceClient, tag, raw string) error {
			_, err := c.AddInbound(ctx, &pb.AddInboundRequest{Tag: tag, InboundJson: raw})
			return err
		}, func(ctx context.Context, c pb.DaemonServiceClient, tag, raw string) error {
			_, err := c.AlterInbound(ctx, &pb.AlterInboundRequest{Tag: tag, InboundJson: raw})
			return err
		})
}

// lateSettings wait for something else to be in place.
type lateSettings struct{ rulesOn, mode, alwaysOn []setupStep }

func (p *planner) planSettings() (late lateSettings) {
	if p.want.Settings == nil {
		return late
	}
	type value struct {
		s setting
		v string
	}
	var now []value
	for _, s := range settingsTable {
		have, def := s.get(p.st.settings), s.get(p.st.defaults)
		v, listed := p.want.settings[s.key]
		if !listed {
			if have == def {
				continue
			}
			// Leaving analytics out of a file isn't a wish to turn it back on, and the
			// proxy can't take unmatched traffic before there is one.
			keep := s.key == "analytics" || (s.kind == "mode" && def == "proxy" && !p.willHaveActive())
			if !p.prune || keep {
				p.extras = append(p.extras, setupChange{Kind: "setting", Name: s.key, Detail: plainValue(s, have)})
				continue
			}
			v = def
		}
		if v == have {
			continue
		}
		switch {
		case s.kind == "mode":
			if v == "proxy" && !p.willHaveActive() {
				if p.want.Active == nil {
					p.problems = append(p.problems, "settings.routingMode: proxy needs a server, and none is selected here. Name one in active.")
				} else {
					p.unresolved = append(p.unresolved, "Setting routingMode: proxy needs the active server, which isn't here.")
				}
				continue
			}
			late.mode = append(late.mode, setupStep{changes: []setupChange{settingChange(s, have, v)},
				run: func(ctx context.Context, c pb.DaemonServiceClient) error {
					to := pb.Fallback_FALLBACK_DIRECT
					if v == "proxy" {
						to = pb.Fallback_FALLBACK_PROXY
					}
					_, err := c.SetFallback(ctx, &pb.SetFallbackRequest{Fallback: to})
					return err
				}})
		case s.key == "alwaysOnProxy": // starts Xray, so what it runs must be there
			late.alwaysOn = append(late.alwaysOn, settingsStep([]setting{s}, []string{v}, p.st))
		case s.key == "rulesEnabled" && v == "true":
			late.rulesOn = append(late.rulesOn, settingsStep([]setting{s}, []string{v}, p.st))
		default:
			now = append(now, value{s, v})
		}
	}
	if len(now) > 0 {
		var which []setting
		var values []string
		for _, n := range now {
			which, values = append(which, n.s), append(values, n.v)
		}
		p.add(settingsStep(which, values, p.st))
	}
	return late
}

func settingChange(s setting, have, v string) setupChange {
	return setupChange{"change", "setting", s.key, plainValue(s, have) + " → " + plainValue(s, v)}
}

func plainValue(s setting, v string) string {
	switch {
	case s.kind == "bool" && v == "true":
		return "on"
	case s.kind == "bool":
		return "off"
	case v == "":
		return "(none)"
	}
	return strings.ReplaceAll(v, ",", ", ")
}

// settingsStep saves several settings at once, and checks that the daemon knew them all: an
// older one ignores a setting it doesn't have.
func settingsStep(which []setting, values []string, st *setupState) setupStep {
	step := setupStep{}
	req := &pb.UpdateSettingsRequest{}
	for i, s := range which {
		step.changes = append(step.changes, settingChange(s, s.get(st.settings), values[i]))
		s.apply(req, values[i])
	}
	step.run = func(ctx context.Context, c pb.DaemonServiceClient) error {
		res, err := c.UpdateSettings(ctx, req)
		if err != nil {
			return err
		}
		for i, s := range which {
			if s.get(res.Settings) != values[i] {
				return fail("the running daemon didn't save %s; it may be older than this masir", s.key)
			}
		}
		return nil
	}
	return step
}

type found int

const (
	foundNow   found = iota
	foundLater       // its subscription or server is about to be added
	notFound         // nothing here has that name
	noSource         // not even the subscription it names
)

// find looks up the server a reference in the file means. Subscriptions and servers of the
// file count first; only a name the file doesn't have can mean one that is just here.
func (p *planner) find(ref setupRef) (key string, state found, why string) {
	var same []string // "" is one that isn't here yet
	listed := false
	if ref.Subscription == "" {
		for i, s := range p.want.servers {
			if s.Name != ref.Server {
				continue
			}
			listed = true
			if have := p.own[i]; have != nil {
				same = append(same, nodeKey(masird.OwnServersID, have.Id))
			} else {
				same = append(same, "")
			}
		}
		if !listed && !p.removes(p.want.Servers != nil) {
			for _, c := range p.extraOwn {
				if c.Name == ref.Server {
					same = append(same, nodeKey(masird.OwnServersID, c.Id))
				}
			}
		}
		if len(same) == 0 {
			return "", noSource, fmt.Sprintf("you have no server of your own called %q", ref.Server)
		}
	} else {
		from := []*pb.Subscription{}
		for i, s := range p.want.Subscriptions {
			if s.Name != ref.Subscription {
				continue
			}
			have := p.subs[i]
			if have == nil || have.Url != s.URL {
				return "", foundLater, ""
			}
			from = append(from, have)
		}
		if len(from) == 0 && !p.removes(p.want.Subscriptions != nil) {
			for _, s := range p.extraSubs {
				if s.Name == ref.Subscription {
					from = append(from, s)
				}
			}
		}
		if len(from) == 0 {
			return "", noSource, fmt.Sprintf("no subscription is called %q", ref.Subscription)
		}
		for _, s := range from {
			for _, c := range s.Configs {
				if c.Name == ref.Server {
					same = append(same, nodeKey(s.Id, c.Id))
				}
			}
		}
	}
	n := ref.Number
	switch {
	case len(same) == 0:
		return "", notFound, fmt.Sprintf("the subscription %q has no server called %q", ref.Subscription, ref.Server)
	case n == 0 && len(same) > 1:
		return "", notFound, fmt.Sprintf("%d servers are called %q; add a number to say which one", len(same), ref.Server)
	case n > len(same):
		return "", notFound, fmt.Sprintf("there is no number %d, only %s called %q", n, counted(len(same), "server"), ref.Server)
	case n == 0:
		n = 1
	}
	if same[n-1] == "" {
		return "", foundLater, ""
	}
	return same[n-1], foundNow, ""
}

// removes reports whether things that aren't in a section of the file are removed.
func (p *planner) removes(listed bool) bool { return p.prune && listed }

func (p *planner) willHaveActive() bool {
	if p.st.active.GetConfigId() != "" {
		return true
	}
	if p.want.Active == nil {
		return false
	}
	_, state, _ := p.find(*p.want.Active)
	return state == foundNow || state == foundLater
}

func (p *planner) planRules() {
	if p.want.Rules == nil {
		return
	}
	order := make([]string, len(p.st.rules)) // as it will be before anything is moved
	for i, r := range p.st.rules {
		order[i] = r.RuleTag
	}
	var wanted []string
	for i := range p.want.Rules {
		r := &p.want.Rules[i]
		at := slices.IndexFunc(p.st.rules, func(have *pb.RoutingRule) bool { return have.RuleTag == r.Name })
		if at >= 0 {
			wanted = append(wanted, r.Name)
			p.planRule(r, p.st.rules[at])
		} else if p.planRule(r, nil) {
			wanted, order = append(wanted, r.Name), append(order, r.Name)
		}
	}
	for _, have := range p.st.rules {
		if slices.ContainsFunc(p.want.Rules, func(r setupRule) bool { return r.Name == have.RuleTag }) {
			continue
		}
		if !p.prune {
			p.extras = append(p.extras, setupChange{Kind: "rule", Name: have.RuleTag, Detail: "checked after the rules in the file"})
			wanted = append(wanted, have.RuleTag)
			continue
		}
		order = slices.DeleteFunc(order, func(name string) bool { return name == have.RuleTag })
		p.step("remove", "rule", have.RuleTag, "", func(ctx context.Context, c pb.DaemonServiceClient) error {
			_, err := c.RemoveRouting(ctx, &pb.RemoveRoutingRequest{RuleTag: have.RuleTag})
			return err
		})
	}
	for _, m := range movesTo(order, wanted) {
		p.step("change", "rule", m.name, fmt.Sprintf("moved to position %d", m.to+1), func(ctx context.Context, c pb.DaemonServiceClient) error {
			_, err := c.MoveRouting(ctx, &pb.MoveRoutingRequest{RuleTag: m.name, Index: uint32(m.to)})
			return err
		})
	}
}

// planRule plans one rule of the file, against the rule here with its name, or nil. It
// reports whether the rule can be there.
func (p *planner) planRule(r *setupRule, have *pb.RoutingRule) bool {
	target, goes := r.Target, r.Target
	missing := pb.MissingServer_MISSING_SERVER_UNSPECIFIED
	sameTarget := have != nil && have.Target == target
	if r.Via != nil {
		goes = r.Via.String()
		missing = pb.MissingServer_MISSING_SERVER_BLOCK
		if r.IfMissing == "proxy" {
			missing = pb.MissingServer_MISSING_SERVER_USE_SELECTED
		}
		key, state, why := p.find(*r.Via)
		target = "config:" + key
		var now string
		var described bool
		if have != nil && strings.HasPrefix(have.Target, "config:") {
			subID, cfgID := splitKey(strings.TrimPrefix(have.Target, "config:"))
			now, _ = p.st.server(subID, cfgID, have.TargetName)
			ref, _ := p.st.describe(subID, cfgID, have.TargetName)
			described = ref == *r.Via
		}
		sameTarget = now != "" && now == key
		if state != foundNow && described {
			// The file means the server this rule is already pinned to, here or gone.
			sameTarget, state = true, foundNow
		}
		if state == notFound || state == noSource {
			p.touch("rule", r.Name)
			why = fmt.Sprintf("Rule %q: %s.", r.Name, why)
			if state == noSource {
				p.problems = append(p.problems, why)
			} else {
				p.unresolved = append(p.unresolved, why)
			}
			return false
		}
		if state == foundLater {
			goes += ", looked up once it is here"
		}
	}
	if r.Via != nil {
		goes += "; " + missingText(missing)
	}

	if have == nil {
		p.touch("rule", r.Name)
		detail := "goes to " + goes
		if r.Disabled {
			detail += "; off"
		}
		p.step("add", "rule", r.Name, detail, func(ctx context.Context, c pb.DaemonServiceClient) error {
			return addSetupRule(ctx, c, r, target, missing)
		})
		return true
	}

	off := func() {
		p.step("change", "rule", r.Name, "turned off", func(ctx context.Context, c pb.DaemonServiceClient) error {
			_, err := c.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: []string{r.Name}, Reason: r.DisabledReason})
			return err
		})
	}
	if r.Disabled && (!have.Disabled || (r.DisabledReason != "" && r.DisabledReason != have.DisabledReason)) {
		off() // before the rest: what it matches next must not run
	}
	req := &pb.AlterRoutingRequest{RuleTag: r.Name, WhenMissing: missing}
	var what []string
	if !sameJSON([]byte(have.RuleJson), r.Match) {
		req.RuleJson = new(string(r.Match))
		what = append(what, "matches "+matchDiff([]byte(have.RuleJson), r.Match))
	}
	if !sameTarget {
		req.Target = &target
		what = append(what, "goes to "+goes)
	} else if have.WhenMissing != missing {
		what = append(what, missingText(missing))
	}
	if len(what) > 0 {
		p.touch("rule", r.Name)
		p.step("change", "rule", r.Name, strings.Join(what, "; "), func(ctx context.Context, c pb.DaemonServiceClient) error {
			_, err := c.AlterRouting(ctx, req)
			return err
		})
	}
	if !r.Disabled && have.Disabled {
		p.touch("rule", r.Name)
		p.step("change", "rule", r.Name, "turned on", func(ctx context.Context, c pb.DaemonServiceClient) error {
			_, err := c.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: []string{r.Name}, Enabled: true})
			return err
		})
	}
	return true
}

// addSetupRule adds a rule. The daemon has no way to add one that is off, and one that is on
// for even a moment moves live traffic. So it goes in matching nothing, is turned off, and
// only then gets its real match.
func addSetupRule(ctx context.Context, c pb.DaemonServiceClient, r *setupRule, target string, missing pb.MissingServer) error {
	if !r.Disabled {
		_, err := c.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: r.Name, RuleJson: string(r.Match), Target: target, WhenMissing: missing})
		return err
	}
	if _, err := c.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: r.Name, RuleJson: matchesNothing, Target: target, WhenMissing: missing}); err != nil {
		return err
	}
	_, err := c.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: []string{r.Name}, Reason: r.DisabledReason})
	if err == nil {
		_, err = c.AlterRouting(ctx, &pb.AlterRoutingRequest{RuleTag: r.Name, RuleJson: new(string(r.Match)), WhenMissing: missing})
	}
	if err != nil {
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), rpcTimeoutShort)
		defer cancel()
		_, _ = c.RemoveRouting(undo, &pb.RemoveRoutingRequest{RuleTag: r.Name})
	}
	return err
}

const matchesNothing = `{"domain":["full:masir.invalid"]}` // .invalid never resolves (RFC 2606)

type ruleMove struct {
	name string
	to   int // the index the rule ends up at
}

// movesTo turns order into want, which holds the same names, moving as few as it can: each
// move changes the running config.
func movesTo(order, want []string) []ruleMove {
	// The longest run of rules that are already in the right order stays where it is.
	at := make(map[string]int, len(order))
	for i, name := range order {
		at[name] = i
	}
	best, prev := make([]int, len(want)), make([]int, len(want))
	last := -1
	for i := range want {
		best[i], prev[i] = 1, -1
		for j := range i {
			if at[want[j]] < at[want[i]] && best[j]+1 > best[i] {
				best[i], prev[i] = best[j]+1, j
			}
		}
		if last < 0 || best[i] > best[last] {
			last = i
		}
	}
	stays := map[string]bool{}
	for ; last >= 0; last = prev[last] {
		stays[want[last]] = true
	}
	var moves []ruleMove
	cur := slices.Clone(order)
	for i, name := range want {
		if stays[name] {
			continue
		}
		cur = slices.DeleteFunc(cur, func(n string) bool { return n == name })
		to := 0
		if i > 0 {
			to = slices.Index(cur, want[i-1]) + 1
		}
		cur = slices.Insert(cur, to, name)
		moves = append(moves, ruleMove{name, to})
	}
	return moves
}

// matchDiff says how a rule's match changes: the values that come and go for each list, and
// before and after for anything else.
func matchDiff(before, after []byte) string {
	var old, now map[string]any
	if json.Unmarshal(before, &old) != nil || json.Unmarshal(after, &now) != nil {
		return string(after)
	}
	keys := map[string]bool{}
	for k := range old {
		keys[k] = true
	}
	for k := range now {
		keys[k] = true
	}
	var parts []string
	for _, k := range sortedKeys(keys) {
		was, will := ruleMatch(old).values(k), ruleMatch(now).values(k)
		_, wasList := old[k].([]any)
		_, isList := now[k].([]any)
		var diff []string
		if (wasList || old[k] == nil) && (isList || now[k] == nil) {
			for _, v := range will {
				if !slices.Contains(was, v) {
					diff = append(diff, "+"+v)
				}
			}
			for _, v := range was {
				if !slices.Contains(will, v) {
					diff = append(diff, "-"+v)
				}
			}
		}
		a, _ := json.Marshal(old[k])
		b, _ := json.Marshal(now[k])
		if len(diff) == 0 && string(a) != string(b) {
			diff = []string{string(a), "→", string(b)}
		}
		if len(diff) > 0 {
			parts = append(parts, k+" "+strings.Join(diff, " "))
		}
	}
	return strings.Join(parts, ", ")
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (p *planner) planActive() {
	if p.want.Active == nil {
		return
	}
	ref := *p.want.Active
	key, state, why := p.find(ref)
	now := ""
	if cur := p.st.active; cur.GetConfigId() != "" {
		if nodeKey(cur.SubscriptionId, cur.ConfigId) == key {
			return
		}
		have, _ := p.st.describe(cur.SubscriptionId, cur.ConfigId, p.st.activeName())
		_, here := p.st.describe(cur.SubscriptionId, cur.ConfigId, "") // and not another one with its name
		if state != foundNow && have == ref {
			return // the server that is already active, and may be gone from its list
		}
		now = have.String() + " → "
		if !here { // its subscription may be gone too, and then has only an id
			now = quoted(have.Server) + ", which is gone, → "
		}
	}
	switch state {
	case noSource:
		p.problems = append(p.problems, "Active server: "+why+".")
		return
	case notFound:
		p.unresolved = append(p.unresolved, "Active server: "+why+".")
		return
	}
	p.step("change", "active server", "", now+ref.String(), func(ctx context.Context, c pb.DaemonServiceClient) error {
		subID, cfgID := splitKey(key)
		_, err := c.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgID, Reason: "api"})
		return err
	})
}

func (st *setupState) activeName() string {
	if c := st.active.GetConfig(); c != nil {
		return c.Name
	}
	return st.status.GetActiveConfigName()
}

// planRemovals removes, or with no --prune only reports, what the file's sections don't
// have. Rules are in planRules: their place matters.
func (p *planner) planRemovals() {
	extra := func(kind, name, detail string, run func(context.Context, pb.DaemonServiceClient) error) {
		if !p.prune {
			p.extras = append(p.extras, setupChange{Kind: kind, Name: name})
			return
		}
		p.step("remove", kind, name, detail, run)
	}
	items := func(kind string, want []setupItem, have []*pb.TaggedConfig, remove func(context.Context, pb.DaemonServiceClient, string) error) {
		for _, t := range have {
			if want != nil && !slices.ContainsFunc(want, func(it setupItem) bool { return it.Tag == t.Tag }) {
				// The daemon keeps an outbound a rule uses, and a file without rules leaves them.
				user := slices.IndexFunc(p.st.rules, func(r *pb.RoutingRule) bool { return r.Target == "outbound:"+t.Tag })
				if kind == "outbound" && p.want.Rules == nil && user >= 0 {
					p.extras = append(p.extras, setupChange{Kind: kind, Name: t.Tag, Detail: fmt.Sprintf("the rule %q uses it", p.st.rules[user].RuleTag)})
					continue
				}
				extra(kind, t.Tag, "", func(ctx context.Context, c pb.DaemonServiceClient) error { return remove(ctx, c, t.Tag) })
			}
		}
	}
	items("outbound", p.want.Outbounds, p.st.outbounds, func(ctx context.Context, c pb.DaemonServiceClient, tag string) error {
		_, err := c.RemoveOutbound(ctx, &pb.RemoveOutboundRequest{Tag: tag})
		return err
	})
	items("inbound", p.want.Inbounds, p.st.inbounds, func(ctx context.Context, c pb.DaemonServiceClient, tag string) error {
		_, err := c.RemoveInbound(ctx, &pb.RemoveInboundRequest{Tag: tag})
		return err
	})
	if p.want.Servers != nil {
		for _, s := range p.extraOwn {
			extra("server", s.Name, p.stillUsed(nodeKey(masird.OwnServersID, s.Id)), func(ctx context.Context, c pb.DaemonServiceClient) error {
				_, err := c.RemoveLocalConfig(ctx, &pb.RemoveLocalConfigRequest{ConfigId: s.Id})
				return err
			})
		}
	}
	if p.want.Subscriptions != nil {
		for _, s := range p.extraSubs {
			extra("subscription", s.Name, p.stillUsed(s.Id+"/"), func(ctx context.Context, c pb.DaemonServiceClient) error {
				_, err := c.RemoveSubscription(ctx, &pb.RemoveSubscriptionRequest{Id: s.Id})
				return err
			})
		}
	}
}

// stillUsed warns that a server about to be removed is one the file leaves in use.
func (p *planner) stillUsed(prefix string) string {
	var notes []string
	if a := p.st.active; p.want.Active == nil && a.GetConfigId() != "" && strings.HasPrefix(nodeKey(a.SubscriptionId, a.ConfigId), prefix) {
		notes = append(notes, "the active server keeps running from a copy")
	}
	if p.want.Rules == nil {
		n := 0
		for _, r := range p.st.rules {
			if strings.HasPrefix(r.Target, "config:"+prefix) {
				n++
			}
		}
		if n > 0 {
			notes = append(notes, counted(n, "rule")+" pinned to it")
		}
	}
	return strings.Join(notes, ", ")
}

// text is one difference on a line: + rule "ads": goes to block.
func (ch setupChange) text() string {
	s := ch.Kind
	if ch.Kind == "setting" {
		s += " " + ch.Name
	} else if ch.Name != "" {
		s += " " + strconv.Quote(ch.Name)
	}
	if ch.Detail != "" {
		s += ": " + ch.Detail
	}
	return s
}

package setup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/rulecheck"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/setupfile"
)

// Input is what a plan is made from.
type Input struct {
	Want    *Want
	Saved   store.State              // it isn't changed
	Subs    *subs.Draft              // of what is saved; the plan changes it
	Fetched map[string]*subs.Fetched // what subscriptions sent, by their address
	Prune   bool
	Geo     rulecheck.Data
}

// Plan is the setup as it will be, and how that differs from what is here.
type Plan struct {
	State   store.State
	Changes []Change
	Kept    []Change // here, not in the file, and left alone
	// Fetch is the subscriptions to download before this is a plan, by address. The rest is
	// planned all the same, so a file that can't be used is refused without any network.
	Fetch    map[string]string // address to name
	Problems []string          // what makes the file unusable here
}

// Change is one difference, for people and for programs. Detail never holds a secret.
type Change struct{ Op, Kind, Name, Detail string } // Op is add, change or remove

type planner struct {
	*Plan
	Input

	before  []setupfile.Source // the servers there were
	source  []*source          // the subscriptions of the file, in its order
	extra   []*source          // the others
	own     []string           // ids of the file's own servers, in its order
	newOwn  map[string]bool
	touched map[string]bool // outbounds, inbounds and rules that are new or changed
}

// source is a subscription here, before and after.
type source struct {
	id, name, url string
	waits         bool // for its download, so its servers aren't known
	gone          bool
}

// Make plans in.Want. While Fetch isn't empty, download those and make a new plan.
func Make(in Input) *Plan {
	p := &planner{Input: in, Plan: &Plan{State: in.Saved.Clone(), Fetch: map[string]string{}},
		newOwn: map[string]bool{}, touched: map[string]bool{}}
	p.before = sources(in.Subs)
	activeBefore, damaged := in.Subs.Active()

	// Servers come first, for rules and the selection to name, and removals of what the file
	// leaves out before what may still rely on them, so that is found out.
	var removals []Change
	p.planSubs(&removals)
	p.planServers(&removals)
	p.planItems(&removals)
	p.planRules()
	p.planActive(activeBefore, damaged)
	p.planSettings()
	p.Changes = append(p.Changes, removals...)
	return p.Plan
}

func sources(d *subs.Draft) []setupfile.Source {
	out := []setupfile.Source{{ID: subs.LocalID, Own: true, Servers: entries(d.Own())}}
	for _, s := range d.Subscriptions() {
		out = append(out, setupfile.Source{ID: s.ID, Name: s.Name, Servers: entries(s.Configs)})
	}
	return out
}

func entries(configs []subs.Config) []setupfile.Entry {
	out := make([]setupfile.Entry, len(configs))
	for i, c := range configs {
		out[i] = setupfile.Entry{ID: c.ID, Name: c.Name, EditedFrom: c.EditedFrom}
	}
	return out
}

func (p *planner) change(op, kind, name, detail string) {
	p.Changes = append(p.Changes, Change{op, kind, name, detail})
}

func (p *planner) bad(format string, a ...any) {
	p.Problems = append(p.Problems, fmt.Sprintf(format, a...))
}

// extraOne removes what a section of the file doesn't have, or reports it. It says whether
// it is to be removed.
func (p *planner) extraOne(removals *[]Change, kind, name, detail string) bool {
	if !p.Prune {
		p.Kept = append(p.Kept, Change{Kind: kind, Name: name})
		return false
	}
	*removals = append(*removals, Change{"remove", kind, name, detail})
	return true
}

func (p *planner) planSubs(removals *[]Change) {
	have, rest := p.pairSubs()
	for i, s := range p.Want.Subscriptions {
		fetched := p.Fetched[s.URL]
		if have[i] == nil {
			p.change("add", "subscription", s.Name, hostOf(s.URL)+", "+intervalText(s.Interval))
			src := &source{name: s.Name, url: s.URL, waits: fetched == nil}
			if fetched == nil {
				p.Fetch[s.URL] = s.Name
			} else {
				src.id = p.Subs.Add(s.Name, s.URL, s.Interval, fetched)
			}
			p.source = append(p.source, src)
			continue
		}
		was := *have[i]
		var what []string
		if was.Name != s.Name {
			what = append(what, "renamed to "+strconv.Quote(s.Name))
		}
		if was.CustomIntervalMinutes != s.Interval {
			what = append(what, intervalText(s.Interval))
		}
		moved := was.URL != s.URL
		if moved {
			what = append(what, "a new address at "+hostOf(s.URL))
			if fetched == nil {
				p.Fetch[s.URL] = s.Name
			}
		} else if fetched != nil {
			what = append(what, refreshed)
		}
		if len(what) > 0 {
			p.Subs.Alter(was.ID, s.Name, s.URL, s.Interval, fetched)
			p.change("change", "subscription", was.Name, strings.Join(what, ", "))
		}
		p.source = append(p.source, &source{id: was.ID, name: s.Name, url: s.URL, waits: moved && fetched == nil})
	}
	for _, s := range rest {
		src := &source{id: s.ID, name: s.Name, url: s.URL}
		p.extra = append(p.extra, src)
		if p.Want.Subscriptions != nil && p.extraOne(removals, "subscription", s.Name, p.stillUsed(s.ID, "")) {
			p.Subs.Remove(s.ID)
			src.gone = true
		} else if fetched := p.Fetched[s.URL]; fetched != nil {
			p.Subs.Alter(s.ID, s.Name, s.URL, s.CustomIntervalMinutes, fetched)
			p.change("change", "subscription", s.Name, refreshed)
		}
	}
}

const refreshed = "refreshed, to find a server the file names"

// pairSubs finds which subscription here each one in the file is: the one with its address,
// or else the only one with its name, whose address changed.
func (p *planner) pairSubs() (have, rest []*subs.Subscription) {
	want := p.Want.Subscriptions
	have, rest = make([]*subs.Subscription, len(want)), p.Subs.Subscriptions()
	take := func(i int, match func(*subs.Subscription) bool) {
		j := slices.IndexFunc(rest, match)
		if have[i] != nil || j < 0 || slices.ContainsFunc(rest[j+1:], match) {
			return
		}
		have[i] = rest[j]
		rest = slices.Delete(rest, j, j+1)
	}
	for i, s := range want {
		take(i, func(h *subs.Subscription) bool { return h.URL == s.URL })
	}
	for i, s := range want {
		named := 0
		for _, other := range want {
			if strings.EqualFold(other.Name, s.Name) {
				named++
			}
		}
		if named == 1 {
			take(i, func(h *subs.Subscription) bool { return strings.EqualFold(h.Name, s.Name) })
		}
	}
	return have, rest
}

func (p *planner) planServers(removals *[]Change) {
	have, rest := p.pairServers()
	var added []subs.Config
	var addedAt []int
	p.own = make([]string, len(have))
	for i, c := range p.Want.servers {
		if have[i] == nil {
			added, addedAt = append(added, c), append(addedAt, i)
			p.change("add", "server", c.Name, "")
			continue
		}
		was := *have[i]
		p.own[i] = was.ID
		var what []string
		if was.Name != c.Name {
			what = append(what, "renamed to "+strconv.Quote(c.Name))
		}
		if was.ContentID() != c.ContentID() {
			what = append(what, "new settings")
		} else {
			name := c.Name
			c = was // its document stays as it was written
			c.Name = name
		}
		if len(what) > 0 {
			c.ID = was.ID
			p.Subs.ReplaceOwn(c)
			p.change("change", "server", was.Name, strings.Join(what, ", "))
		}
	}
	for i, id := range p.Subs.AddOwn(added) {
		p.own[addedAt[i]] = id
	}
	for _, c := range rest {
		if p.Want.Servers != nil && p.extraOne(removals, "server", c.Name, p.stillUsed(subs.LocalID, c.ID)) {
			p.Subs.RemoveOwn(c.ID)
		}
	}
}

// pairServers finds which of the person's own servers each one in the file is: the same
// server under the same name, else the only one with the name, else the same server under
// another name.
func (p *planner) pairServers() (have []*subs.Config, rest []subs.Config) {
	want := p.Want.servers
	have, rest = make([]*subs.Config, len(want)), slices.Clone(p.Subs.Own())
	pass := func(unique bool, same func(a, b *subs.Config) bool) {
		for i := range want {
			match := func(c subs.Config) bool { return same(&want[i], &c) }
			j := slices.IndexFunc(rest, match)
			if have[i] != nil || j < 0 {
				continue
			}
			if unique {
				rivals := 0
				for k := range want {
					if have[k] == nil && same(&want[k], &rest[j]) {
						rivals++
					}
				}
				if rivals > 1 || slices.ContainsFunc(rest[j+1:], match) {
					continue
				}
			}
			c := rest[j]
			have[i] = &c
			rest = slices.Delete(rest, j, j+1)
		}
	}
	name := func(a, b *subs.Config) bool { return a.Name == b.Name }
	content := func(a, b *subs.Config) bool { return a.ContentID() == b.ContentID() }
	pass(false, func(a, b *subs.Config) bool { return name(a, b) && content(a, b) })
	pass(true, name)
	pass(true, content)
	return have, rest
}

func (p *planner) planItems(removals *[]Change) {
	plan := func(kind string, want []setupfile.Item, items *[]store.Item, add, alter func(string, []byte) error, used func(tag string) string) {
		have := slices.Clone(*items)
		at := func(tag string) int {
			return slices.IndexFunc(have, func(it store.Item) bool { return it.Tag == tag })
		}
		for _, it := range want {
			op, save := "add", add
			if i := at(it.Tag); i >= 0 {
				if sameJSON(setupfile.WithoutTag(have[i].Config), setupfile.WithoutTag(it.Config)) {
					continue
				}
				op, save = "change", alter
			}
			if err := save(it.Tag, it.Config); err != nil {
				p.bad("%s %q: %s.", capital(kind), it.Tag, plain(err))
			}
			p.change(op, kind, it.Tag, "")
		}
		if want == nil {
			return
		}
		for _, it := range have {
			if slices.ContainsFunc(want, func(w setupfile.Item) bool { return w.Tag == it.Tag }) {
				continue
			}
			if by := used(it.Tag); by != "" {
				p.Kept = append(p.Kept, Change{Kind: kind, Name: it.Tag, Detail: fmt.Sprintf("the rule %q uses it", by)})
			} else if p.extraOne(removals, kind, it.Tag, "") {
				*items = slices.DeleteFunc(*items, func(x store.Item) bool { return x.Tag == it.Tag })
			}
		}
	}
	// A file without rules leaves them as they are, and so the outbounds they use.
	plan("outbound", p.Want.Outbounds, &p.State.Outbounds, p.State.AddOutbound, p.State.AlterOutbound, func(tag string) string {
		for _, r := range p.State.Rules {
			if p.Want.Rules == nil && r.Target.Kind == store.TargetOutbound && r.Target.Tag == tag {
				return r.Tag
			}
		}
		return ""
	})
	plan("inbound", p.Want.Inbounds, &p.State.Inbounds, p.State.AddInbound, p.State.AlterInbound, func(string) string { return "" })
}

func (p *planner) planSettings() {
	if p.Want.Settings == nil {
		return
	}
	now, defaults := p.State.Settings, store.DefaultSettings()
	hasActive := func() bool {
		a, err := p.Subs.Active()
		return p.Want.Active != nil || (err == nil && a.ConfigID != "")
	}
	for _, s := range settings {
		have, def := s.get(now), s.get(defaults)
		v, listed := p.Want.settings[s.key]
		if !listed {
			if _, bad := p.Want.Settings[s.key]; bad || have == def {
				continue
			}
			// Leaving analytics out of a file isn't a wish to turn it back on, and the proxy
			// can't take unmatched traffic before there is one.
			keep := s.key == "analytics" || (s.key == "routingMode" && def == string(store.FallbackProxy) && !hasActive())
			if !p.Prune || keep {
				p.Kept = append(p.Kept, Change{Kind: "setting", Name: s.key, Detail: s.shown(have)})
				continue
			}
			v = def
		}
		if v == have {
			continue
		}
		if s.key == "routingMode" && v == string(store.FallbackProxy) && !hasActive() {
			p.bad("settings.routingMode: proxy needs a server, and none is selected here. Name one in active.")
			continue
		}
		if err := s.set(&p.State.Settings, v); err != nil {
			p.bad("settings.%s: %s.", s.key, plain(err))
		}
		detail := s.shown(have) + " → " + s.shown(v)
		if s.shown(have) == s.shown(v) {
			detail = "a new address at " + s.shown(v)
		}
		p.change("change", "setting", s.key, detail)
	}
}

// shown is a value for people. The address of a person's own DNS server can name their
// account, as Redact knows, so only its host is shown.
func (s setting) shown(v string) string {
	switch {
	case v == "":
		return "(none)"
	case s.key == "dohDns" && v != setupfile.PublicDNS:
		return hostOf(v)
	}
	return v
}

type found struct {
	subID string
	c     subs.Config
	later bool   // its subscription waits for a download
	why   string // it isn't here
	// again is the subscription that may have it after a refresh.
	again *source
}

// is reports whether c, which a rule or the selection has, is the server found, or what the
// person made of it: a file says nothing about their version, and so leaves it in use.
func (f found) is(c subs.Config) bool { return c.ID == f.c.ID || c.EditedFrom == f.c.ID }

// find looks up the server ref means. Subscriptions and servers of the file count first;
// only a name the file doesn't have can mean one that is just here.
func (p *planner) find(ref setupfile.Ref) found {
	var same []found
	if ref.Subscription == "" {
		own := p.Subs.Own()
		for i, c := range p.Want.servers {
			if j := slices.IndexFunc(own, func(o subs.Config) bool { return o.ID == p.own[i] }); c.Name == ref.Server && j >= 0 {
				same = append(same, found{subID: subs.LocalID, c: own[j]})
			}
		}
		if len(same) == 0 {
			for _, c := range own {
				if c.Name == ref.Server {
					same = append(same, found{subID: subs.LocalID, c: c})
				}
			}
		}
		if len(same) == 0 {
			return found{why: fmt.Sprintf("you have no server of your own called %q", ref.Server)}
		}
		return pick(same, ref)
	}

	named := func(all []*source) (out []*source) {
		for _, s := range all {
			if s.name == ref.Subscription && !s.gone {
				out = append(out, s)
			}
		}
		return out
	}
	from := named(p.source)
	if len(from) == 0 {
		from = named(p.extra)
	}
	if len(from) == 0 {
		return found{why: fmt.Sprintf("no subscription is called %q", ref.Subscription)}
	}
	for _, s := range from {
		if s.waits {
			return found{later: true}
		}
		for _, c := range p.Subs.Servers(s.id) {
			if c.Name == ref.Server && !c.Edited() { // the person's version is on no other machine
				same = append(same, found{subID: s.id, c: c})
			}
		}
	}
	f := pick(same, ref)
	if len(same) < max(ref.Number, 1) {
		for _, s := range from {
			if p.Fetched[s.url] == nil {
				f.again = s
				break
			}
		}
	}
	return f
}

func pick(same []found, ref setupfile.Ref) found {
	switch n := ref.Number; {
	case len(same) == 0:
		return found{why: fmt.Sprintf("the subscription %q has no server called %q", ref.Subscription, ref.Server)}
	case n == 0 && len(same) > 1:
		return found{why: fmt.Sprintf("%d servers are called %q; add a number to say which one", len(same), ref.Server)}
	case n > len(same):
		return found{why: fmt.Sprintf("there is no number %d, only %s called %q", n, counted(len(same), "server"), ref.Server)}
	default:
		return same[max(n, 1)-1]
	}
}

// lost reports whether ref means a server that a rule here, or the selection, still has
// although it was gone before this plan. One that the plan itself renames or removes isn't
// lost: the file has to stop naming it. ref has to use the names the plan leaves, by which the
// same file is read the next time.
func (p *planner) lost(ref setupfile.Ref, subID, serverID, name string) bool {
	if _, here := setupfile.Describe(p.before, subID, serverID, name); here {
		return false
	}
	now, _ := setupfile.Describe(sources(p.Subs), subID, serverID, name)
	return now == ref
}

// missing deals with a server that isn't here. The subscription that should have it is
// refreshed once; after that the file can't be used. It reports whether to wait for that.
func (p *planner) missing(what string, f found) bool {
	if f.again == nil {
		p.bad("%s: %s.", what, f.why)
		return false
	}
	p.Fetch[f.again.url] = f.again.name
	return true
}

func (p *planner) planRules() {
	if p.Want.Rules == nil {
		return
	}
	have := p.State.Rules
	order := make([]string, 0, len(have)) // as it is before anything is moved
	for _, r := range have {
		order = append(order, r.Tag)
	}
	p.State.Rules = nil
	var wanted []string
	var check []store.Rule // new or changed
	for i := range p.Want.Rules {
		r := &p.Want.Rules[i]
		var was *store.Rule
		if at := slices.IndexFunc(have, func(h store.Rule) bool { return h.Tag == r.Name }); at >= 0 {
			was = &have[at]
		}
		wanted = append(wanted, r.Name)
		next, changed := p.planRule(r, was)
		if changed {
			check = append(check, next)
		}
		p.State.Rules = append(p.State.Rules, next)
	}
	p.checkRules(check)

	for _, r := range have {
		if slices.Contains(wanted, r.Tag) {
			continue
		}
		if !p.Prune {
			p.Kept = append(p.Kept, Change{Kind: "rule", Name: r.Tag, Detail: "checked after the rules in the file"})
			wanted = append(wanted, r.Tag)
			p.State.Rules = append(p.State.Rules, r)
			continue
		}
		order = slices.DeleteFunc(order, func(name string) bool { return name == r.Tag })
		p.change("remove", "rule", r.Tag, "")
	}
	for _, m := range movesTo(order, wanted) {
		p.change("change", "rule", m.name, fmt.Sprintf("moved to position %d", m.to+1))
	}
}

// checkRules asks what the daemon asks before it saves a rule. What is here already isn't
// held against the file. A rule that is off is checked too: only one that can be built is
// ever saved.
func (p *planner) checkRules(rules []store.Rule) {
	on := slices.Clone(rules)
	for i := range on {
		on[i].Disabled = false
	}
	// This first: it says which category is missing, and what may have been meant.
	reported := map[string]bool{}
	for _, problem := range rulecheck.Check(on, p.Geo) {
		reported[problem.Tag] = true
		p.bad("Rule %q: %s.", problem.Tag, strings.TrimSuffix(problem.Message, "."))
	}
	try := store.State{Outbounds: p.State.Outbounds}
	for _, r := range rules {
		if reported[r.Tag] {
			continue
		}
		if err := try.AddRule(r.Tag, r.Match, r.Target, false); err != nil {
			p.bad("Rule %q: %s.", r.Tag, plain(err))
		}
	}
	for _, r := range p.State.Rules { // one that stays as it is can lose its outbound to --prune
		if r.Target.Kind == store.TargetOutbound && !slices.ContainsFunc(rules, func(c store.Rule) bool { return c.Tag == r.Tag }) &&
			!slices.ContainsFunc(p.State.Outbounds, func(o store.Item) bool { return o.Tag == r.Target.Tag }) {
			p.bad("Rule %q: the file has no outbound %q.", r.Tag, r.Target.Tag)
		}
	}
}

// planRule plans one rule of the file, against the rule here with its name, or nil. changed
// says that what it matches, or where it goes, has to be checked.
func (p *planner) planRule(r *setupfile.Rule, was *store.Rule) (next store.Rule, changed bool) {
	next = store.Rule{Tag: r.Name, Match: r.Match, Disabled: r.Disabled, DisabledReason: r.DisabledReason}
	if was != nil {
		next.Target = was.Target
	}
	goes, sameTarget := r.Target, false
	if r.Via == nil {
		t, err := store.ParseTarget(r.Target)
		if err != nil { // Read reported it
			return next, false
		}
		sameTarget = was != nil && was.Target.String() == t.String()
		if !sameTarget {
			next.Target = t
		}
	} else {
		goes = r.Via.String() + "; " + missingText(r.IfMissing)
		f := p.find(*r.Via)
		here := f.why == "" && !f.later
		lost := false
		if was != nil && was.Target.Kind == store.TargetConfig {
			t := was.Target
			c, ok := p.Subs.Find(t.SubscriptionID, t.ConfigID, t.Name)
			sameTarget = here && ok && t.SubscriptionID == f.subID && f.is(c)
			lost = p.lost(*r.Via, t.SubscriptionID, t.ConfigID, t.Name)
		}
		switch {
		case sameTarget:
		case here:
			next.Target = store.Target{Kind: store.TargetConfig, SubscriptionID: f.subID, ConfigID: f.c.ID, Name: f.c.Name}
		case lost: // and the rule stays pinned to it
			sameTarget = true
		case f.later || p.missing(fmt.Sprintf("Rule %q", r.Name), f):
			// Any server will do to check the rest of the rule.
			next.Target = store.Target{Kind: store.TargetConfig, SubscriptionID: "later", ConfigID: "later"}
		default:
			return next, false
		}
		next.Target.BlockIfMissing = r.IfMissing != "proxy"
	}

	if was == nil {
		detail := "goes to " + goes
		if r.Disabled {
			detail += "; off"
		}
		p.change("add", "rule", r.Name, detail)
		return next, true
	}
	var what []string
	if sameJSON(was.Match, r.Match) {
		next.Match = was.Match
	} else {
		what = append(what, "matches "+matchDiff(was.Match, r.Match))
	}
	if !sameTarget {
		what = append(what, "goes to "+goes)
	} else if was.Target.BlockIfMissing != next.Target.BlockIfMissing {
		what = append(what, missingText(r.IfMissing))
	}
	changed = len(what) > 0
	switch {
	case r.Disabled && !was.Disabled:
		what = append(what, "turned off")
	case !r.Disabled && was.Disabled:
		what = append(what, "turned on")
		changed = true
	case r.Disabled && r.DisabledReason == "":
		next.DisabledReason = was.DisabledReason
	case r.Disabled && r.DisabledReason != was.DisabledReason:
		what = append(what, "a new reason for being off")
	}
	if len(what) > 0 {
		p.change("change", "rule", r.Name, strings.Join(what, "; "))
	}
	return next, changed
}

func missingText(ifMissing string) string {
	if ifMissing == "proxy" {
		return "uses the active proxy if it disappears"
	}
	return "blocked if it disappears"
}

func (p *planner) planActive(was subs.Active, damaged error) {
	if damaged != nil {
		if p.Want.Active == nil {
			p.bad("Active server: the saved one can't be read. Name one in active, or choose one with `masir server use`.")
			return
		}
		was = subs.Active{}
	}
	if p.Want.Active == nil {
		return
	}
	ref := *p.Want.Active
	f := p.find(ref)
	here := f.why == "" && !f.later
	now := ""
	if was.ConfigID != "" {
		if cur, err := p.Subs.Active(); here && err == nil && cur.SubscriptionID == f.subID {
			if c, ok := p.Subs.Find(cur.SubscriptionID, cur.ConfigID, ""); cur.ConfigID == f.c.ID || (ok && f.is(c)) {
				return
			}
		}
		have, _ := setupfile.Describe(p.before, was.SubscriptionID, was.ConfigID, was.Name)
		if !here && p.lost(ref, was.SubscriptionID, was.ConfigID, was.Name) {
			return // the server that is already active, and is gone from its list
		}
		now = have.String() + " → "
		// Not another one with its name: its subscription may be gone too, and has only an id.
		if _, still := setupfile.Describe(p.before, was.SubscriptionID, was.ConfigID, ""); !still {
			now = strconv.Quote(have.Server) + ", which is gone, → "
		}
	}
	if here {
		p.Subs.Select(f.subID, f.c)
	} else if !f.later && !p.missing("Active server", f) {
		return
	}
	p.change("change", "active server", "", now+ref.String())
}

// stillUsed warns that a server about to be removed is one the file leaves in use. An empty
// serverID means any of the subscription's.
func (p *planner) stillUsed(subID, serverID string) string {
	uses := func(sub, server string) bool { return sub == subID && (serverID == "" || server == serverID) }
	var notes []string
	if a, err := p.Subs.Active(); p.Want.Active == nil && err == nil && a.ConfigID != "" && uses(a.SubscriptionID, a.ConfigID) {
		notes = append(notes, "the active server keeps running from a copy")
	}
	if p.Want.Rules == nil {
		n := 0
		for _, r := range p.State.Rules {
			if r.Target.Kind == store.TargetConfig && uses(r.Target.SubscriptionID, r.Target.ConfigID) {
				n++
			}
		}
		if n > 0 {
			notes = append(notes, counted(n, "rule")+" pinned to it")
		}
	}
	return strings.Join(notes, ", ")
}

type ruleMove struct {
	name string
	to   int // the index the rule ends up at
}

// movesTo says how order becomes want, with as few moves as it can. want has every name in
// order. One that only want has is new: it isn't moved, and neither is what it comes before.
func movesTo(order, want []string) []ruleMove {
	// The longest run of rules that are already in the right order stays where it is.
	at := make(map[string]int, len(order))
	for i, name := range order {
		at[name] = i
	}
	best, prev := make([]int, len(want)), make([]int, len(want))
	last := -1
	isNew := func(i int) bool { _, ok := at[want[i]]; return !ok }
	for i := range want {
		best[i], prev[i] = 1, -1
		if isNew(i) {
			continue
		}
		for j := range i {
			if !isNew(j) && at[want[j]] < at[want[i]] && best[j]+1 > best[i] {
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
	for i, name := range want {
		if !stays[name] && !isNew(i) {
			moves = append(moves, ruleMove{name, i})
		}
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
	keys := maps.Clone(old)
	maps.Copy(keys, now)
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		was, wasList := texts(old[k])
		will, isList := texts(now[k])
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

func texts(v any) (out []string, list bool) {
	all, list := v.([]any)
	for _, x := range all {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out, list
}

// sameJSON reports whether two documents hold the same values, however they are written.
func sameJSON(a, b []byte) bool { return bytes.Equal(canonical(a), canonical(b)) }

func canonical(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	out, err := json.Marshal(v) // map keys come out sorted
	if err != nil {
		return raw
	}
	return out
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func intervalText(m uint32) string {
	switch {
	case m == 0:
		return "refreshed as the subInterval setting says"
	case m%(60*24) == 0:
		return fmt.Sprintf("refreshed every %dd", m/(60*24))
	case m%60 == 0:
		return fmt.Sprintf("refreshed every %dh", m/60)
	}
	return fmt.Sprintf("refreshed every %dm", m)
}

func capital(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

func counted(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

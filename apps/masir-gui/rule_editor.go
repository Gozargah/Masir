package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
)

// A rule is written by answering two questions: what it is about, and where that goes. The
// page (rule_editor_view.go) shows what was answered, and each answer is picked on a page of
// its own, over it. All of them work on rulePage.

// ruleKind is one kind of thing a rule can match, by its key in Xray's rule JSON. Every
// place that names one uses these words.
type ruleKind struct {
	key         string
	icon        *ui.SVG
	when, hint  string // its row under "Only when…"
	one, many   string // over its entries
	another     string // the row that adds one more
	path        pagePath
	refusedName string // what an error about the saved rule calls it
}

// The order is that of the page and of the sentence. "network" has no row: TCP or UDP is
// asked beside the port, as people say "UDP 27015".
var ruleKinds = []ruleKind{
	{"process", iconApp, "It comes from an app", "Spotify, Telegram, a game", "THIS APP", "ANY OF THESE APPS", "+ Another app", ruleAppPath, "Apps"},
	{"domain", iconGlobe, "It goes to a website", "A site, a service or a list", "THIS WEBSITE", "ANY OF THESE WEBSITES", "+ Another website", ruleWebsitePath, "Websites"},
	{"ip", iconLayers, "It goes to an address", "An IP, a range or a country's addresses", "THIS ADDRESS", "ANY OF THESE ADDRESSES", "+ Another address", ruleAddressPath, "Addresses"},
	{"port", iconHash, "It uses a port", "And TCP, UDP or either", "THIS PORT", "ANY OF THESE PORTS", "+ Another port", rulePortPath, "Ports"},
	{"network", iconShuffle, "", "", "", "", "", rulePortPath, "TCP or UDP"},
	{"protocol", iconLayers, "It is a kind of traffic", "HTTP, TLS, QUIC or BitTorrent", "THIS KIND OF TRAFFIC", "ANY OF THESE KINDS OF TRAFFIC", "+ Another kind", ruleTrafficPath, "Kind of traffic"},
	{"source", iconRadio, "It comes from a device", "When you share Masir on your network", "THIS DEVICE", "ANY OF THESE DEVICES", "+ Another device", ruleDevicePath, "From a device"},
	{"sourcePort", iconHash, "It comes from a port", "The port on the connecting side", "FROM THIS PORT", "FROM ANY OF THESE PORTS", "+ Another port", ruleSourcePortPath, "From a port"},
}

func ruleKindOf(key string) ruleKind {
	for _, k := range ruleKinds {
		if k.key == key {
			return k
		}
	}
	return ruleKind{key: key}
}

type rulePageState struct {
	rule     *pb.RoutingRule // as it was opened; nil for a new one
	original string          // the rule's name as it was opened; empty for a new one
	name     string          // as edited; a new rule gets one when it is saved
	target   string          // empty until the second question is answered
	pinned   string          // the server picked under Proxy, while Direct or Block is picked
	missing  pb.MissingServer
	values   map[string]string // what is matched by kind, one entry a line
	loaded   map[string]string // values as the rule was opened
	raw      map[string]json.RawMessage
	extra    map[string]json.RawMessage // conditions set in the terminal, which no page edits
	invalid  bool                       // the match isn't a JSON object
	lead     string                     // the kind the first question was answered with
	// country is a new rule's answer "a country, its websites and its addresses", by code. Both
	// in one rule would have to match, so it is saved as two.
	country string

	busy, removing bool
	removingAt     time.Time // when removing began
	err            string    // why the last save or removal failed
	nameErr        string
	naming         bool            // the name for the terminal is being edited
	opened         map[string]bool // kinds whose entries are all shown
	showExtra      bool
	restored       bool   // what was half written was put back
	split          bool   // the service can't add a country's two rules at once
	half           string // the part of a country that is saved, while the other isn't
	// Its save or its removal was answered while another page was over it. Back from
	// that page passes over a page the answer would have left.
	saved, removed bool

	pick         rulePickState
	entriesCache map[string]cachedRuleEntries
}

// rulePickState is the page over the editor on which an entry is picked.
type rulePickState struct {
	key     string   // the kind picked for
	both    bool     // the page asks for an address or a port
	held    []string // the entries as the page opened, which it lists first
	ticked  bool     // a box was ticked, so leaving takes a button
	text    string   // what the field holds
	sent    string   // what it held when Enter was pressed
	network string   // beside a port: "", "tcp" or "udp"
	// How a website's name has to match, on a page of its own.
	entry string // the one being changed; empty for a new one
	name  string // what that page's field holds
	mode  int    // one of websiteModes

	country string
	part    int // countryBoth, countrySites or countryAddresses
}

type cachedRuleEntries struct {
	raw     string
	entries []string
}

func (st *rulePageState) entriesFor(key string) []string {
	v := st.values[key]
	if ce, ok := st.entriesCache[key]; ok && ce.raw == v {
		return ce.entries
	}
	if st.entriesCache == nil {
		st.entriesCache = map[string]cachedRuleEntries{}
	}
	e := ruleEntries(key, v)
	st.entriesCache[key] = cachedRuleEntries{raw: v, entries: e}
	return e
}

func (st *rulePageState) has(key, entry string) bool {
	return slices.Contains(st.entriesFor(key), entry)
}

// add adds entries of a kind. The first kind answered leads the page.
func (st *rulePageState) add(key string, entries ...string) {
	st.values[key] = strings.Join(ruleEntries(key, strings.Join(append(slices.Clone(st.entriesFor(key)), entries...), "\n")), "\n")
	st.follow(key)
}

func (st *rulePageState) set(key string, entries []string) {
	st.values[key] = strings.Join(entries, "\n")
	st.follow(key)
}

// follow keeps lead on a kind the rule has.
func (st *rulePageState) follow(key string) {
	if key == "network" {
		key = "port"
	}
	if st.lead == "" && st.holds(key) {
		st.lead = key
	}
	if !st.holds(st.lead) {
		st.lead = ""
		for _, k := range ruleKinds {
			if k.when != "" && st.holds(k.key) {
				st.lead = k.key
				break
			}
		}
	}
	st.err = ""
}

// remove takes an entry out. TCP or UDP was asked beside the ports and goes with the last.
func (st *rulePageState) remove(key, entry string) {
	st.set(key, slices.DeleteFunc(slices.Clone(st.entriesFor(key)), func(v string) bool { return v == entry }))
	if key == "port" && st.values["port"] == "" {
		st.values["network"] = ""
		st.follow(key)
	}
}

// network is "tcp" or "udp" when the rule takes only one of them, or else empty.
func (st *rulePageState) network() string {
	entries := st.entriesFor("network")
	if slices.Contains(entries, "tcp") && slices.Contains(entries, "udp") {
		return ""
	}
	return strings.Join(entries, ",")
}

// holds reports whether the rule has a condition of this kind, as its page shows it.
func (st *rulePageState) holds(key string) bool {
	return len(st.entriesFor(key)) > 0 || key == "port" && len(st.entriesFor("network")) > 0
}

// kinds are the kinds the rule has, the one it is about first.
func (st *rulePageState) kinds() []ruleKind {
	var out []ruleKind
	for _, k := range ruleKinds {
		switch {
		case k.when == "" || !st.holds(k.key):
		case k.key == st.lead:
			out = slices.Insert(out, 0, k)
		default:
			out = append(out, k)
		}
	}
	return out
}

// unused are the kinds that can still narrow the rule down.
func (st *rulePageState) unused() []ruleKind {
	return slices.DeleteFunc(slices.Clone(ruleKinds), func(k ruleKind) bool {
		// A country's two rules are one for each of these.
		return k.when == "" || st.holds(k.key) || st.country != "" && (k.key == "domain" || k.key == "ip")
	})
}

// answered reports whether the rule matches anything yet.
func (st *rulePageState) answered() bool {
	return st.country != "" || len(st.extra) > 0 || slices.ContainsFunc(ruleKinds, func(k ruleKind) bool { return st.holds(k.key) })
}

func decodeRule(r *pb.RoutingRule) rulePageState {
	st := rulePageState{missing: pb.MissingServer_MISSING_SERVER_BLOCK, values: map[string]string{}, extra: map[string]json.RawMessage{}, opened: map[string]bool{}}
	if r == nil {
		return st
	}
	st.rule = r
	st.original, st.name, st.target = r.RuleTag, r.RuleTag, r.Target
	if r.WhenMissing != pb.MissingServer_MISSING_SERVER_UNSPECIFIED {
		st.missing = r.WhenMissing
	}
	if err := json.Unmarshal([]byte(r.RuleJson), &st.extra); err != nil || st.extra == nil {
		st.invalid = true
		st.extra = map[string]json.RawMessage{}
		return st
	}
	st.raw = maps.Clone(st.extra)
	for _, k := range ruleKinds {
		raw, ok := st.extra[k.key]
		if !ok {
			continue
		}
		var list []string
		var one string
		if json.Unmarshal(raw, &list) == nil {
			st.values[k.key] = strings.Join(list, "\n")
		} else if json.Unmarshal(raw, &one) == nil {
			st.values[k.key] = one
		} else {
			continue
		}
		delete(st.extra, k.key)
	}
	st.loaded = maps.Clone(st.values)
	st.follow("")
	return st
}

// changed reports whether saving would change the rule as it was opened.
func (st *rulePageState) changed() bool {
	was := decodeRule(st.rule)
	if st.target != was.target || st.name != was.name || st.country != "" ||
		strings.HasPrefix(st.target, "config:") && st.missing != was.missing {
		return true
	}
	return slices.ContainsFunc(ruleKinds, func(k ruleKind) bool {
		now, then := slices.Clone(st.entriesFor(k.key)), slices.Clone(was.entriesFor(k.key))
		slices.Sort(now)
		slices.Sort(then)
		return !slices.Equal(now, then)
	})
}

// savable reports whether both questions are answered and there is something to save.
func (st *rulePageState) savable() bool {
	return !st.invalid && !st.busy && st.target != "" && st.answered() && (st.original == "" || st.changed())
}

func (a *app) newRule() { a.openRuleEditor(a.takeRuleDraft(nil)) }

func (a *app) editRule(r *pb.RoutingRule) { a.openRuleEditor(a.takeRuleDraft(r)) }

func (a *app) openRuleEditor(st rulePageState) {
	a.ruleSession++
	a.rulePage = st
	a.ruleDestinationQuery = ""
	a.loadRuleApps()
	a.prepareRuleGeo()
	a.openPage(ruleEditPath)
}

// startOver drops what was put back from the last time.
func (a *app) startOver() { a.rulePage = decodeRule(a.rulePage.rule) }

func ruleEntries(key, value string) []string {
	split := func(r rune) bool { return r == '\n' || r == '\r' || (key != "process" && r == ',') }
	var out []string
	seen := map[string]bool{}
	var parts []string
	if key == "domain" {
		// A regex may contain commas, including repetition counts such as {1,3}.
		// Keep a regexp: matcher intact; batches of hostnames can still use commas.
		for _, line := range strings.Split(value, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "regexp:") {
				parts = append(parts, line)
			} else {
				parts = append(parts, strings.FieldsFunc(line, split)...)
			}
		}
	} else {
		parts = strings.FieldsFunc(value, split)
	}
	for _, v := range parts {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			out = append(out, v)
			seen[v] = true
		}
	}
	return out
}

// validateRuleCondition checks what the pages put together before it is sent. They refuse
// a wrong entry under its own field first, in their own words.
func validateRuleCondition(key, value string) error {
	for _, v := range ruleEntries(key, value) {
		switch key {
		case "port", "sourcePort":
			if problem, _ := portProblem(v); problem != "" {
				return fmt.Errorf("%s", problem)
			}
		case "ip", "source":
			if key == "ip" && strings.HasPrefix(v, "geoip:") && len(v) > 6 {
				continue
			}
			if _, err := netip.ParseAddr(v); err != nil {
				if _, err := netip.ParsePrefix(v); err != nil {
					return fmt.Errorf("%s isn't an address or a range. They look like 1.1.1.1 or 10.0.0.0/8.", v)
				}
			}
		case "network":
			if v != "tcp" && v != "udp" {
				return fmt.Errorf("Choose TCP, UDP or either.")
			}
		case "protocol":
			if !slices.ContainsFunc(trafficKinds, func(k trafficKind) bool { return k.key == v }) {
				return fmt.Errorf("%s isn't a kind of traffic Masir can tell.", v)
			}
		case "domain":
			if pattern, ok := strings.CutPrefix(v, "regexp:"); ok {
				if _, err := regexp.Compile(pattern); err != nil || pattern == "" {
					return fmt.Errorf("This pattern isn't complete. They look like ^ads[0-9]+\\.")
				}
				continue
			}
			_, bare := cutWebsitePrefix(v)
			if strings.ContainsAny(v, " \t/") || bare == "" {
				return fmt.Errorf("%s isn't a website. They look like mybank.com.", v)
			}
		}
	}
	return nil
}

func portProblem(v string) (problem string, unfinished bool) {
	lo, hi, isRange := strings.Cut(v, "-")
	if strings.Contains(hi, "-") {
		return v + " isn't a range. Write one as 1000-2000.", false
	}
	number := func(s string) (int, bool) {
		n, err := strconv.Atoi(s)
		return n, err == nil && n >= 1 && n <= 65535 && s[0] != '+'
	}
	from, ok := number(lo)
	if !ok {
		return cmp.Or(lo, v) + " isn't a port. They go from 1 to 65535.", false
	}
	if !isRange {
		return "", false
	}
	if hi == "" {
		return v + " has no end. Write a range as 1000-2000.", true
	}
	to, ok := number(hi)
	if !ok {
		return hi + " isn't a port. They go from 1 to 65535.", false
	}
	if to < from {
		// On the way to 1000-2000 it reads 1000-2, 1000-20 and 1000-200.
		return v + " ends before it starts. Put the lower port first.", len(hi) < len(lo)
	}
	return "", false
}

// matchJSON is the rule's match. Conditions nobody touched, and those no page edits, go
// back as they came.
func (st *rulePageState) matchJSON() (string, error) { return st.matchWith("", "") }

// matchWith is matchJSON with one entry more.
func (st *rulePageState) matchWith(key, entry string) (string, error) {
	if st.invalid {
		return "", fmt.Errorf("This rule has invalid match data and cannot be saved.")
	}
	m := map[string]json.RawMessage{}
	for k, v := range st.extra {
		m[k] = v
	}
	for _, k := range ruleKinds {
		value := st.values[k.key]
		if k.key == key && entry != "" {
			value = entry
		} else if original, ok := st.loaded[k.key]; ok && original == value {
			m[k.key] = st.raw[k.key]
			continue
		}
		if err := validateRuleCondition(k.key, value); err != nil {
			return "", fmt.Errorf("%s: %w", k.refusedName, err)
		}
		entries := ruleEntries(k.key, value)
		if len(entries) == 0 {
			continue
		}
		var v any = entries
		if k.key == "port" || k.key == "sourcePort" || k.key == "network" {
			v = strings.Join(entries, ",")
		}
		m[k.key], _ = json.Marshal(v)
	}
	if len(m) == 0 {
		return "", fmt.Errorf("Say what this rule is about first.")
	}
	b, err := json.Marshal(m)
	if err != nil {
		recordFailure("Encode rule", err.Error())
		return "", fmt.Errorf("This rule has invalid match data and cannot be saved.")
	}
	return string(b), nil
}

// nameProblem says why a rule can't be called name, or nothing.
func (a *app) nameProblem(name string) string {
	switch {
	case name == "":
		return "A rule needs a name."
	case strings.HasPrefix(name, "masir-"):
		return "Names that start with masir- are Masir's own."
	case name != a.rulePage.original && a.ruleByTag(name) != nil:
		return "Another rule has this name."
	}
	return ""
}

// saveRule saves what the page holds: a change to the rule, a new one, or a country's two.
func (a *app) saveRule() {
	st := &a.rulePage
	if !st.savable() {
		return
	}
	if st.country != "" {
		a.saveCountry()
		return
	}
	if st.original != "" {
		st.name = strings.TrimSpace(st.name)
		if st.nameErr = a.nameProblem(st.name); st.nameErr != "" {
			st.naming = true
			return
		}
	}
	match, err := st.matchJSON()
	if err != nil {
		st.err = err.Error()
		return
	}
	original, name := st.original, st.name
	updated := &pb.RoutingRule{RuleTag: name, RuleJson: match, Target: st.target, WhenMissing: st.whenMissing()}
	if original == "" {
		a.sendRules(a.namedRules(updated), a.finishSave)
		return
	}
	a.sendRules(func(ctx context.Context) ([]*pb.RoutingRule, error) {
		req := &pb.AlterRoutingRequest{RuleTag: original, RuleJson: &updated.RuleJson, Target: &updated.Target, WhenMissing: updated.WhenMissing}
		if name != original {
			req.NewRuleTag = &name
		}
		_, err := a.d.AlterRouting(ctx, req)
		return []*pb.RoutingRule{updated}, err
	}, a.finishSave)
}

func (st *rulePageState) whenMissing() pb.MissingServer {
	if !strings.HasPrefix(st.target, "config:") {
		return pb.MissingServer_MISSING_SERVER_UNSPECIFIED
	}
	return st.missing
}

// namedRules adds rules, in front of the others, under names made from what they match and
// where they go. Two go in together or not at all.
func (a *app) namedRules(rules ...*pb.RoutingRule) func(context.Context) ([]*pb.RoutingRule, error) {
	where, taken := a.ruleWhere(rules[0].Target), a.ruleNames()
	return func(ctx context.Context) ([]*pb.RoutingRule, error) {
		return rules, addNamedRules(ctx, a.d, where, taken, rules)
	}
}

// countryRules are the two rules a country's websites and addresses take.
func (a *app) countryRules() (sites, addresses *pb.RoutingRule, err error) {
	st := &a.rulePage
	sites = &pb.RoutingRule{Target: st.target, WhenMissing: st.whenMissing()}
	addresses = &pb.RoutingRule{Target: st.target, WhenMissing: st.whenMissing()}
	if sites.RuleJson, err = st.matchWith("domain", "geosite:"+a.countrySites(st.country)); err != nil {
		return nil, nil, err
	}
	addresses.RuleJson, err = st.matchWith("ip", "geoip:"+st.country)
	return sites, addresses, err
}

func (a *app) saveCountry() {
	sites, addresses, err := a.countryRules()
	if err != nil {
		a.rulePage.err = err.Error()
		return
	}
	a.sendRules(a.namedRules(sites, addresses), a.finishSave)
}

// saveCountryPart saves one half of a country beside a service that can't add both at once,
// and leaves the page with the other half, an ordinary rule to save.
func (a *app) saveCountryPart(key string) {
	st := &a.rulePage
	if st.busy || st.country == "" {
		return
	}
	sites, addresses, err := a.countryRules()
	if err != nil {
		st.err = err.Error()
		return
	}
	part, other, entry := sites, "ip", "geoip:"+st.country
	if key == "ip" {
		part, other, entry = addresses, "domain", "geosite:"+a.countrySites(st.country)
	}
	a.sendRules(a.namedRules(part), func(bool) {
		st.country, st.split, st.half = "", false, key
		st.values[other] = entry
		st.lead = other
	})
}

// sendRules asks the daemon for what the page holds and shows the rules it then has. done
// runs when the page is still there to be told, covered by another page or not.
func (a *app) sendRules(send func(context.Context) ([]*pb.RoutingRule, error), done func(covered bool)) {
	st := &a.rulePage
	draft, older := st.draft(), a.ruleDraft
	original, country := st.original, st.country != ""
	page, session := a.path, a.ruleSession
	st.busy, st.err, st.split = true, "", false
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		rules, err := send(ctx)
		a.postUI(func() {
			// The answer is the editor's own while the editor is in the history: on
			// screen, where the person may have come back to it from another page, or
			// under one. Once the panel has closed it is nobody's.
			mine := a.ruleSession == session
			current, covered := mine && a.path == page, mine && a.path != page
			if current || covered {
				st.busy = false
			}
			if err != nil {
				msg := ""
				if country && status.Code(err) == codes.Unimplemented {
					// The app can be newer than the service beside it.
					recordFailure("Save rule", err.Error())
					msg = olderServiceText
				} else {
					msg = reportError("Save rule", err, "check the rule and try again")
				}
				if current || covered {
					st.err, st.split = msg, msg == olderServiceText
				} else if draft != nil && (a.ruleDraft == nil || a.ruleDraft == older) {
					// What they wrote isn't saved anywhere else. A draft put aside
					// since the save is newer, and stays.
					a.ruleDraft = draft
				}
				if !current {
					a.actionError("Couldn't save the rule", msg)
				}
				return
			}
			a.showSavedRules(original, rules)
			if current || covered {
				done(covered)
			}
		})
	})
}

const olderServiceText = "The Masir service is older than the app and can't add two rules at once. Add them one at a time:"

// showSavedRules puts rules in the list before it is fetched again: in place of the one
// called original, or in front.
func (a *app) showSavedRules(original string, rules []*pb.RoutingRule) {
	if original == "" {
		for _, r := range slices.Backward(rules) {
			// A revision refresh may already have loaded the new rule while
			// the answer was waiting on the UI queue.
			if a.ruleByTag(r.RuleTag) == nil {
				a.rules.rules = append([]*pb.RoutingRule{r}, a.rules.rules...)
				a.ruleOrder.added(r.RuleTag)
			}
		}
	} else {
		updated := rules[0]
		if r := a.ruleByTag(original); r != nil {
			updated.Disabled, updated.DisabledReason = r.Disabled, r.DisabledReason
		}
		for i, r := range a.rules.rules {
			if r.RuleTag == original {
				a.rules.rules[i] = updated
				break
			}
		}
		if updated.RuleTag != original {
			a.ruleOrder.renamed(original, updated.RuleTag)
			delete(a.swipes, original)
		}
	}
	a.indexRules()
	a.prefetchAppIcons()
	a.loadSiteIcons()
}

func (a *app) finishSave(covered bool) {
	if covered {
		a.rulePage.saved = true
		return
	}
	a.goBack()
}

// deleteSelectedRule removes the rule the page shows. A failure leaves the page as it is.
func (a *app) deleteSelectedRule() {
	st := &a.rulePage
	if st.busy {
		return
	}
	tag := st.original
	page, session := a.path, a.ruleSession
	st.busy, st.err = true, ""
	a.ruleOrder.removing(tag)
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		_, err := a.d.RemoveRouting(ctx, &pb.RemoveRoutingRequest{RuleTag: tag})
		a.postUI(func() {
			a.removalAnswered(&a.ruleOrder, tag, err == nil)
			mine := a.ruleSession == session // as in sendRules
			current, covered := mine && a.path == page, mine && a.path != page
			if current || covered {
				st.busy = false
			}
			if current && err != nil {
				st.err = reportError("Delete rule", err, "couldn't remove the rule. Try again")
				return
			}
			if err != nil {
				a.actionError("Couldn't remove the rule", reportError("Delete rule", err, "try again in a moment"))
				return
			}
			a.rules.rules = slices.DeleteFunc(slices.Clone(a.rules.rules), func(r *pb.RoutingRule) bool { return r.RuleTag == tag })
			a.indexRules()
			delete(a.swipes, tag)
			if covered {
				st.removed = true
			} else if current {
				a.goBack()
			}
		})
	})
}

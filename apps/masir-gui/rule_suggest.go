package main

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"
	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The search of the rules also offers rules that could be made from what was typed. What the
// editor's pages read in a field and load for their lists is what it uses.

// maxRuleOffers keeps the offers to what is seen at a glance, under the rules found.
const maxRuleOffers = 4

// ruleOfferKind is what an offer is about, in the order of those with one name.
type ruleOfferKind int

const (
	offerApp ruleOfferKind = iota
	offerSites
	offerAddresses
	offerTyped // a website, an address or a port, as it was typed
)

// ruleOffer is a rule that could be added, all but where it goes.
type ruleOffer struct {
	kind          ruleOfferKind
	id            string
	key           string // its condition
	values        []string
	title, detail string
	ask           string // in place of detail, once picked
	more          string // the way to the editor
	pic           info
	start         ruleStart
}

// ruleFind is what the search of the rules found, and what the person did with it. It is
// worked out when something it depends on changes, never for a frame.
type ruleFind struct {
	key     ruleFindKey
	items   []ruleListItem
	offers  []ruleOffer
	guess   bool   // the offers and rules are for a word close to the one typed
	waiting bool   // the apps or lists that may have it are still loading
	title   string // of the page with nothing on it
	detail  string
	rev     uint64 // counts the results that differ
	runs    int    // counts the searches

	picked  string // the offer that is unfolded, by its ID
	sending string // where its rule is going while the daemon is asked
	err     string
	height  float32 // of what unfolds, so a row built anew is as tall at once
	session uint64  // of what is picked, for the answer to find it again

	at    string // the row the arrow keys are on
	where int    // and the destination in it: 0 for none, or one more than in offerTargets

	added   string // the rule just added, which is lit for a moment
	addedAt time.Time
}

type ruleFindKey struct {
	query                        string
	rules, pending, subs, names  uint64
	apps, sites, addresses       int
	noApps, noSites, noAddresses bool // still loading for the first time
	failed                       bool // and some that never loaded
}

func (a *app) ruleFindKey() ruleFindKey {
	apps, sites, addresses := &a.ruleApps, &a.ruleGeo, &a.ruleGeoIP
	return ruleFindKey{
		query: strings.TrimSpace(a.ruleQuery), rules: a.rulesRev, pending: a.rulePendingRev, subs: a.subsRev, names: a.apps.names(),
		apps: apps.rev, sites: sites.rev, addresses: addresses.rev,
		noApps: apps.loading && len(apps.all) == 0, noSites: sites.loading && !sites.loaded, noAddresses: addresses.loading && !addresses.loaded,
		failed: apps.err != "" && len(apps.all) == 0 || sites.err != "" && !sites.loaded || addresses.err != "" && !addresses.loaded,
	}
}

func (k ruleFindKey) waiting() bool { return k.noApps || k.noSites || k.noAddresses }

// ruleCatalogAge is how old the apps and lists may be as the rules open. What runs changes,
// but on Windows it takes seconds to ask.
const ruleCatalogAge = time.Minute

// loadRuleCatalogs has the apps and lists ready for the search, as the rules open. Those of
// the last time stay until then.
func (a *app) loadRuleCatalogs() {
	if now := nowTime(); now.Sub(a.ruleCatalogsAt) >= ruleCatalogAge {
		a.ruleCatalogsAt = now
		if !a.ruleApps.loading {
			a.loadRuleApps()
		}
		a.prepareRuleGeo()
	}
}

// ---- what was typed ----

// ruleSearch is the text of the search, read once.
type ruleSearch struct {
	word    string // what names are searched with, lowercase
	country string // the country whose code word is, lowercase
	only    string // "domain" or "ip" when one kind of list is asked for, as geoip:ir
	// An address, a website or a port typed in full.
	key    string
	values []string
	link   bool // cut out of a link
	half   bool // an address that isn't finished
	why    string
}

func (q *ruleSearch) typed() bool { return q.key != "" }

// name reports whether apps and lists may be called what was typed.
func (q *ruleSearch) name() bool { return !q.typed() && !q.half && q.why == "" }

func readRuleSearch(text string) ruleSearch {
	text = strings.TrimSpace(text)
	q := ruleSearch{word: searchedWord(text)}
	full := func(key string, t typedRule) bool {
		if t.problem != "" || t.word || len(t.values) == 0 {
			return false
		}
		q.key, q.values = key, t.values
		return true
	}

	ports := strings.ToLower(text)
	for _, noun := range []string{"ports ", "port "} {
		ports = strings.TrimPrefix(ports, noun)
	}
	if !strings.ContainsFunc(ports, func(r rune) bool { return !strings.ContainsRune("0123456789-, ", r) }) && strings.ContainsAny(ports, "0123456789") {
		q.word = strings.TrimSpace(ports)
		if t := readPorts(ports); !full("port", t) {
			q.why = t.problem
		}
		return q
	}

	lower := strings.ToLower(text)
	for prefix, key := range map[string]string{"geoip:": "ip", "geosite:": "domain"} {
		if rest, ok := strings.CutPrefix(lower, prefix); ok && !strings.ContainsAny(rest, ", ") {
			q.only = key
			return q
		}
	}
	address := readAddress(text)
	if full("ip", address) {
		return q
	}
	if q.half = address.unfinished; q.half {
		return q
	}
	host, link := websiteOf(text)
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		// A link to an address, or an address with a port.
		q.key, q.values, q.word, q.link = "ip", []string{addr.String()}, addr.String(), link
		return q
	}
	// "posthog.c" is on its way to a website, and "chrome.exe" is none.
	ending := host[strings.LastIndexByte(host, '.')+1:]
	if t := readWebsite(text); utf8.RuneCountInString(ending) > 1 && !strings.EqualFold(ending, "exe") && full("domain", t) {
		if q.link = link; len(t.values) == 1 {
			_, q.word = cutWebsitePrefix(t.values[0])
		}
		return q
	}
	if len(q.word) == 2 {
		q.country = strings.ToLower(countryName(q.word))
	}
	return q
}

// site is the website typed, when it was one.
func (q *ruleSearch) site() string {
	if q.key == "domain" && len(q.values) == 1 {
		if host, ok := strings.CutPrefix(q.values[0], "domain:"); ok {
			return host
		}
	}
	return ""
}

// reached is what a rule has to cover to take what was typed: of a website, its own name.
func (q *ruleSearch) reached() []string {
	if host := q.site(); host != "" {
		return []string{hostEntry + host}
	}
	return q.values
}

func (q *ruleSearch) covered() string {
	what := "website"
	switch {
	case q.link:
		what = "link"
	case len(q.values) > 1:
		return "Already covers these"
	case q.key == "port":
		what = "port"
		if strings.Contains(q.values[0], "-") {
			what = "range"
		}
	case q.key == "ip":
		what = "address"
		if p, ok := addressRange(q.values[0]); ok && !p.IsSingleIP() {
			what = "range"
		}
	}
	return "Already covers this " + what
}

// ---- the search ----

// ruleFinds searches for what the field holds, unless nothing has changed since the last time.
func (a *app) ruleFinds() *ruleFind {
	st := &a.ruleFind
	key := a.ruleFindKey()
	if key.query == "" {
		if st.key.query != "" {
			st.forget()
		}
		return st
	}
	// A rule on its way out or switched shows it for a time, which no count follows.
	settled := len(a.pend.ruleEnabled) == 0 && len(a.pend.ruleRemoved) == 0
	if key == st.key && settled {
		return st
	}
	same := key.query == st.key.query
	if !same {
		st.forget()
	}
	st.key = key
	st.runs++
	q := readRuleSearch(key.query)

	before, guess, title, detail, waiting := st.items, st.guess, st.title, st.detail, st.waiting
	yours := a.searchRules(&q)
	kept := st.offers
	if st.guess {
		kept = nil
	}
	st.offers = a.ruleOffers(&q, closeTo{}, kept, key)
	st.waiting = q.name() && key.waiting()
	st.guess = false
	if len(yours)+len(st.offers) == 0 && q.name() && !st.waiting {
		if words := closeWords(q.word); words.any() {
			yours = a.closeRules(words)
			st.offers = a.ruleOffers(&q, words, nil, key)
			st.guess = len(yours)+len(st.offers) > 0
		}
	}
	st.items = ruleFindItems(yours, st.offers, st.guess)
	st.title, st.detail = nothingFound(&q, key)
	if st.picked != "" && !slices.ContainsFunc(st.offers, func(o ruleOffer) bool { return o.id == st.picked }) {
		st.fold()
	}
	if !same || guess != st.guess || title != st.title || detail != st.detail || waiting != st.waiting || !slices.EqualFunc(before, st.items, sameRuleItem) {
		st.rev++
	}
	return st
}

// forget drops what was found and picked. A rule just added stays lit.
func (st *ruleFind) forget() {
	*st = ruleFind{rev: st.rev + 1, runs: st.runs, session: st.session + 1, height: st.height, added: st.added, addedAt: st.addedAt}
}

func (st *ruleFind) fold() {
	st.picked, st.sending, st.err, st.where = "", "", "", 0
	st.session++
}

func sameRuleItem(x, y ruleListItem) bool {
	switch {
	case x.heading != y.heading || x.note != y.note || (x.offer == nil) != (y.offer == nil):
		return false
	case x.offer != nil:
		return x.offer.id == y.offer.id && x.offer.detail == y.offer.detail && x.offer.more == y.offer.more
	}
	return x.rule == y.rule || proto.Equal(x.rule, y.rule)
}

// searchRules are the person's rules that fit, those that take what was typed first.
func (a *app) searchRules(q *ruleSearch) []ruleListItem {
	var covering, rest []ruleListItem
	for _, r := range a.ruleList() {
		if q.typed() && !r.Disabled && a.metaFor(r).reach.covers(q.key, q.reached()) {
			covering = append(covering, ruleListItem{rule: r, note: q.covered()})
		} else if a.ruleFound(r, q.word) || q.country != "" && a.ruleFound(r, q.country) {
			rest = append(rest, ruleListItem{rule: r})
		}
	}
	return append(covering, rest...)
}

const (
	headingYours = "YOUR RULES"
	headingAdd   = "ADD A RULE"
	headingFirst = "NO RULE YET. ADD ONE"
	headingGuess = "DID YOU MEAN"
)

// ruleFindItems puts the rules over the offers. With nothing to add it is a plain filter.
func ruleFindItems(yours []ruleListItem, offers []ruleOffer, guess bool) []ruleListItem {
	if len(offers) == 0 && !guess {
		return yours
	}
	items := make([]ruleListItem, 0, len(yours)+len(offers)+2)
	heading := func(title string) { items = append(items, ruleListItem{heading: title}) }
	switch {
	case guess:
		heading(headingGuess)
		items = append(items, yours...)
	case len(yours) > 0:
		heading(headingYours)
		items = append(items, yours...)
		heading(headingAdd)
	default:
		heading(headingFirst)
	}
	for i := range offers {
		items = append(items, ruleListItem{offer: &offers[i]})
	}
	return items
}

// nothingFound says what to type next. It never guesses a ".com": a wrong one would be a
// rule that looks right and matches nothing.
func nothingFound(q *ruleSearch, key ruleFindKey) (title, detail string) {
	shown := []rune(key.query)
	if len(shown) > 24 {
		shown = append(shown[:23], '…')
	}
	title = "Nothing called “" + string(shown) + "”"
	switch {
	case q.half:
		return "Type the whole address", "Such as 185.143.232.5, or 185.143.232.0/22 for a range."
	case q.why != "":
		return title, q.why
	case q.typed():
		return title, ""
	case key.failed:
		return title, "Some of your apps or lists couldn't be loaded. You can still type a website or an address."
	case strings.ContainsAny(key.query, `/\`):
		return title, "For a file or a folder, use the plus."
	case domainLabel.MatchString(key.query) && len(shown) < 24:
		return title, "For a website, type its whole address, such as " + strings.ToLower(key.query) + ".com."
	}
	return title, "For a website, type its whole address, such as mybank.com."
}

// ---- the offers ----

// ruleOffers are the rules to offer, the likeliest first. With words it offers what is called
// nearly that instead. Those already there, kept, stay where they are: more can join them as
// the apps and lists arrive, under the pointer of somebody about to pick one.
func (a *app) ruleOffers(q *ruleSearch, words closeTo, kept []ruleOffer, key ruleFindKey) []ruleOffer {
	var found []offerCandidate
	switch {
	case q.typed() && !words.any():
		found = a.typedCandidates(q)
	case q.name():
		found = a.namedCandidates(q, words)
	}
	limit := maxRuleOffers
	if key.noApps && q.name() {
		limit-- // an app is the likeliest meaning, and still on its way
	}
	out := make([]ruleOffer, 0, limit)
	take := func(c offerCandidate) {
		if o := a.ruleOfferOf(c); !a.hasRuleFor(o) && !slices.ContainsFunc(out, func(v ruleOffer) bool {
			return v.id == o.id || v.kind == o.kind && v.title == o.title && v.detail == o.detail
		}) {
			out = append(out, o)
		}
	}
	for _, k := range kept {
		if i := slices.IndexFunc(found, func(c offerCandidate) bool { return c.is(k) }); i >= 0 {
			take(found[i])
		}
	}
	for _, c := range found {
		if len(out) >= limit {
			break
		}
		take(c)
	}
	return out
}

// hasRuleFor reports whether a rule already takes all the offer would, or has it and is off.
func (a *app) hasRuleFor(o ruleOffer) bool {
	return slices.ContainsFunc(a.ruleList(), func(r *pb.RoutingRule) bool {
		reach := a.metaFor(r).reach
		return !r.Disabled && reach.covers(o.key, o.values) || reach.has(o.key, o.values)
	})
}

// offerCandidate is something that could be offered, before its words are put together.
type offerCandidate struct {
	kind   ruleOfferKind
	app    *ruleApp
	list   *ruleGeoOption
	key    string // of what was typed
	values []string
	name   string // those with one name stay together
	rank   int    // how well the name fits: 0 is best
}

func (c offerCandidate) is(o ruleOffer) bool {
	if c.kind != o.kind {
		return false
	}
	switch c.kind {
	case offerApp:
		return c.app.Path == o.values[0]
	case offerSites:
		return "geosite:"+c.list.code == o.values[0]
	case offerAddresses:
		return "geoip:"+c.list.code == o.values[0]
	}
	return c.key == o.key && slices.Equal(c.values, o.values)
}

// typedCandidates are what was typed in full. An address is just that. A website is also the
// one it is part of, and a list of that name.
func (a *app) typedCandidates(q *ruleSearch) []offerCandidate {
	found := []offerCandidate{{kind: offerTyped, key: q.key, values: q.values}}
	if q.key == "port" {
		// "360" is a port, and may be what a list is called.
		return append(found, slices.DeleteFunc(a.namedCandidates(q, closeTo{}), func(c offerCandidate) bool { return c.rank != rankExact })...)
	}
	host := q.site()
	if host == "" {
		return found
	}
	whole, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return found
	}
	if whole != host {
		found = append(found, offerCandidate{kind: offerTyped, key: "domain", values: []string{"domain:" + whole}})
		if slices.ContainsFunc(a.ruleList(), func(r *pb.RoutingRule) bool {
			return !r.Disabled && a.metaFor(r).reach.covers("domain", q.reached())
		}) {
			found = found[1:] // the rule is shown, and only the wider one is news
		}
	}
	name, _, _ := strings.Cut(whole, ".")
	options := a.geoOptions("domain")
	for i := range options {
		if v := &options[i]; v.code == name {
			found = append(found, offerCandidate{kind: offerSites, list: v})
		}
	}
	return found
}

// How well a name fits what was typed.
const (
	rankExact = iota
	rankCountry
	rankPrefix
	rankCountryPrefix
	rankWord
	rankInside
	rankNone
)

// rankName compares names, both lowercase. Two letters are in too many names to be looked for
// inside one.
func rankName(name, word string) int {
	switch i := strings.Index(name, word); {
	case i < 0 || word == "":
		return rankNone
	case name == word:
		return rankExact
	case i == 0:
		return rankPrefix
	case hasWordStart(name, word):
		return rankWord
	case utf8.RuneCountInString(word) > 2:
		return rankInside
	}
	return rankNone
}

func hasWordStart(name, word string) bool {
	for at := 0; ; {
		i := strings.Index(name[at:], word)
		if i < 0 {
			return false
		}
		if before, _ := utf8.DecodeLastRuneInString(name[:at+i]); at+i == 0 || !isWordRune(before) {
			return true
		}
		at += i + len(word)
	}
}

// namedCandidates are the apps and lists called what was typed, or nearly that with words.
func (a *app) namedCandidates(q *ruleSearch, words closeTo) []offerCandidate {
	var found []offerCandidate
	fits := func(names ...string) int {
		best := rankNone
		for _, name := range names {
			if words.any() {
				if words.fit(name) {
					return rankExact
				}
				continue
			}
			best = min(best, rankName(name, q.word))
		}
		return best
	}
	if q.only == "" {
		// Part of a path finds the apps in it. Any other word is looked for in names only, as
		// "app" is in every path.
		if strings.ContainsAny(q.word, `/\`) {
			for _, v := range a.ruleApps.matching(q.word) {
				found = append(found, offerCandidate{kind: offerApp, app: &v, name: v.nameLower, rank: rankInside})
			}
		} else {
			for i := range a.ruleApps.all {
				if v := &a.ruleApps.all[i]; v.Path != "" {
					if rank := fits(v.nameLower, v.fileLower); rank < rankNone {
						found = append(found, offerCandidate{kind: offerApp, app: v, name: v.nameLower, rank: rank})
					}
				}
			}
		}
	}
	for _, key := range []string{"domain", "ip"} {
		if q.only != "" && q.only != key {
			continue
		}
		kind, own := offerSites, countrySiteList(q.word)
		if key == "ip" {
			kind, own = offerAddresses, q.word
		}
		options := a.geoOptions(key)
		for i := range options {
			v := &options[i]
			rank := fits(v.titleKey, v.code)
			if q.country != "" {
				switch {
				case v.code == own && v.flag != "":
					rank = rankCountry
				case strings.HasPrefix(v.titleKey, q.country):
					rank = min(rank, rankCountryPrefix)
				}
			}
			if rank < rankNone {
				found = append(found, offerCandidate{kind: kind, list: v, name: v.titleKey, rank: rank})
			}
		}
	}
	sortCandidates(found)
	return found
}

// sortCandidates puts the likeliest first: the name that fits best, then an app that runs,
// then a list people pick often, then other apps. What has one name stays together, the app
// before the list of its websites and that before its addresses.
func sortCandidates(found []offerCandidate) {
	best := make(map[string]int, len(found))
	for _, c := range found {
		score := c.rank * 4
		switch {
		case c.app != nil && c.app.Running:
		case c.list != nil && c.list.popular:
			score++
		case c.app != nil:
			score += 2
		default:
			score += 3
		}
		if s, ok := best[c.name]; !ok || score < s {
			best[c.name] = score
		}
	}
	popular := func(c offerCandidate) int { return b2i(c.list != nil && c.list.popular) }
	slices.SortStableFunc(found, func(x, y offerCandidate) int {
		return cmp.Or(best[x.name]-best[y.name], strings.Compare(x.name, y.name), int(x.kind-y.kind), popular(y)-popular(x))
	})
}

// ruleOfferOf puts an offer in words, those of the editor where it has them.
func (a *app) ruleOfferOf(c offerCandidate) ruleOffer {
	o := ruleOffer{kind: c.kind, more: "A server, or more conditions"}
	switch c.kind {
	case offerApp:
		o.key, o.values = "process", []string{c.app.Path}
		o.title, o.detail, o.ask = c.app.Name, "App", "Send this app's traffic to"
		if c.app.Running {
			o.detail = "App, running"
		}
		o.pic = info{icon: iconApp, appPath: c.app.Icon}
		o.start = ruleStart{startApp, c.app.Path}
	case offerSites, offerAddresses:
		o.key, o.detail, o.ask = "domain", "Website list", "Send these websites' traffic to"
		o.start.kind = startList
		if c.kind == offerAddresses {
			o.key, o.detail, o.ask = "ip", "Address list", "Send these addresses' traffic to"
			o.start.kind = startAddress
		}
		it := a.geoItem(o.key, *c.list)
		o.title, o.pic, o.values, o.start.value = it.title, it.pic, []string{it.value}, it.value
		// The editor makes the two rules of a whole country, for somebody who has neither.
		if code := listedCountry(o.key, c.list.code); code != "" && a.countrySites(code) != "" && !a.hasCountryRule(code) {
			o.start = ruleStart{startCountry, code}
			o.more = "Websites and addresses, a server, or more"
		}
	case offerTyped:
		a.typedOffer(&o, c)
	}
	o.id = fmt.Sprint(int(o.kind), " ", strings.Join(o.values, " "))
	return o
}

func (a *app) typedOffer(o *ruleOffer, c offerCandidate) {
	e := ruleEntryOf(c.key, c.values[0])
	o.key, o.values, o.title, o.detail, o.pic = c.key, c.values, e.title, e.detail, e.pic
	many := len(c.values) > 1
	if many {
		o.title, o.detail = fmt.Sprintf("%s and %d more", e.title, len(c.values)-1), "All of these"
	}
	o.start.value = strings.Join(c.values, ", ")
	switch c.key {
	case "port":
		o.title, o.detail, o.ask = upperFirst(portWords("", c.values)), "On any address", "Send this port's traffic to"
		if many || strings.Contains(c.values[0], "-") {
			o.ask = "Send these ports' traffic to"
		}
		o.start.kind = startPort
	case "ip":
		o.ask, o.start.kind = "Send this address's traffic to", startAddress
		if p, ok := addressRange(c.values[0]); ok && !many && !p.IsSingleIP() {
			o.ask, o.detail = "Send this range's traffic to", "Address range"
			if host := p.Addr().BitLen() - p.Bits(); host <= 32 {
				o.detail += ", " + grouped(uint64(1)<<host) + " addresses"
			}
		}
		if many {
			o.ask = "Send these addresses' traffic to"
		}
	case "domain":
		o.ask, o.start.kind = "Send this website's traffic to", startWebsite
		switch {
		case many:
			o.ask, o.detail = "Send these websites' traffic to", "All of these, with their subdomains"
		case strings.HasPrefix(c.values[0], "domain:"):
			o.detail = "Website, with all its subdomains"
		}
	}
}

// listedCountry is the country a list is all the websites or all the addresses of.
func listedCountry(key, code string) string {
	if key == "domain" && code != "cn" {
		var ok bool
		if code, ok = strings.CutPrefix(code, "category-"); !ok {
			return ""
		}
	}
	if len(code) != 2 || countryName(code) == "" {
		return ""
	}
	return code
}

// hasCountryRule reports whether a rule has the country's websites or its addresses.
func (a *app) hasCountryRule(code string) bool {
	return slices.ContainsFunc(a.ruleList(), func(r *pb.RoutingRule) bool {
		reach := a.metaFor(r).reach
		return reach.has("ip", []string{"geoip:" + code}) || reach.has("domain", []string{"geosite:" + a.countrySites(code)})
	})
}

// grouped writes a number as 1,024.
func grouped(n uint64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// ---- misspellings ----

// closeTo finds names that are one letter away from what was typed.
type closeTo struct{ words [][]rune }

// shortestClose is how long a word has to be: a letter more or less makes another word of a
// short one.
const shortestClose = 5

func closeWords(text string) closeTo {
	var out closeTo
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return !isWordRune(r) }) {
		out.words = append(out.words, []rune(word))
	}
	if !slices.ContainsFunc(out.words, func(w []rune) bool { return len(w) >= shortestClose }) {
		return closeTo{}
	}
	return out
}

func (c closeTo) any() bool { return len(c.words) > 0 }

// fit reports whether name, in lowercase, has all the words, one of them misspelled.
func (c closeTo) fit(name string) bool {
	wrong := 0
	for _, word := range c.words {
		spelled, near := false, false
		for other := range strings.FieldsFuncSeq(name, func(r rune) bool { return !isWordRune(r) }) {
			if spelled = other == string(word); spelled {
				break
			}
			if d := len(other) - len(string(word)); len(word) >= shortestClose && d >= -utf8.UTFMax && d <= utf8.UTFMax {
				near = near || oneLetterOff(word, []rune(other))
			}
		}
		switch {
		case spelled:
		case near:
			wrong++
		default:
			return false
		}
	}
	return wrong == 1
}

// oneLetterOff reports whether one letter wrong, missing, extra, or swapped with the next
// makes y of x.
func oneLetterOff(x, y []rune) bool {
	if len(x) > len(y) {
		x, y = y, x
	}
	if len(y)-len(x) > 1 {
		return false
	}
	i := 0
	for i < len(x) && x[i] == y[i] {
		i++
	}
	if len(x) < len(y) {
		return slices.Equal(x[i:], y[i+1:])
	}
	if i == len(x) {
		return false // the same word
	}
	return slices.Equal(x[i+1:], y[i+1:]) ||
		i+1 < len(x) && x[i] == y[i+1] && x[i+1] == y[i] && slices.Equal(x[i+2:], y[i+2:])
}

// closeRules are the person's rules with a name that is nearly what was typed.
func (a *app) closeRules(words closeTo) []ruleListItem {
	var out []ruleListItem
	for _, r := range a.ruleList() {
		for name := range strings.SplitSeq(a.metaFor(r).words.names, "\n") {
			if words.fit(name) {
				out = append(out, ruleListItem{rule: r})
				break
			}
		}
	}
	return out
}

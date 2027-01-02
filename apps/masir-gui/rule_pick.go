package main

import (
	"cmp"
	"slices"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/geolists"
)

// Picking: each answer of the editor has a page of its own. A click on a row picks it and
// goes back; the boxes pick several. What was picked is in the rule at once, so Back from
// one of these pages loses nothing.

const (
	countryBoth = iota
	countrySites
	countryAddresses
)

// networkChoices are the values of TCP or UDP beside a port: either, or one of them.
var networkChoices = []string{"", "tcp", "udp"}

// openRulePage opens a page over the editor.
func (a *app) openRulePage(path pagePath) {
	if !a.rulePage.busy {
		a.openPage(path)
	}
}

// openRulePick opens the page on which entries of a kind are picked. Ports and devices are
// written in one field, which starts with those the rule has.
func (a *app) openRulePick(key string) { a.openRulePickFor(key, false) }

// openRulePickFor is openRulePick for a page that can ask for an address or a port.
func (a *app) openRulePickFor(key string, both bool) {
	st := &a.rulePage
	if st.busy {
		return
	}
	pick := rulePickState{key: key, both: both, held: slices.Clone(st.entriesFor(key)), network: st.network()}
	if st.pick.key == key {
		pick.text = st.pick.text // typed before the panel closed on that page
	}
	if pick.text == "" && (key == "port" || key == "sourcePort" || key == "source") {
		pick.text = strings.Join(pick.held, ", ")
	}
	st.pick = pick
	a.openPage(ruleKindOf(key).path)
}

// openWebsiteMatch opens the page that asks how a name has to match: of entry, or of a new
// one that starts with what was typed.
func (a *app) openWebsiteMatch(entry string) {
	st := &a.rulePage
	if st.busy {
		return
	}
	st.pick.entry, st.pick.mode = entry, modePart
	if entry != "" {
		prefix, bare := cutWebsitePrefix(entry)
		st.pick = rulePickState{key: "domain", entry: entry, name: bare, mode: websiteModeOf(prefix)}
	} else {
		_, st.pick.name = cutWebsitePrefix(strings.TrimSpace(st.pick.text))
	}
	a.openPage(ruleMatchPath)
}

// useWebsiteMatch puts that page's answer in the rule, in place of the entry it was about.
func (a *app) useWebsiteMatch() {
	st := &a.rulePage
	value, problem, _ := readMatch(st.pick.mode, st.pick.name)
	st.pick.sent = st.pick.name
	if value == "" || problem != "" || st.busy {
		return
	}
	entries := slices.Clone(st.entriesFor("domain"))
	if i := slices.Index(entries, st.pick.entry); i >= 0 {
		entries[i] = value
		st.set("domain", ruleEntries("domain", strings.Join(entries, "\n")))
	} else {
		st.add("domain", value)
	}
	a.backToRule()
}

// backToRule returns to the editor from whatever was opened over it.
func (a *app) backToRule() {
	for a.router.Path() != string(ruleEditPath) && a.router.CanGoBack() {
		a.router.Back()
	}
	a.syncPage()
	a.requestHeight()
}

// pickEntry is a click on a row: it takes the entry and goes back, or takes one that is
// ticked off.
func (a *app) pickEntry(key, v string) {
	st := &a.rulePage
	if st.busy || key == "process" && !a.ruleApps.checkSelectionPaths(v) {
		return
	}
	if st.has(key, v) {
		a.tickEntry(key, v, false)
		return
	}
	st.add(key, v)
	a.backToRule()
}

func (a *app) tickEntry(key, v string, on bool) {
	st := &a.rulePage
	if st.busy || key == "process" && !a.ruleApps.checkSelectionPaths(v) {
		return
	}
	if on {
		st.add(key, v)
	} else {
		st.remove(key, v)
	}
	st.pick.ticked = true
}

// useTyped puts what the field holds in the rule and goes back. Ports and devices are all in
// the field, so they take the place of those the rule had.
func (a *app) useTyped() {
	st := &a.rulePage
	pick := &st.pick
	pick.sent = pick.text
	t := readTyped(pick.key, pick.text)
	if !a.typedUsable(t) || st.busy {
		return
	}
	switch pick.key {
	case "port":
		if network := pick.network; network != st.network() {
			st.values["network"] = network
		}
		st.set("port", t.values)
	case "sourcePort", "source":
		st.set(pick.key, t.values)
	default:
		st.add(pick.key, t.values...)
	}
	a.backToRule()
}

// typedUsable reports whether a field holds something for the rule. A port may be any, when
// TCP or UDP is picked beside it.
func (a *app) typedUsable(t typedRule) bool {
	pick := &a.rulePage.pick
	return t.problem == "" && (len(t.values) > 0 || pick.key == "port" && strings.TrimSpace(pick.text) == "" && pick.network != "")
}

// typedProblem is why the field is refused. Something half typed is refused only once it is
// sent.
func (a *app) typedProblem() string {
	pick := &a.rulePage.pick
	t := readTyped(pick.key, pick.text)
	if t.unfinished && pick.sent != pick.text {
		return ""
	}
	return t.problem
}

// submitTyped is Enter in the field of a list: it takes what was typed, or for a word that
// only searches the first row it found.
func (a *app) submitTyped(first func() (string, bool)) {
	pick := &a.rulePage.pick
	if t := readTyped(pick.key, pick.text); t.word {
		if v, ok := first(); ok {
			if !a.rulePage.has(pick.key, v) {
				a.pickEntry(pick.key, v)
			} else {
				a.backToRule()
			}
			return
		}
	}
	a.useTyped()
}

// ---- lists of websites and addresses ----

// popularWebsites lead the lists that people pick most.
var popularWebsites = []string{"category-ads-all", "youtube", "google", "category-ir"}

// geoOptions are the lists to choose from: all in the installed data, or until it is read,
// or when it can't be, those Masir knows of.
func (a *app) geoOptions(key string) []ruleGeoOption {
	st := a.geoState(key)
	if st.loaded {
		return st.all
	}
	if st.short == nil {
		for _, code := range popularCodes(key) {
			st.short = append(st.short, geoCatalogOption(key, code, 0))
		}
	}
	return st.short
}

func popularCodes(key string) []string {
	lists, prefix := slices.Concat(geolists.ServiceSites, geolists.CountrySites), "geosite:"
	codes := slices.Clone(popularWebsites)
	if key == "ip" {
		lists, prefix, codes = slices.Concat(geolists.ServiceAddresses, geolists.CountryAddresses), "geoip:", nil
	}
	for _, l := range lists {
		if code := strings.TrimPrefix(l.Value, prefix); !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	return codes
}

// popularOptions are the lists shown before anything is typed, without those the rule has.
func (a *app) popularOptions(key string) []ruleGeoOption {
	st := a.geoState(key)
	byCode := make(map[string]ruleGeoOption)
	for _, v := range a.geoOptions(key) {
		byCode[v.code] = v
	}
	var out []ruleGeoOption
	for _, code := range popularCodes(key) {
		v, ok := byCode[code]
		if ok && (!st.loaded || st.known[code]) {
			out = append(out, v)
		}
	}
	return out
}

// findLists are the lists a field's text finds, the closest and then the popular ones first, and the word they have in
// common. A website finds the lists its own name is about: mybank.com, those of banks.
func (a *app) findLists(key, text string) ([]ruleGeoOption, string) {
	catalog := geoCatalog(key)
	q := strings.ToLower(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(text)), catalog.prefix))
	t := readTyped(key, text)
	if key == "ip" && !t.word && !strings.HasPrefix(text, catalog.prefix) {
		return nil, ""
	}
	options := a.geoOptions(key)
	if key == "domain" && !t.word && !strings.HasPrefix(text, catalog.prefix) {
		if len(t.values) != 1 {
			return nil, ""
		}
		q = siteWord(options, t.values[0])
	}
	if q == "" {
		return nil, ""
	}
	var out []ruleGeoOption
	for _, v := range options {
		if strings.Contains(v.search, q) {
			out = append(out, v)
		}
	}
	rank := func(v ruleGeoOption) int {
		switch {
		case v.code == q || v.titleKey == q:
			return 0
		case strings.HasPrefix(v.code, q) || strings.HasPrefix(v.titleKey, q):
			return 1
		}
		return 2
	}
	popular := popularCodes(key)
	slices.SortStableFunc(out, func(a, b ruleGeoOption) int {
		return cmp.Or(rank(a)-rank(b), b2i(slices.Contains(popular, b.code))-b2i(slices.Contains(popular, a.code)))
	})
	return out, q
}

// siteWord is the word of a website's name that lists have in theirs: all of it, as
// "netflix", or the longest word of a list in it, as "bank" in "mybank".
func siteWord(options []ruleGeoOption, entry string) string {
	_, host := cutWebsitePrefix(entry)
	name := cmp.Or(iconSite(entry), host)
	name, _, _ = strings.Cut(name, ".")
	const shortest = 4 // "ai" and "tv" are in too many names
	word := ""
	for _, v := range options {
		if len(name) >= 3 && strings.Contains(v.code, name) {
			return name
		}
		for part := range strings.SplitSeq(v.code, "-") {
			if len(part) >= shortest && len(part) > len(word) && part != "category" && strings.Contains(name, part) {
				word = part
			}
		}
	}
	return word
}

// countryOptions are the countries whose addresses are known, the ones people pick most
// first.
func (a *app) countryOptions(query string) (popular, all []ruleGeoOption) {
	q := strings.ToLower(strings.TrimSpace(query))
	options := a.geoOptions("ip")
	byCode := map[string]ruleGeoOption{}
	for _, v := range options {
		if len(v.code) != 2 || v.flag == "" {
			continue
		}
		byCode[v.code] = v
		if q == "" || strings.Contains(v.titleKey, q) || v.code == q {
			all = append(all, v)
		}
	}
	if q != "" {
		return nil, all
	}
	for _, l := range geolists.CountryAddresses[:8] {
		if v, ok := byCode[strings.TrimPrefix(l.Value, "geoip:")]; ok {
			popular = append(popular, v)
		}
	}
	return popular, all
}

// openCountry asks which part of a country the rule is about: both, if it can be.
func (a *app) openCountry(code string) {
	st := &a.rulePage
	if st.busy {
		return
	}
	st.pick.country, st.pick.part = code, a.countryParts(code)[0]
	a.openPage(ruleCountryPartPath)
}

// countryParts are the answers that page has. Both are two rules, which an existing one
// can't become, and few countries have a list of websites.
func (a *app) countryParts(code string) []int {
	switch {
	case a.countrySites(code) == "":
		return []int{countryAddresses}
	case a.rulePage.original != "":
		return []int{countrySites, countryAddresses}
	}
	return []int{countryBoth, countrySites, countryAddresses}
}

func (a *app) useCountry() {
	st := &a.rulePage
	code := st.pick.country
	if st.busy || code == "" {
		return
	}
	a.answerCountry(code, st.pick.part)
	a.backToRule()
}

func (a *app) answerCountry(code string, part int) {
	st := &a.rulePage
	switch part {
	case countryBoth:
		st.country, st.err = code, ""
	case countrySites:
		st.add("domain", "geosite:"+a.countrySites(code))
	case countryAddresses:
		st.add("ip", "geoip:"+code)
	}
}

// ---- opened with a start ----

// ruleStart answers the first question of a new rule before its page opens, for the parts of
// the app that already know what it is about.
type ruleStart struct {
	kind  ruleStartKind
	value string
}

type ruleStartKind int

const (
	startApp     ruleStartKind = iota // a path, or a program's name
	startWebsite                      // a domain or a link, taken with its subdomains
	startList                         // a list of websites: "youtube" or "geosite:youtube"
	startCountry                      // a two-letter code: its websites and addresses
	startAddress                      // an IP, a range, or "geoip:telegram"
	startPort                         // "443", "1000-2000", or "udp 27015"
)

// newRuleAbout opens the page of a new rule with the first question answered, so only where
// it goes is left. A value that can't be read opens the page empty. A rule left half written
// waits for the next time.
func (a *app) newRuleAbout(start ruleStart) {
	st := decodeRule(nil)
	a.openRuleEditor(st)
	a.startRule(start)
	a.refreshUI()
}

func (a *app) startRule(start ruleStart) {
	st := &a.rulePage
	v := strings.TrimSpace(start.value)
	read := func(key, text string) {
		if t := readTyped(key, text); t.problem == "" && len(t.values) > 0 {
			st.add(key, t.values...)
		}
	}
	switch start.kind {
	case startApp:
		read("process", v)
	case startWebsite:
		read("domain", v)
	case startList:
		if code := strings.TrimPrefix(v, "geosite:"); code != "" {
			st.add("domain", "geosite:"+code)
		}
	case startCountry:
		if code := strings.ToLower(v); countryName(code) != "" {
			a.answerCountry(code, a.countryParts(code)[0])
		}
	case startAddress:
		read("ip", v)
	case startPort:
		for _, network := range []string{"tcp", "udp"} {
			if rest, ok := strings.CutPrefix(strings.ToLower(v), network); ok {
				st.values["network"], v = network, strings.TrimSpace(rest)
				st.follow("network")
			}
		}
		read("port", v)
	}
}

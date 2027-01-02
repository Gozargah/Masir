package main

import (
	"cmp"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/Gozargah/Masir/libs/masir-core/geolists"
	"github.com/Gozargah/Masir/libs/masir-core/rulename"
)

// What a rule matches, in words: an entry's row, the sentence above Save, and what a person
// typed or pasted into a field.

// ruleEntry is how the editor shows one thing a rule matches.
type ruleEntry struct {
	title, detail string
	pic           info
}

// websiteMode is one way a name can match, by its prefix in Xray's rules.
type websiteMode struct{ prefix, title, detail, short string }

const (
	modeSubdomains = iota
	modeExact
	modePart
	modePattern
)

var websiteModes = []websiteMode{
	{"domain:", "With its subdomains", "mybank.com, and www.mybank.com", "With its subdomains"},
	{"full:", "Only this exact name", "mybank.com, but not www.mybank.com", "Only this exact name"},
	{"keyword:", "Any name with this in it", "bank matches mybank.com and bank.org", "Any name with this in it"},
	{"regexp:", "A pattern", "A regular expression, such as ^ads[0-9]+\\.", "Names that fit this pattern"},
}

var websitePrefixes = []string{"domain:", "full:", "keyword:", "regexp:", "geosite:", "dotless:", "ext:", "ext-domain:", "ext-site:"}

// cutWebsitePrefix takes the prefix that says how an entry matches off it. Without one, Xray
// looks for the text anywhere in a name.
func cutWebsitePrefix(v string) (prefix, rest string) {
	for _, p := range websitePrefixes {
		if rest, ok := strings.CutPrefix(v, p); ok {
			return p, rest
		}
	}
	return "", v
}

type trafficKind struct{ key, detail string }

var trafficKinds = []trafficKind{
	{"http", "Plain web traffic"},
	{"tls", "HTTPS and most encrypted traffic"},
	{"quic", "HTTP/3, as browsers and video use"},
	{"bittorrent", "File sharing"},
}

// ruleEntryOf describes an entry of a kind.
func ruleEntryOf(key, v string) ruleEntry {
	switch key {
	case "process":
		e := ruleEntry{title: v, pic: info{icon: iconApp}}
		if strings.ContainsAny(v, `/\`) && !strings.HasPrefix(v, "self/") {
			e.title, e.pic.appPath = fallbackName(v), v
			if !strings.HasSuffix(v, ".app/") {
				e.detail = v
			}
			if strings.HasSuffix(v, "/") && e.detail != "" {
				e.pic.icon = iconFolder
			}
			return e
		}
		e.title = strings.TrimSuffix(strings.TrimPrefix(v, "self/"), "/")
		e.detail = "Any program with this name"
		return e
	case "domain":
		prefix, bare := cutWebsitePrefix(v)
		e := ruleEntry{title: bare, pic: info{icon: iconGlobe, letter: domainLetter(v), site: iconSite(v)}}
		switch prefix {
		case "geosite:":
			code, attrs, _ := strings.Cut(bare, "@")
			title, flag := geoWebsiteTitle(code)
			e.title, e.detail = title, "A list, kept up to date"
			e.pic.flag = flag
			if attrs != "" {
				e.detail = "Part of a list: " + attrs
			}
		case "", "keyword:":
			e.detail = websiteModes[modePart].short
		case "domain:":
			e.detail = websiteModes[modeSubdomains].short
		case "full:":
			e.detail = websiteModes[modeExact].short
		case "regexp:":
			e.detail = websiteModes[modePattern].short
		case "dotless:":
			e.detail = "Names without a dot, with this in them"
		default:
			e.detail = "A list from a file"
		}
		return e
	case "ip":
		code, ok := strings.CutPrefix(v, "geoip:")
		if !ok {
			return ruleEntry{title: v, detail: addressDetail(v), pic: info{icon: iconLayers}}
		}
		e := ruleEntry{title: geoIPTitle(code), detail: "A list, kept up to date", pic: info{icon: iconLayers}}
		if name := countryName(code); name != "" && !strings.HasPrefix(code, "!") {
			e.title, e.detail, e.pic.flag = name, "Servers located there", flagFor(code)
		}
		return e
	case "port":
		if v == "" {
			return ruleEntry{title: "Any port", pic: info{icon: iconHash}}
		}
		return ruleEntry{title: "Port " + v, pic: info{icon: iconHash}}
	case "protocol":
		for _, k := range trafficKinds {
			if k.key == v {
				return ruleEntry{title: rulename.Word("protocol", v), detail: k.detail, pic: info{icon: iconLayers}}
			}
		}
	case "source":
		e := ruleEntry{title: v, detail: "A device on your network", pic: info{icon: iconRadio}}
		if strings.Contains(v, "/") {
			e.detail = "Devices on your network"
		}
		return e
	case "sourcePort":
		return ruleEntry{title: "Port " + v, detail: "On the connecting side", pic: info{icon: iconHash}}
	}
	return ruleEntry{title: v, pic: info{icon: ruleKindOf(key).icon}}
}

func addressDetail(v string) string {
	if p, err := netip.ParsePrefix(v); err == nil && !p.IsSingleIP() {
		return "A range of addresses"
	}
	return "One address"
}

func geoIPTitle(code string) string {
	if title, _, _, ok := humanizeGeoIP("geoip:" + code); ok {
		return title
	}
	return rulename.Topic(code)
}

// countrySiteList is the list of a country's websites: the geo data has one for a few.
func countrySiteList(code string) string {
	if code == "cn" {
		return "cn"
	}
	return "category-" + code
}

// countrySites is the list of a country's websites in the installed data, or empty. Until the
// data is read, the short list that Masir knows decides.
func (a *app) countrySites(code string) string {
	list := countrySiteList(code)
	if a.ruleGeo.loaded {
		if a.ruleGeo.known[list] {
			return list
		}
		return ""
	}
	if slices.ContainsFunc(geolists.CountrySites, func(l geolists.List) bool { return l.Value == "geosite:"+list }) {
		return list
	}
	return ""
}

// ---- the sentence ----

// ruleSentence reads the rule back: what goes where, and its place among the others. It is
// empty until both questions are answered.
func (a *app) ruleSentence() string {
	st := &a.rulePage
	if st.target == "" || st.invalid || !st.answered() {
		return ""
	}
	who, many := a.ruleSubjectWords()
	what := a.ruleVerb(many)
	if only := a.ruleNarrowed(); only != "" {
		what += ", but only " + only
	}
	return who + " " + what + ". " + a.rulePlace()
}

// shown is an entry's name in a sentence.
func (a *app) shown(key, v string) string {
	e := ruleEntryOf(key, v)
	if key == "domain" {
		switch prefix, bare := cutWebsitePrefix(v); prefix {
		case "", "keyword:", "dotless:":
			return "names with “" + bare + "” in them"
		case "regexp:":
			return "names that fit " + bare
		}
	}
	switch {
	case key == "process":
		return a.ruleTitle(info{appPath: e.pic.appPath, title: e.title})
	case key == "ip" && e.pic.flag != "":
		return "addresses in " + e.title
	}
	return e.title
}

// listed names entries: one, two, or the first and how many more.
func (a *app) listed(key string, entries []string) string {
	switch len(entries) {
	case 0:
		return ""
	case 1:
		return ltr(a.shown(key, entries[0]))
	case 2:
		return ltr(a.shown(key, entries[0])) + " and " + ltr(a.shown(key, entries[1]))
	}
	return fmt.Sprintf("%s and %d more", ltr(a.shown(key, entries[0])), len(entries)-1)
}

// pluralNames end the names of lists that read as many, as "Iran Websites".
var pluralNames = []string{"Websites", "Trackers", "Ads", "Banks", "Servers", "Relays", "IPs", "Names", "Games", "Forums"}

func (a *app) ruleSubjectWords() (who string, many bool) {
	st := &a.rulePage
	if st.country != "" {
		return countryName(st.country) + "'s websites and addresses", true
	}
	entries := st.entriesFor(st.lead)
	many = len(entries) > 1
	switch st.lead {
	case "":
		return "What the terminal set", false
	case "domain", "process", "ip":
		who = a.listed(st.lead, entries)
	case "port":
		who = upperFirst(portWords(st.network(), entries))
		many = many || len(entries) == 0
		if len(entries) == 0 {
			return who, false
		}
	case "protocol":
		who = a.listed("protocol", entries)
	case "source", "sourcePort":
		return "Everything " + a.ruleClause(st.lead), false
	}
	// "addresses in Iran" and "names with …" are said of many, and start the sentence.
	words := strings.Fields(strings.TrimPrefix(who, ltr("")))
	switch {
	case words[0] == "addresses" || words[0] == "names":
		who, many = upperFirst(strings.Join(words, " ")), true
	case !many && strings.HasPrefix(entries[0], "geo"):
		many = slices.Contains(pluralNames, words[len(words)-1])
	}
	return who, many
}

func upperFirst(s string) string {
	for i, r := range s {
		return string(unicode.ToUpper(r)) + s[i+len(string(r)):]
	}
	return s
}

// portWords are ports as people say them: "UDP port 27015", "ports 80 and 443".
func portWords(network string, entries []string) string {
	over := strings.ToUpper(network)
	if len(entries) == 0 {
		return cmp.Or(over, "TCP and UDP") + " traffic"
	}
	ports := entries[0]
	switch {
	case len(entries) == 2:
		ports += " and " + entries[1]
	case len(entries) > 2:
		ports += fmt.Sprintf(" and %d more", len(entries)-1)
	}
	noun := "port "
	if len(entries) > 1 || strings.Contains(entries[0], "-") {
		noun = "ports "
	}
	if over != "" {
		over += " "
	}
	return over + noun + ports
}

func (a *app) ruleVerb(many bool) string {
	st := &a.rulePage
	say := func(one, several string) string {
		if many {
			return several
		}
		return one
	}
	switch st.target {
	case "direct":
		if st.original != "" {
			return say("skips the proxy", "skip the proxy")
		}
		return say("skips the proxy and uses your normal connection", "skip the proxy and use your normal connection")
	case "block":
		return say("is blocked", "are blocked")
	case "proxy":
		return say("goes", "go") + " through the proxy"
	}
	if tag, ok := strings.CutPrefix(st.target, "outbound:"); ok {
		return say("goes", "go") + " through the outbound " + ltr(tag)
	}
	_, name := a.pinnedServer(strings.TrimPrefix(st.target, "config:"))
	return say("goes", "go") + " through " + ltr(name)
}

// ruleNarrowed is what has to be true besides the subject.
func (a *app) ruleNarrowed() string {
	st := &a.rulePage
	var clauses []string
	for _, k := range st.kinds() {
		if k.key != st.lead || st.country != "" {
			clauses = append(clauses, a.ruleClause(k.key))
		}
	}
	if n := len(st.extra); n > 0 && (st.lead != "" || st.country != "") {
		clauses = append(clauses, "when "+advancedCount(n)+" also "+map[bool]string{true: "matches", false: "match"}[n == 1])
	}
	if len(clauses) > 2 {
		return strings.Join(clauses, ", ")
	}
	return strings.Join(clauses, " ")
}

func (a *app) ruleClause(key string) string {
	entries := a.rulePage.entriesFor(key)
	switch key {
	case "process":
		return "from " + a.listed(key, entries)
	case "domain":
		return "to " + a.listed(key, entries)
	case "ip":
		return "to " + a.listed(key, entries)
	case "port":
		if len(entries) == 0 {
			return "over " + cmp.Or(strings.ToUpper(a.rulePage.network()), "TCP or UDP")
		}
		return "on " + portWords(a.rulePage.network(), entries)
	case "protocol":
		return "as " + a.listed(key, entries)
	case "source":
		return "from the device " + a.listed(key, entries)
	case "sourcePort":
		return "from " + portWords("", entries)
	}
	return ""
}

// rulePlace is where the rule stands among the others. The first that matches wins.
func (a *app) rulePlace() string {
	st := &a.rulePage
	rules := a.ruleList()
	if st.original != "" {
		for i, r := range rules {
			if r.RuleTag == st.original {
				place := fmt.Sprintf("Rule %d of %d", i+1, len(rules))
				if r.Disabled {
					place += ", off"
				}
				return place + "."
			}
		}
		return ""
	}
	others := ""
	switch len(rules) {
	case 0:
	case 1:
		others = ", before your other rule"
	default:
		others = fmt.Sprintf(", before your %d other rules", len(rules))
	}
	if st.country != "" {
		return "Makes two rules, checked first" + others + "."
	}
	if others == "" {
		return "It will be your only rule."
	}
	return "Checked first" + others + "."
}

func advancedCount(n int) string {
	if n == 1 {
		return "1 advanced condition"
	}
	return fmt.Sprintf("%d advanced conditions", n)
}

// ---- what a person typed ----

// typedRule is what a field holds, read as entries for the rule.
type typedRule struct {
	values     []string
	problem    string // why it is refused
	unfinished bool   // it may only be half typed, so it is said once Enter is pressed
	word       bool   // a single word, more likely a search
}

var domainLabel = regexp.MustCompile(`^[\p{L}\p{N}_]([\p{L}\p{N}_-]*[\p{L}\p{N}_])?$`)

// readWebsite reads a website, a pasted link, or several. Xray's own forms, such as
// full:example.com, are taken as they are.
func readWebsite(text string) typedRule {
	text = strings.TrimSpace(text)
	if text == "" {
		return typedRule{}
	}
	if !strings.ContainsAny(text, ".:/,") && !domainLabel.MatchString(text) {
		return typedRule{word: true} // "iran banks"
	}
	if prefix, rest := cutWebsitePrefix(text); prefix == "regexp:" {
		if err := validateRuleCondition("domain", text); err != nil {
			return typedRule{problem: err.Error(), unfinished: true}
		}
		return typedRule{values: []string{text}}
	} else if prefix != "" && rest == "" {
		return typedRule{problem: "Add a name after " + prefix, unfinished: true}
	}
	var t typedRule
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if prefix, rest := cutWebsitePrefix(part); prefix != "" && rest != "" {
			t.values = append(t.values, part)
			continue
		}
		host, link := websiteOf(part)
		if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
			return typedRule{problem: host + " is an address, not a website. Addresses have a page of their own."}
		}
		if _, err := netip.ParsePrefix(part); err == nil {
			return typedRule{problem: part + " is a range of addresses, not a website. Addresses have a page of their own."}
		}
		if !isWebsite(host) {
			// More typing can still make one of "https://", "my-" and "10.0".
			return typedRule{problem: part + " isn't a website. They look like mybank.com.",
				unfinished: strings.HasSuffix(host, "-") || host == "" && link || halfAddress(part)}
		}
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		prefix := "domain:"
		if !strings.Contains(host, ".") && !link {
			prefix, t.word = "keyword:", true
		}
		t.values = append(t.values, prefix+host)
	}
	t.word = t.word && len(t.values) == 1
	t.values = ruleEntries("domain", strings.Join(t.values, "\n"))
	return t
}

// isWebsite reports whether host is a name a website can have.
func isWebsite(host string) bool {
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	return !slices.ContainsFunc(labels, func(l string) bool { return !domainLabel.MatchString(l) }) &&
		strings.ContainsFunc(labels[len(labels)-1], func(r rune) bool { return !unicode.IsDigit(r) })
}

// readMatch reads the field of the page that asks how a name has to match.
func readMatch(mode int, text string) (value, problem string, unfinished bool) {
	text = strings.TrimSpace(text)
	prefix := websiteModes[mode].prefix
	switch {
	case text == "":
		return "", "", false
	case mode == modePattern:
		if err := validateRuleCondition("domain", prefix+text); err != nil {
			return "", err.Error(), true
		}
	case mode == modePart:
		if strings.ContainsAny(text, " \t/,:") {
			return "", "Part of a name has no spaces, slashes or colons in it.", false
		}
		text = strings.ToLower(text)
	default:
		host, _ := websiteOf(text)
		if !isWebsite(host) {
			return "", text + " isn't a website. They look like mybank.com.", strings.HasSuffix(host, "-")
		}
		text = strings.ToLower(strings.TrimSuffix(host, "."))
	}
	return prefix + text, "", false
}

// websiteModeOf is the mode a prefix stands for, or -1.
func websiteModeOf(prefix string) int {
	if prefix == "" {
		return modePart
	}
	return slices.IndexFunc(websiteModes, func(m websiteMode) bool { return m.prefix == prefix })
}

// websiteOf cuts a link down to its website: no scheme, path, port or account, and no www,
// which the website's subdomains include.
func websiteOf(s string) (host string, link bool) {
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s, link = rest, true
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		if !link && i == 0 {
			return "", false
		}
		s, link = s[:i], true
	}
	if i := strings.LastIndexByte(s, '@'); i >= 0 {
		s = s[i+1:]
	}
	if h, port, ok := strings.Cut(s, ":"); ok && !strings.Contains(port, ":") {
		s = h
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "*."), ".")
	if rest, ok := strings.CutPrefix(strings.ToLower(s), "www."); ok && strings.Contains(rest, ".") {
		s = rest
	}
	return s, link
}

// readAddress reads an address, a range, or several.
func readAddress(text string) typedRule {
	var t typedRule
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if strings.HasPrefix(part, "geoip:") && len(part) > len("geoip:") {
			t.values = append(t.values, part)
			continue
		}
		if _, err := netip.ParseAddr(part); err == nil {
			t.values = append(t.values, part)
			continue
		}
		if _, err := netip.ParsePrefix(part); err == nil {
			t.values = append(t.values, part)
			continue
		}
		if ap, err := netip.ParseAddrPort(part); err == nil {
			return typedRule{problem: fmt.Sprintf("Leave out the port. Use %s here, and port %d on the page for ports.", ap.Addr(), ap.Port())}
		}
		if !strings.ContainsAny(part, ".:/0123456789") {
			return typedRule{word: true}
		}
		if host, _ := websiteOf(part); strings.Contains(host, ".") && strings.ContainsFunc(host, unicode.IsLetter) {
			return typedRule{problem: host + " is a website, not an address. Websites have a page of their own."}
		}
		return typedRule{problem: part + " isn't an address or a range. They look like 1.1.1.1 or 10.0.0.0/8.", unfinished: halfAddress(part)}
	}
	t.values = ruleEntries("ip", strings.Join(t.values, "\n"))
	return t
}

// halfAddress reports whether more typing can still make an address of s.
func halfAddress(s string) bool {
	if strings.Contains(s, ":") {
		return !strings.ContainsFunc(s, func(r rune) bool { return !strings.ContainsRune("0123456789abcdefABCDEF:./", r) })
	}
	ip, bits, prefix := strings.Cut(s, "/")
	octets := strings.Split(ip, ".")
	for i, o := range octets {
		if o == "" && i == len(octets)-1 {
			continue
		}
		if _, err := netip.ParseAddr("0.0.0." + o); err != nil {
			return false
		}
	}
	return len(octets) < 4 && !prefix || len(octets) == 4 && (octets[3] == "" && !prefix || prefix && bits == "")
}

// readPorts reads ports and ranges. All of them have to be right.
func readPorts(text string) typedRule {
	var t typedRule
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if problem, unfinished := portProblem(part); problem != "" {
			return typedRule{problem: problem, unfinished: unfinished}
		}
		t.values = append(t.values, part)
	}
	t.values = ruleEntries("port", strings.Join(t.values, "\n"))
	return t
}

// readProgram reads a path or a program's name. A folder ends in a slash, and so does a Mac app,
// whose helpers are inside it.
func readProgram(text string) typedRule {
	text = strings.Trim(strings.TrimSpace(text), `"'`)
	if text == "" {
		return typedRule{}
	}
	if strings.HasSuffix(text, ".app") && strings.Contains(text, "/") {
		text += "/"
	}
	return typedRule{values: ruleEntries("process", text), word: !strings.ContainsAny(text, `/\`)}
}

// readTyped reads what a page's field holds.
func readTyped(key, text string) typedRule {
	switch key {
	case "process":
		return readProgram(text)
	case "domain":
		return readWebsite(text)
	case "port", "sourcePort":
		return readPorts(text)
	case "source":
		t := readAddress(text)
		if t.word || slices.ContainsFunc(t.values, func(v string) bool { return strings.HasPrefix(v, "geoip:") }) {
			return typedRule{problem: "A device is its address on your network, such as 192.168.1.20."}
		}
		return t
	}
	return readAddress(text)
}

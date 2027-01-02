package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// info is how a rule is drawn: its title, the icon or flag of its tile, and a note.
type info struct {
	title, summary, flag string
	icon                 *ui.SVG
	appPath              string // the application's bundle, for an application rule
	letter               string // stands for a website until its icon is here
	site                 string // the website whose icon to show
}

// ruleInfo reads what a rule matches out of its xray match: its first process, domain,
// address or port, or else its protocol, source or network. The rule's name is the title
// only of one that matches none of those, as Xray JSON can.
func ruleInfo(r *pb.RoutingRule) info { return describeRule(r, true) }

// ruleSubject is what a rule with this match is named after: what its row shows, for the
// first entry alone.
func ruleSubject(match string) string {
	return describeRule(&pb.RoutingRule{RuleJson: match}, false).title
}

var protocolNames = map[string]string{"http": "HTTP", "tls": "TLS", "quic": "QUIC", "bittorrent": "BitTorrent"}

// describeRule is ruleInfo, with counted saying whether the title counts the other
// entries, as in "example.com +2".
func describeRule(r *pb.RoutingRule, counted bool) info {
	out := info{title: r.RuleTag, icon: iconGlobe}
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(r.RuleJson), &m) != nil {
		return out
	}
	list := func(key string) []string {
		raw, ok := m[key]
		if !ok {
			return nil
		}
		var l []string
		if json.Unmarshal(raw, &l) == nil {
			return l
		}
		var one string
		if json.Unmarshal(raw, &one) == nil && one != "" {
			return strings.Split(one, ",")
		}
		return nil
	}
	more := func(l []string) string {
		if counted && len(l) > 1 {
			return fmt.Sprintf(" +%d", len(l)-1)
		}
		return ""
	}
	named := false         // titled by an application or a website
	networkTitled := false // so the summary doesn't say the network again
	switch {
	case m["process"] != nil:
		if l := list("process"); len(l) > 0 {
			out.title, out.icon = strings.TrimSuffix(strings.TrimPrefix(l[0], "self/"), "/")+more(l), iconApp
			named = true
			if strings.ContainsAny(l[0], "/\\") && !strings.HasPrefix(l[0], "self/") {
				out.appPath = l[0]
				out.title = fallbackName(l[0]) + more(l)
			}
			break
		}
		fallthrough
	case m["domain"] != nil:
		if l := list("domain"); len(l) > 0 {
			first := l[0]
			named = true
			if strings.HasPrefix(first, "geosite:") {
				if title, flag, icon, ok := humanizeGeosite(first); ok {
					out.title = title + more(l)
					out.flag = flag
					if icon != nil {
						out.icon = icon
					}
				} else {
					trimmed := strings.TrimPrefix(first, "geosite:")
					out.title = trimmed + more(l)
				}
			} else {
				trimmed := first
				for _, prefix := range []string{"full:", "domain:", "regexp:"} {
					trimmed = strings.TrimPrefix(trimmed, prefix)
				}
				out.title = trimmed + more(l)
			}
			if out.flag == "" && out.icon == iconGlobe {
				for _, raw := range l {
					if out.letter = domainLetter(raw); out.letter != "" {
						out.site = iconSite(raw)
						break
					}
				}
			}
			break
		}
		fallthrough
	case m["ip"] != nil:
		if l := list("ip"); len(l) > 0 {
			out.icon = iconLayers
			first := l[0]
			if title, flag, icon, ok := humanizeGeoIP(first); ok {
				out.title = title + more(l)
				out.flag = flag
				if icon != nil {
					out.icon = icon
				}
			} else {
				raw := strings.TrimPrefix(first, "geoip:")
				if strings.HasPrefix(first, "geoip:") && len(raw) == 2 {
					out.flag = flagFor(raw)
				}
				out.title = raw + more(l)
			}
			if out.flag != "" {
				out.summary = "IPs" // the flag alone would read as the country's websites
			}
			break
		}
		fallthrough
	case m["port"] != nil:
		if l := list("port"); len(l) > 0 {
			out.icon = iconHash
			out.title = l[0] + more(l)
			break
		}
		fallthrough
	case m["protocol"] != nil:
		if l := list("protocol"); len(l) > 0 {
			out.icon = iconLayers
			out.title = cmp.Or(protocolNames[l[0]], l[0]) + more(l)
			break
		}
		fallthrough
	case m["source"] != nil:
		if l := list("source"); len(l) > 0 {
			out.icon = iconLayers
			first := l[0]
			if title, _, _, ok := humanizeGeoIP(first); ok && strings.HasPrefix(first, "geoip:") {
				first = title
			}
			out.title = "From " + first + more(l)
			break
		}
		fallthrough
	case m["sourcePort"] != nil:
		if l := list("sourcePort"); len(l) > 0 {
			out.icon = iconHash
			out.title = "From port " + l[0] + more(l)
			break
		}
		fallthrough
	case m["network"] != nil:
		if l := list("network"); len(l) > 0 {
			if !counted {
				l = l[:1]
			}
			out.icon, networkTitled = iconShuffle, true
			out.title = strings.ToUpper(strings.Join(l, "/"))
		}
	}
	if n := list("network"); len(n) > 0 && !networkTitled {
		out.summary = strings.TrimSpace(out.summary + " " + strings.ToUpper(strings.Join(n, "/")))
	}
	if named {
		if ip := list("ip"); len(ip) > 0 {
			out.summary = strings.TrimSpace(out.summary + " " + ip[0])
		}
	}
	return out
}

// flagFor is the flag emoji of a two-letter country code.
func flagFor(code string) string {
	if strings.EqualFold(code, "uk") {
		code = "gb"
	}
	buf := [2]rune{
		rune(asciiUpperByte(code[0])-'A') + 0x1F1E6,
		rune(asciiUpperByte(code[1])-'A') + 0x1F1E6,
	}
	return string(buf[:])
}

// ruleMeta is what a rule shows, parsed once per rule instead of on every frame: the
// info its row draws and the lowercased text the search matches. tag, target and json
// remember the rule it was made from.
type ruleMeta struct {
	tag, target string
	json        string
	info        info
	search      string
}

func (m ruleMeta) matches(r *pb.RoutingRule) bool {
	return m.tag == r.RuleTag && m.target == r.Target && m.json == r.RuleJson
}

// ruleListItem is one row of the rules list.
type ruleListItem struct {
	rule *pb.RoutingRule
}

func buildRuleMeta(r *pb.RoutingRule) ruleMeta {
	inf := ruleInfo(r)
	return ruleMeta{
		tag:    r.RuleTag,
		target: r.Target,
		json:   r.RuleJson,
		info:   inf,
		search: strings.ToLower(r.RuleTag + " " + r.Target + " " + r.RuleJson + " " + inf.title),
	}
}

// metaFor returns what a rule shows, parsing its JSON once for as long as the rule is the
// same. The rules list calls it for every rule in a frame; parsing there was the cost of
// the first open.
func (a *app) metaFor(r *pb.RoutingRule) ruleMeta {
	if m, ok := a.rulesMetas[r.RuleTag]; ok && m.matches(r) {
		return m
	}
	m := buildRuleMeta(r)
	a.rulesMetas[r.RuleTag] = m
	return m
}

// indexRules parses every rule now, off the frames that show the list.
func (a *app) indexRules() {
	a.rulesRev++
	if r := a.ruleByTag(a.ruleReview.original); r != nil {
		a.ruleReview = decodeRule(r)
		a.ruleReview.more = true
	}
	keep := make(map[string]ruleMeta, len(a.rules.rules))
	for _, r := range a.rules.rules {
		if m, ok := a.rulesMetas[r.RuleTag]; ok && m.matches(r) {
			keep[r.RuleTag] = m
		} else {
			keep[r.RuleTag] = buildRuleMeta(r)
		}
	}
	a.rulesMetas = keep
}

// prefetchAppIcons reads the icons of application rules in the background, before the
// rules list is opened, one at a time.
func (a *app) prefetchAppIcons() {
	for _, r := range a.rules.rules {
		if p := a.metaFor(r).info.appPath; p != "" {
			a.apps.lookup(p, a.async, func() { a.post(func() { bump(a.uiIcons) }) })
		}
	}
}

// ruleListItems are the rows for the rules matching the search, in the order they are
// checked.
func (a *app) ruleListItems() []ruleListItem {
	q := strings.ToLower(strings.TrimSpace(a.ruleQuery))
	rules := a.ruleList()
	items := make([]ruleListItem, 0, len(rules))
	for _, r := range rules {
		if q == "" || strings.Contains(a.metaFor(r).search, q) {
			items = append(items, ruleListItem{rule: r})
		}
	}
	return items
}

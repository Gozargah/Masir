package main

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Gozargah/Masir/libs/masir-core/rulename"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// What the search of the rules reads in a rule: what a person sees and means by it, and not
// its JSON, in which every rule with a port has "port" and every list of websites "geosite".

// ruleWords is that text, lowercase, made once per rule.
type ruleWords struct {
	names string   // what its entries are called, one a line
	ports []string // found from their first digit: "25" means no port 1025
	tag   string   // its name for the terminal, found from its start
	made  string   // what a person or the daemon put in that name besides where the rule goes
}

func wordsOf(r *pb.RoutingRule, st *rulePageState, info info) ruleWords {
	var names []string
	w := ruleWords{tag: strings.ToLower(r.RuleTag)}
	for _, k := range ruleKinds {
		for _, v := range st.entriesFor(k.key) {
			switch k.key {
			case "port", "sourcePort":
				w.ports = append(w.ports, v)
				continue
			case "domain":
				// The code is a list's name in a rule, and its title what the app calls it.
				_, bare := cutWebsitePrefix(v)
				names = append(names, bare)
			case "ip":
				names = append(names, strings.TrimPrefix(v, "geoip:"))
			case "source":
				names = append(names, v)
				continue
			}
			names = append(names, rulename.Word(k.key, v))
		}
	}
	if len(w.ports) == 0 {
		title := info.title
		if i := strings.LastIndex(title, " +"); i > 0 {
			if _, err := strconv.Atoi(title[i+2:]); err == nil {
				title = title[:i] // "a.test +4" has nothing to do with 4
			}
		}
		names = append(names, title)
	}
	w.names = strings.ToLower(strings.Join(names, "\n"))
	w.made = madeName(w.tag, r)
	return w
}

// madeName is a rule's name without where it goes, which ends the names rules get by
// themselves: "pro" would find every rule called "…-proxy".
func madeName(tag string, r *pb.RoutingRule) string {
	where := strings.TrimPrefix(r.Target, "outbound:")
	if strings.HasPrefix(where, "config:") {
		where = r.TargetName
		if where == "" {
			where = "pinned"
		}
	}
	name := tag
	if i := strings.LastIndexByte(tag, '-'); i > 0 && !strings.ContainsFunc(tag[i+1:], func(r rune) bool { return !unicode.IsDigit(r) }) {
		name = tag[:i] // the number that tells twins apart
	}
	if stem, ok := strings.CutSuffix(name, "-"+rulename.Slug(where)); ok {
		return stem
	}
	return tag
}

// finds reports whether a search for word, in lowercase, is for what the rule matches or is
// called.
func (w ruleWords) finds(word string) bool {
	if strings.Contains(w.names, word) || strings.HasPrefix(w.tag, word) || strings.Contains(w.made, word) {
		return true
	}
	for _, port := range w.ports {
		if strings.HasPrefix(port, word) {
			return true
		}
	}
	return false
}

// ruleGoesTo reports whether word is where the rule goes: proxy, direct or block, or a whole
// word of the name of its server.
func (a *app) ruleGoesTo(r *pb.RoutingRule, word string) bool {
	ref, pinned := strings.CutPrefix(r.Target, "config:")
	if !pinned {
		return strings.ToLower(strings.TrimPrefix(r.Target, "outbound:")) == word
	}
	_, shown := a.pinnedServer(ref)
	return hasWord(strings.ToLower(shown), word) || hasWord(strings.ToLower(a.ruleWhere(r.Target)), word) || hasWord(strings.ToLower(r.TargetName), word)
}

// ruleFound reports whether the search for word shows the rule.
func (a *app) ruleFound(r *pb.RoutingRule, word string) bool {
	m := a.metaFor(r)
	if m.words.finds(word) || a.ruleGoesTo(r, word) {
		return true
	}
	// The name an app gives itself is read after the rule is.
	return m.info.appPath != "" && strings.Contains(strings.ToLower(a.apps.nameOf(m.info.appPath)), word)
}

// searchedWord is what a search looks for: the prefixes of Xray's entries are no name.
func searchedWord(text string) string {
	word := strings.ToLower(strings.TrimSpace(text))
	if _, rest := cutWebsitePrefix(strings.TrimPrefix(word, "geoip:")); rest != "" {
		return rest
	}
	return word
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// hasWord reports whether text has word in it with nothing of a longer word around it.
func hasWord(text, word string) bool {
	for at := 0; word != ""; {
		i := strings.Index(text[at:], word)
		if i < 0 {
			return false
		}
		i += at
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+len(word):])
		if !isWordRune(before) && !isWordRune(after) {
			return true
		}
		at = i + len(word)
	}
	return false
}

// nameOf is what the application at path calls itself, as far as that is known.
func (in *appInfos) nameOf(path string) string {
	in.mu.Lock()
	defer in.mu.Unlock()
	if m := in.known[path]; m != nil {
		return m.name
	}
	return ""
}

// names counts the names that came in, so a search knows when to look again.
func (in *appInfos) names() uint64 {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.renamed
}

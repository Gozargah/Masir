package main

import (
	"net/netip"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// Which rules already take what somebody is about to make a rule for.

// ruleReach is all a rule matches, for a rule with one condition. One with several matches
// only part of what each of them says, so it covers nothing by itself.
type ruleReach struct {
	key      string // that condition, or empty
	entries  []string
	patterns []*regexp.Regexp // of the entries that are patterns
}

func reachOf(st *rulePageState) ruleReach {
	kinds := st.kinds()
	if st.invalid || len(st.extra) > 0 || len(kinds) != 1 || st.network() != "" {
		return ruleReach{}
	}
	reach := ruleReach{key: kinds[0].key, entries: st.entriesFor(kinds[0].key)}
	if reach.key == "domain" {
		for _, e := range reach.entries {
			if pattern, ok := strings.CutPrefix(e, "regexp:"); ok {
				if re, err := regexp.Compile(pattern); err == nil {
					reach.patterns = append(reach.patterns, re)
				}
			}
		}
	}
	return reach
}

// hostEntry marks a single name among websites. "domain:" is that name and all under it.
const hostEntry = "host:"

// covers reports whether the rule takes everything the entries match. What is in a list isn't
// known here, so a list covers only itself.
func (r ruleReach) covers(key string, entries []string) bool {
	return r.key == key && len(entries) > 0 && !slices.ContainsFunc(entries, func(v string) bool {
		return !slices.ContainsFunc(r.entries, func(e string) bool { return entryCovers(key, e, v) }) && !r.fits(v)
	})
}

func (r ruleReach) fits(v string) bool {
	host, ok := strings.CutPrefix(v, hostEntry)
	return ok && slices.ContainsFunc(r.patterns, func(re *regexp.Regexp) bool { return re.MatchString(host) })
}

// has reports whether the rule has all of the entries themselves.
func (r ruleReach) has(key string, entries []string) bool {
	return r.key == key && !slices.ContainsFunc(entries, func(v string) bool {
		return !slices.ContainsFunc(r.entries, func(e string) bool {
			return e == v || key == "process" && ruleAppIdentity(e, runtime.GOOS) == ruleAppIdentity(v, runtime.GOOS)
		})
	})
}

func entryCovers(key, e, v string) bool {
	if e == v {
		return true
	}
	switch key {
	case "process":
		return programCovers(e, v, runtime.GOOS)
	case "domain":
		return websiteCovers(strings.ToLower(e), v)
	case "ip":
		wide, ok := addressRange(e)
		narrow, ok2 := addressRange(v)
		return ok && ok2 && wide.Bits() <= narrow.Bits() && wide.Contains(narrow.Addr())
	case "port":
		lo, hi, ok := portRange(e)
		from, to, ok2 := portRange(v)
		return ok && ok2 && lo <= from && to <= hi
	}
	return false
}

// programCovers compares programs as Xray does: a folder takes all in it, and a name without
// a path any program called that.
func programCovers(e, v, platform string) bool {
	if ruleAppIdentity(e, platform) == ruleAppIdentity(v, platform) {
		return true
	}
	if platform == "windows" {
		e, v = strings.ToLower(strings.ReplaceAll(e, `\`, "/")), strings.ToLower(strings.ReplaceAll(v, `\`, "/"))
	}
	if strings.HasSuffix(e, "/") {
		return strings.HasPrefix(v, e)
	}
	if strings.ContainsAny(e, `/\`) || strings.HasSuffix(v, "/") {
		return false // a Mac app has helpers with names of their own
	}
	return strings.TrimSuffix(e, ".exe") == strings.TrimSuffix(ruleAppBasename(v), ".exe")
}

func websiteCovers(e, v string) bool {
	how, name := cutWebsitePrefix(e)
	host, single := strings.CutPrefix(v, hostEntry)
	if !single {
		var all bool
		if host, all = strings.CutPrefix(v, "domain:"); !all {
			return false
		}
	}
	switch how {
	case "domain:":
		return host == name || strings.HasSuffix(host, "."+name)
	case "full:":
		return single && host == name
	case "", "keyword:":
		return name != "" && strings.Contains(host, name)
	}
	return false
}

func addressRange(s string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), true
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(addr, addr.BitLen()), true
	}
	return netip.Prefix{}, false
}

func portRange(s string) (from, to int, ok bool) {
	lo, hi, isRange := strings.Cut(s, "-")
	if !isRange {
		hi = lo
	}
	from, err := strconv.Atoi(strings.TrimSpace(lo))
	to, err2 := strconv.Atoi(strings.TrimSpace(hi))
	return from, to, err == nil && err2 == nil
}

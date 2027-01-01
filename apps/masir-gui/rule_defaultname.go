package main

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The name `masir rules add` suggests when the person does not type one: the first
// matcher's readable value and the target, slugged. The tables and wording mirror the
// command line (apps/masir/geo.go, humanize.go), so a rule that kept the suggested
// name is shown by what it matches, not by that generated name.
type nameEntry struct{ value, label string }

var (
	nameSiteCountries = []nameEntry{
		{"geosite:category-ir", "🇮🇷 Iranian websites"},
		{"geosite:category-ru", "🇷🇺 Russian websites"},
		{"geosite:category-tm", "🇹🇲 Turkmen websites"},
		{"geosite:cn", "🇨🇳 Chinese websites"},
	}
	nameSiteServices = []nameEntry{
		{"geosite:google", "Google"}, {"geosite:youtube", "YouTube"}, {"geosite:netflix", "Netflix"},
		{"geosite:telegram", "Telegram"}, {"geosite:twitter", "X (Twitter)"}, {"geosite:facebook", "Facebook"},
		{"geosite:instagram", "Instagram"}, {"geosite:whatsapp", "WhatsApp"}, {"geosite:openai", "OpenAI / ChatGPT"},
		{"geosite:github", "GitHub"}, {"geosite:apple", "Apple"}, {"geosite:microsoft", "Microsoft"},
		{"geosite:spotify", "Spotify"}, {"geosite:discord", "Discord"}, {"geosite:amazon", "Amazon"},
		{"geosite:cloudflare", "Cloudflare"}, {"geosite:tiktok", "TikTok"},
		{"geosite:category-ads-all", "Ads and trackers"}, {"geosite:private", "Local network names"},
	}
	nameIPCountries = []nameEntry{
		{"geoip:ir", "🇮🇷 Iran"}, {"geoip:ru", "🇷🇺 Russia"}, {"geoip:cn", "🇨🇳 China"},
		{"geoip:tm", "🇹🇲 Turkmenistan"}, {"geoip:pk", "🇵🇰 Pakistan"}, {"geoip:af", "🇦🇫 Afghanistan"},
		{"geoip:by", "🇧🇾 Belarus"}, {"geoip:cu", "🇨🇺 Cuba"}, {"geoip:kp", "🇰🇵 North Korea"},
		{"geoip:mm", "🇲🇲 Myanmar"}, {"geoip:sy", "🇸🇾 Syria"}, {"geoip:ve", "🇻🇪 Venezuela"},
		{"geoip:tr", "🇹🇷 Turkey"}, {"geoip:us", "🇺🇸 United States"}, {"geoip:de", "🇩🇪 Germany"},
		{"geoip:nl", "🇳🇱 Netherlands"}, {"geoip:gb", "🇬🇧 United Kingdom"}, {"geoip:fr", "🇫🇷 France"},
		{"geoip:fi", "🇫🇮 Finland"}, {"geoip:se", "🇸🇪 Sweden"}, {"geoip:ae", "🇦🇪 United Arab Emirates"},
		{"geoip:ca", "🇨🇦 Canada"}, {"geoip:jp", "🇯🇵 Japan"}, {"geoip:sg", "🇸🇬 Singapore"},
	}
	nameIPOther = []nameEntry{
		{"geoip:private", "Private networks (LAN)"},
		{"geoip:telegram", "Telegram servers"}, {"geoip:google", "Google"}, {"geoip:netflix", "Netflix"},
		{"geoip:twitter", "X (Twitter)"}, {"geoip:facebook", "Facebook"}, {"geoip:cloudflare", "Cloudflare"},
		{"geoip:cloudfront", "Amazon CloudFront"}, {"geoip:fastly", "Fastly"}, {"geoip:tor", "Tor relays"},
	}
)

var friendlyCatalog = func() map[string]string {
	m := make(map[string]string, len(nameSiteCountries)+len(nameSiteServices)+len(nameIPCountries)+len(nameIPOther))
	for _, list := range [][]nameEntry{nameSiteCountries, nameSiteServices, nameIPCountries, nameIPOther} {
		for _, e := range list {
			m[e.value] = e.label
		}
	}
	return m
}()

// friendly names a matcher value for display: a catalog label, an app's name, or itself.
func friendly(v string) string {
	if label, ok := friendlyCatalog[v]; ok {
		return label
	}
	if strings.HasSuffix(v, ".app/") {
		return strings.TrimSuffix(filepath.Base(strings.TrimSuffix(v, "/")), ".app") + " (app)"
	}
	if code, ok := strings.CutPrefix(v, "geosite:"); ok {
		return humanizeSite(code)
	}
	if code, ok := strings.CutPrefix(v, "geoip:"); ok {
		return humanizeIP(code)
	}
	return v
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = nonSlug.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	if s == "" || strings.HasPrefix(s, "masir-") {
		s = "rule-" + s
	}
	return strings.TrimSuffix(s, "-")
}

// targetWordFor is the target part of the suggested name: the target itself, or the
// pinned server's name.
func targetWordFor(target, targetName string) string {
	if strings.HasPrefix(target, "config:") {
		if targetName != "" {
			return targetName
		}
		return "pinned"
	}
	return strings.TrimPrefix(target, "outbound:")
}

// defaultNameMatchers is the command line's matcher order (matcherKinds in cmd_rules.go).
var defaultNameMatchers = []string{"process", "domain", "ip", "port", "network", "protocol", "source", "sourcePort"}

// rawList reads a matcher value from the rule JSON: an array, or a single string.
func rawList(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}
	}
	return nil
}

// isDefaultRuleName reports whether tag is the name masir itself gives the rule's
// match and target when the person does not type one (with -2, -3… when taken).
func isDefaultRuleName(r *pb.RoutingRule) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(r.RuleJson), &m) != nil {
		return false
	}
	for _, key := range defaultNameMatchers {
		vals := rawList(m[key])
		if len(vals) == 0 {
			continue
		}
		base := slug(friendly(vals[0]) + "-" + targetWordFor(r.Target, r.TargetName))
		if r.RuleTag == base {
			return true
		}
		if rest, ok := strings.CutPrefix(r.RuleTag, base+"-"); ok {
			if n, err := strconv.Atoi(rest); err == nil && n >= 2 {
				return true
			}
		}
		return false
	}
	return false
}

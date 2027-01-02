package rulename

import "strings"

var acronyms = map[string]string{
	"ai": "AI", "vpn": "VPN", "dns": "DNS", "doh": "DoH", "ddns": "DDNS",
	"cdn": "CDN", "ntp": "NTP", "tld": "TLD", "api": "API", "ip": "IP",
	"ipfs": "IPFS", "p2p": "P2P", "tv": "TV", "vr": "VR", "gfw": "GFW",
	"aws": "AWS", "sms": "SMS",
}

var brands = map[string]string{
	"google": "Google", "apple": "Apple", "github": "GitHub", "gitlab": "GitLab",
	"youtube": "YouTube", "openai": "OpenAI", "tiktok": "TikTok", "whatsapp": "WhatsApp",
	"paypal": "PayPal", "linkedin": "LinkedIn", "microsoft": "Microsoft", "netflix": "Netflix",
	"spotify": "Spotify", "telegram": "Telegram", "twitter": "X (Twitter)",
}

// Topic formats a topic or category of the geo data (e.g. "bank" -> "Banks", "ai" -> "AI").
func Topic(topic string) string {
	tLower := strings.ToLower(topic)
	if a, ok := acronyms[tLower]; ok {
		return a
	}
	if b, ok := brands[tLower]; ok {
		return b
	}
	switch tLower {
	case "bank":
		return "Banks"
	case "game":
		return "Games"
	case "shop", "shopping":
		return "Shopping"
	case "news":
		return "News"
	case "scholar":
		return "Scholar"
	case "finance":
		return "Finance"
	case "ads", "advertisement":
		return "Ads"
	case "porn":
		return "Porn websites"
	case "forum":
		return "Forums"
	case "video":
		return "Video"
	case "music":
		return "Music"
	case "social":
		return "Social"
	default:
		parts := strings.Split(topic, "-")
		for i, p := range parts {
			pLow := strings.ToLower(p)
			if a, ok := acronyms[pLow]; ok {
				parts[i] = a
			} else if b, ok := brands[pLow]; ok {
				parts[i] = b
			} else if len(p) > 0 {
				parts[i] = strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
			}
		}
		return strings.Join(parts, " ")
	}
}

// Site titles a geosite code, without its "geosite:". country is the code of the country
// whose flag goes with the title, or empty. ok is false for a code there is no title for.
func Site(code string) (title, country string, ok bool) {
	raw := strings.TrimSpace(code)
	if raw == "" {
		return "", "", false
	}

	// 1. Special geosite entries
	switch raw {
	case "category-ads-all":
		return "Ads & Trackers", "", true
	case "category-ads":
		return "Ads", "", true
	case "category-porn":
		return "Porn Websites", "", true
	case "gfw":
		return "Blocked in China (GFW)", "", true
	case "greatfire":
		return "Blocked in China (GreatFire)", "", true
	case "win-update":
		return "Windows Update", "", true
	case "win-spy":
		return "Windows Telemetry", "", true
	case "win-extra":
		return "Windows Extras", "", true
	case "private":
		return "Local Network Names", "", true
	}

	// 2. Direct country code: e.g. "ir", "cn", "us"
	if len(raw) == 2 {
		if name := Country(raw); name != "" {
			return name + " Websites", raw, true
		}
	}

	// 3. geolocation-...
	if part, found := strings.CutPrefix(raw, "geolocation-"); found {
		if name := Country(part); name != "" {
			if strings.HasPrefix(part, "!") {
				return "Websites (Excluding " + name + ")", "", true
			}
			return "Websites In " + name, part, true
		}
	}

	// 4. category-...
	if rest, found := strings.CutPrefix(raw, "category-"); found {
		// 4a. Direct country category: category-ir, category-ru, category-cn
		if name := Country(rest); name != "" {
			return name + " Websites", rest, true
		}

		// 4b. Negated country suffix: category-<topic>-!<country> (e.g. category-ai-!cn, category-scholar-!cn)
		if topic, not, found := strings.Cut(rest, "-!"); found {
			if name := Country(not); name != "" {
				return Topic(topic) + " (Excluding " + name + ")", "", true
			}
		}

		// 4c. Positive country suffix: category-<topic>-<country> (e.g. category-ai-cn, category-bank-ir)
		if idx := strings.LastIndex(rest, "-"); idx > 0 {
			topic, cc := rest[:idx], rest[idx+1:]
			if name := Country(cc); name != "" {
				// Acronyms (e.g. AI): category-ai-cn -> "AI China"
				if a, ok := acronyms[strings.ToLower(topic)]; ok {
					return a + " " + name, cc, true
				}
				// Other topics: e.g. "Iran Banks"
				return name + " " + Topic(topic), cc, true
			}
		}
	}

	// 5. Brand/Acronym + country (e.g. google-cn, apple-cn, tld-!cn)
	if idx := strings.LastIndex(raw, "-"); idx > 0 {
		prefix, cc := strings.ToLower(raw[:idx]), raw[idx+1:]
		name := Country(cc)
		brand, isBrand := brands[prefix]
		acronym, isAcronym := acronyms[prefix]
		switch {
		case name == "":
		case strings.HasPrefix(cc, "!") && isBrand:
			return brand + " (Excluding " + name + ")", "", true
		case strings.HasPrefix(cc, "!") && isAcronym:
			return acronym + " (Excluding " + name + ")", "", true
		case strings.HasPrefix(cc, "!"):
		case isBrand:
			return brand + " (" + name + ")", cc, true
		case isAcronym:
			return acronym + " " + name, cc, true
		}
	}

	return "", "", false
}

// IP titles a geoip code, without its "geoip:", as Site does a geosite code.
func IP(code string) (title, country string, ok bool) {
	raw := strings.TrimSpace(code)
	switch strings.ToLower(raw) {
	case "private":
		return "Private IPs", "", true
	case "telegram":
		return "Telegram Servers", "", true
	case "twitter":
		return "X (Twitter)", "", true
	case "cloudfront":
		return "Amazon CloudFront", "", true
	case "tor":
		return "Tor Relays", "", true
	}
	name := Country(raw)
	switch {
	case name == "":
		return "", "", false
	case strings.HasPrefix(raw, "!"):
		return "IPs (Excluding " + name + ")", "", true
	}
	return name, raw, true
}

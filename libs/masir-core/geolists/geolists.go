// Package geolists names the lists of websites and addresses that people look for most, out
// of the nearly two thousand in the geo data Masir installs. The wizard of `masir rules add`
// and the app's rule editor both show them before the rest.
package geolists

// List is one list as a rule names it, such as geosite:google, and what it is called.
type List struct{ Value, Label string }

// The geo data is Loyalsoldier/v2ray-rules-dat: geosite is the extended v2fly domain list,
// geoip has every country by its two-letter code plus the services below.
var (
	CountrySites = []List{
		{"geosite:category-ir", "🇮🇷 Iranian websites"},
		{"geosite:category-ru", "🇷🇺 Russian websites"},
		{"geosite:category-tm", "🇹🇲 Turkmen websites"},
		{"geosite:cn", "🇨🇳 Chinese websites"},
	}
	ServiceSites = []List{
		{"geosite:google", "Google"}, {"geosite:youtube", "YouTube"}, {"geosite:netflix", "Netflix"},
		{"geosite:telegram", "Telegram"}, {"geosite:twitter", "X (Twitter)"}, {"geosite:facebook", "Facebook"},
		{"geosite:instagram", "Instagram"}, {"geosite:whatsapp", "WhatsApp"}, {"geosite:openai", "OpenAI / ChatGPT"},
		{"geosite:github", "GitHub"}, {"geosite:apple", "Apple"}, {"geosite:microsoft", "Microsoft"},
		{"geosite:spotify", "Spotify"}, {"geosite:discord", "Discord"}, {"geosite:amazon", "Amazon"},
		{"geosite:cloudflare", "Cloudflare"}, {"geosite:tiktok", "TikTok"},
		{"geosite:category-ads-all", "Ads and trackers"}, {"geosite:private", "Local network names"},
	}
	CountryAddresses = []List{
		{"geoip:ir", "🇮🇷 Iran"}, {"geoip:ru", "🇷🇺 Russia"}, {"geoip:cn", "🇨🇳 China"},
		{"geoip:tm", "🇹🇲 Turkmenistan"}, {"geoip:pk", "🇵🇰 Pakistan"}, {"geoip:af", "🇦🇫 Afghanistan"},
		{"geoip:by", "🇧🇾 Belarus"}, {"geoip:cu", "🇨🇺 Cuba"}, {"geoip:kp", "🇰🇵 North Korea"},
		{"geoip:mm", "🇲🇲 Myanmar"}, {"geoip:sy", "🇸🇾 Syria"}, {"geoip:ve", "🇻🇪 Venezuela"},
		{"geoip:tr", "🇹🇷 Turkey"}, {"geoip:us", "🇺🇸 United States"}, {"geoip:de", "🇩🇪 Germany"},
		{"geoip:nl", "🇳🇱 Netherlands"}, {"geoip:gb", "🇬🇧 United Kingdom"}, {"geoip:fr", "🇫🇷 France"},
		{"geoip:fi", "🇫🇮 Finland"}, {"geoip:se", "🇸🇪 Sweden"}, {"geoip:ae", "🇦🇪 United Arab Emirates"},
		{"geoip:ca", "🇨🇦 Canada"}, {"geoip:jp", "🇯🇵 Japan"}, {"geoip:sg", "🇸🇬 Singapore"},
	}
	ServiceAddresses = []List{
		{"geoip:private", "Private networks (LAN)"},
		{"geoip:telegram", "Telegram servers"}, {"geoip:google", "Google"}, {"geoip:netflix", "Netflix"},
		{"geoip:twitter", "X (Twitter)"}, {"geoip:facebook", "Facebook"}, {"geoip:cloudflare", "Cloudflare"},
		{"geoip:cloudfront", "Amazon CloudFront"}, {"geoip:fastly", "Fastly"}, {"geoip:tor", "Tor relays"},
	}
)

package rulename

import (
	"encoding/json"
	"fmt"
	"strings"
)

// matchers are what a rule can be named after, the most telling first: the first one the
// rule has names it. The app's list titles a rule in the same order.
var matchers = []string{"process", "domain", "ip", "port", "protocol", "source", "sourcePort", "network"}

// subject is what a rule with this match is called after: the first entry of its first
// matcher. Xray JSON can match things there are no words for; that is just a "rule".
func subject(match string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(match), &m) == nil {
		for _, key := range matchers {
			if v := firstEntry(m[key]); v != "" {
				return Word(key, v)
			}
		}
	}
	return "rule"
}

// firstEntry reads a matcher as Xray takes one: a list, text separated by commas, or a
// number.
func firstEntry(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	var entries []any
	switch v := v.(type) {
	case []any:
		entries = v
	case string:
		for _, s := range strings.Split(v, ",") {
			entries = append(entries, s)
		}
	case float64:
		return fmt.Sprint(int(v))
	}
	for _, e := range entries {
		if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// Word is one entry of a matcher, by its key in a rule, in words.
func Word(key, value string) string {
	switch key {
	case "process":
		return program(value)
	case "domain":
		if code, ok := strings.CutPrefix(value, "geosite:"); ok {
			if title, _, ok := Site(code); ok {
				return title
			}
			return Topic(strings.TrimPrefix(code, "category-"))
		}
		for _, prefix := range []string{"full:", "domain:", "regexp:"} {
			value = strings.TrimPrefix(value, prefix)
		}
		return value
	case "ip":
		if code, ok := strings.CutPrefix(value, "geoip:"); ok {
			if title, _, ok := IP(code); ok {
				return title
			}
			return Topic(code)
		}
	case "protocol":
		if name, ok := protocols[value]; ok {
			return name
		}
	case "source":
		return "From " + Word("ip", value)
	case "sourcePort":
		return "From port " + value
	case "network":
		return strings.ToUpper(value)
	}
	return value
}

var protocols = map[string]string{"http": "HTTP", "tls": "TLS", "quic": "QUIC", "bittorrent": "BitTorrent"}

// program is an application's name: of a path, on any system's, the file without ".app" or
// ".exe", so "/Applications/Spotify.app/" and "C:\...\Spotify.exe" are both "Spotify". A
// process named without a path stays as it is.
func program(v string) string {
	if rest, ok := strings.CutPrefix(v, "self/"); ok {
		return strings.TrimSuffix(rest, "/")
	}
	if !strings.ContainsAny(v, `/\`) {
		return v
	}
	v = strings.TrimRight(v, `/\`)
	v = v[strings.LastIndexAny(v, `/\`)+1:]
	return strings.TrimSuffix(strings.TrimSuffix(v, ".app"), ".exe")
}

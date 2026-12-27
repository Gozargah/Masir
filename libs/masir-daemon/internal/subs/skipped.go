package subs

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Skipped is a server of the subscription that masir can't use. Reason is one of our own
// phrases: parser errors can quote the link, and with it the server's credentials.
type Skipped struct {
	Name     string `json:"name,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Reason   string `json:"reason"`
}

const (
	maxSkipped  = 100 // kept with a subscription; the count covers the rest
	maxNameLen  = 80
	badSettings = "Masir couldn't read its settings"
	noInsecure  = "it asks to skip certificate checks, which Masir doesn't allow"
	noQUIC      = "it uses the QUIC transport, which Xray has removed"
	noHTTP2     = "it uses the HTTP/2 transport, which Xray has removed"

	// Warnings of servers that are imported without one of their settings.
	checksCertificate = "The provider asks to skip certificate checks. Masir always checks, so this server may not connect."
)

type skipList struct {
	entries []Skipped
	count   int
}

func (l *skipList) add(name, protocol, reason string) {
	l.count++
	if len(l.entries) < maxSkipped {
		l.entries = append(l.entries, Skipped{Name: cleanName(name), Protocol: protocol, Reason: reason})
	}
}

// first is why the first server was dropped, or nil when none was.
func (l *skipList) first() error {
	if len(l.entries) == 0 {
		return nil
	}
	return errors.New(l.entries[0].Reason)
}

// CleanText makes a name safe to show. Names come from providers, and a terminal obeys the
// control characters in one: they can recolor the screen, rename the window or, with a line
// break, take a list apart.
func CleanText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) { // the last two break lines too
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "")))
}

func cleanName(s string) string {
	s = CleanText(s)
	if r := []rune(s); len(r) > maxNameLen {
		s = string(r[:maxNameLen-1]) + "…"
	}
	return s
}

// protocolNames are the link types other clients read and masir doesn't.
var protocolNames = map[string]string{
	"tuic": "TUIC", "ssr": "ShadowsocksR", "wireguard": "WireGuard", "wg": "WireGuard", "warp": "WARP",
	"anytls": "AnyTLS", "hysteria": "Hysteria 1", "hy": "Hysteria 1", "naive+https": "NaiveProxy", "naive+quic": "NaiveProxy",
	"snell": "Snell", "juicity": "Juicity", "mieru": "Mieru", "mierus": "Mieru", "ssh": "SSH", "shadowtls": "ShadowTLS",
}

var linkSchemes = map[string]bool{"vless": true, "vmess": true, "trojan": true, "ss": true, "socks": true, "hysteria2": true, "hy2": true}

// skipLink records a share link that couldn't be converted. Lines that aren't servers,
// such as a provider's web address, are passed over.
func (l *skipList) skipLink(line string) {
	scheme, rest, _ := strings.Cut(line, "://")
	scheme = strings.ToLower(scheme)
	_, fragment, _ := strings.Cut(rest, "#")
	name, err := url.PathUnescape(fragment)
	if err != nil {
		name = fragment
	}
	if protocol, ok := protocolNames[scheme]; ok {
		l.add(name, scheme, "Masir doesn't support "+protocol)
		return
	}
	if !linkSchemes[scheme] {
		return
	}
	query := linkQuery(line)
	reason := badSettings
	switch transport := strings.ToLower(query.Get("type")); {
	case transport == "quic":
		reason = noQUIC
	case transport == "http" || transport == "h2":
		reason = noHTTP2
	case strings.HasPrefix(scheme, "hy") && truthy(query.Get("insecure"), query.Get("allowInsecure")):
		reason = noInsecure
	case strings.HasPrefix(scheme, "hy") && query.Get("pinSHA256") != "":
		reason = "it pins its certificate in a way Xray doesn't support"
	case scheme == "ss" && oldCipher(line):
		reason = "it uses an old encryption method that Xray has removed"
	}
	l.add(name, scheme, reason)
}

// linkQuery reads the parameters without parsing the whole link, which may be invalid.
func linkQuery(line string) url.Values {
	line, _, _ = strings.Cut(line, "#")
	_, raw, _ := strings.Cut(line, "?")
	values, _ := url.ParseQuery(raw)
	return values
}

func truthy(values ...string) bool {
	for _, v := range values {
		if v == "1" || strings.EqualFold(v, "true") {
			return true
		}
	}
	return false
}

var streamCipher = regexp.MustCompile(`(?i)^(rc4|aes-\d+-(cfb|ctr|ofb)|camellia|bf-cfb|chacha20(-ietf)?:|salsa20|des-|idea-|seed-|cast5-|table:)`)

func oldCipher(line string) bool {
	user, _, ok := strings.Cut(strings.TrimPrefix(line, "ss://"), "@")
	if !ok {
		return false
	}
	if decoded, err := decodeBase64(user); err == nil {
		user = decoded
	} else if plain, err := url.PathUnescape(user); err == nil {
		user = plain
	}
	return streamCipher.MatchString(user)
}

var pluginName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// linkWarning names a setting the converter drops without saying so.
func linkWarning(line string) string {
	query := linkQuery(line)
	if strings.HasPrefix(line, "ss://") && query.Get("plugin") != "" {
		plugin, _, _ := strings.Cut(query.Get("plugin"), ";")
		if !pluginName.MatchString(plugin) {
			plugin = "a plugin"
		} else {
			plugin = "the " + plugin + " plugin"
		}
		return "This server needs " + plugin + ", which Masir doesn't support, so it probably won't connect."
	}
	if truthy(query.Get("allowInsecure"), query.Get("insecure")) {
		return checksCertificate
	}
	return ""
}

// skipReason turns an error about a JSON entry into one of our phrases, or "" when it
// isn't one we know.
func skipReason(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "allowInsecure"):
		return noInsecure
	case strings.Contains(msg, "QUIC transport"):
		return noQUIC
	case strings.Contains(msg, "HTTP transport"):
		return noHTTP2
	case strings.Contains(msg, "unknown config id"):
		return "Masir doesn't support its protocol"
	case strings.Contains(msg, "proxySettings"):
		return "it uses proxySettings, which Xray has removed"
	}
	return ""
}

func (l *skipList) skipJSON(name, protocol string, err error) {
	reason := skipReason(err)
	if reason == "" {
		reason = badSettings
	}
	if !pluginName.MatchString(protocol) {
		protocol = ""
	}
	l.add(name, protocol, reason)
}

func (l *skipList) skipDocument(raw json.RawMessage, err error) {
	var doc struct{ Remarks, Tag, Protocol any }
	_ = json.Unmarshal(raw, &doc)
	name := anyString(doc.Remarks)
	if name == "" {
		name = anyString(doc.Tag)
	}
	l.skipJSON(name, anyString(doc.Protocol), err)
}

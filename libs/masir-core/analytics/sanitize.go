package analytics

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	urlRe          = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
	ipv4Re         = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	bracketIPRe    = regexp.MustCompile(`(?i)\[[0-9a-f:.]+(?:%[a-z0-9_.-]+)?\]`)
	ipTokenRe      = regexp.MustCompile(`(?i)[0-9a-f:.]+(?:%[a-z0-9_.-]+)?`)
	emailRe        = regexp.MustCompile(`\b[^\s@]+@[^\s@]+\.[^\s@]+\b`)
	uuidRe         = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	domainRe       = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+[a-z]{2,}\b`)
	tokenRe        = regexp.MustCompile(`\b[A-Za-z0-9+/_-]{32,}={0,2}\b`)
	spaceRe        = regexp.MustCompile(`\s+`)
	secretAssignRe = regexp.MustCompile(
		`(?i)(^|[^A-Za-z0-9])(password|passwd|pwd|passphrase|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie|credential)` +
			`(\s*(?:[:=]|\bis\b)\s*)(?:(?:bearer|basic)\s+)?([^\s,;"'<>]+)`)
	secretWordRe = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(password|passwd|pwd|passphrase|secret)\s+([^\s,;"'<>]+)`)
)

// SanitizeMessage removes things that could identify a person or a private setup from
// an error message before it is sent. It keeps enough text to debug the category.
func SanitizeMessage(s string) string {
	s = RedactMessage(s)
	if len(s) > 200 {
		cut := 200
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

// RedactMessage removes identifying values without the telemetry length limit.
func RedactMessage(s string) string {
	if strings.ContainsAny(s, "\"'`") {
		s = redactQuoted(s)
	}
	if strings.Contains(s, "://") {
		s = urlRe.ReplaceAllString(s, "<url>")
	}
	if strings.Contains(s, ":\\") || strings.Contains(s, ":/") || strings.Contains(s, `\\`) {
		s = redactWindowsPaths(s)
	}
	if strings.IndexByte(s, '/') >= 0 {
		s = redactUnixPaths(s)
	}
	if len(s) >= 36 && strings.IndexByte(s, '-') >= 0 {
		s = uuidRe.ReplaceAllString(s, "<id>")
	}
	if strings.IndexByte(s, '@') >= 0 {
		s = emailRe.ReplaceAllString(s, "<email>")
	}
	if strings.IndexByte(s, ':') >= 0 {
		s = redactIPv6(s)
	}
	if strings.IndexByte(s, '.') >= 0 {
		s = ipv4Re.ReplaceAllString(s, "<ip>")
		s = domainRe.ReplaceAllString(s, "<domain>")
	}
	if len(s) >= 32 {
		s = tokenRe.ReplaceAllString(s, "<token>")
	}
	if strings.ContainsAny(s, "=: ") {
		s = redactCredentials(s)
	}
	if needsSpaceCollapse(s) {
		s = spaceRe.ReplaceAllString(s, " ")
	}
	s = strings.TrimSpace(s)
	return s
}

// redactQuoted removes any quoted text, including Go %q escaped quotes and single-
// quoted names. An apostrophe inside a word is not treated as an opening quote.
func redactQuoted(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c == '"' || c == '`' || c == '\'' {
			if c == '\'' && i > 0 && isWordByte(s[i-1]) {
				i++
				continue
			}
			if end := quotedEnd(s, i, c); end > i {
				b.WriteString(s[last:i])
				b.WriteString("<str>")
				last = end
				i = end
				continue
			}
		}
		i++
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func quotedEnd(s string, open int, quote byte) int {
	for j := open + 1; j < len(s); j++ {
		c := s[j]
		if quote != '`' && c == '\\' {
			j++
			continue
		}
		if c == quote {
			return j + 1
		}
		if c == '\n' || c == '\r' {
			return 0
		}
	}
	return 0
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isPathDelimiter(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '(', '[', '{', '=', ':', ',', ';', '.', '\\':
		return true
	}
	return false
}

func redactWindowsPaths(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); i++ {
		prefix := 0
		switch {
		case isDrivePathStart(s, i):
			prefix = 3
		case isUNCPathStart(s, i):
			prefix = 2
		default:
			continue
		}
		end := scanPathEnd(s, i, true)
		if end <= i+prefix {
			continue
		}
		b.WriteString(s[last:i])
		b.WriteString("<path>")
		last = end
		i = end - 1
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func isDrivePathStart(s string, i int) bool {
	if i+2 >= len(s) || !isASCIILetter(s[i]) || s[i+1] != ':' || (s[i+2] != '\\' && s[i+2] != '/') {
		return false
	}
	return i == 0 || isPathDelimiter(s[i-1])
}

// isUNCPathStart recognizes \\server\share and extended/device prefixes such as
// \\?\C:\... or \\.\C:\...
func isUNCPathStart(s string, i int) bool {
	if i+2 >= len(s) || s[i] != '\\' || s[i+1] != '\\' {
		return false
	}
	if i > 0 && !isPathDelimiter(s[i-1]) {
		return false
	}
	switch s[i+2] {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', '<', '>', '|':
		return false
	}
	return true
}

func redactUnixPaths(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '/' {
			continue
		}
		if i > 0 && !isPathDelimiter(s[i-1]) {
			continue
		}
		if i+1 >= len(s) || s[i+1] == '/' || isPathTerminator(s[i+1]) {
			continue
		}
		end := scanPathEnd(s, i, false)
		if end <= i+1 {
			continue
		}
		b.WriteString(s[last:i])
		b.WriteString("<path>")
		last = end
		i = end - 1
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func isASCIILetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isPathTerminator(c byte) bool {
	switch c {
	case '\r', '\n', '\t', ' ', '"', '\'', '`', '<', '>', '|', ':':
		return true
	}
	return false
}

// scanPathEnd returns the end of a path that may contain spaces inside a segment.
// A space is kept only when the rest of the path has another separator or the path
// ends at a colon (as Go file errors spell it); trailing prose is left intact.
func scanPathEnd(s string, start int, windows bool) int {
	lastSegHasDot := false
	i := start
	for i < len(s) {
		c := s[i]
		if c == ':' {
			if windows && isWindowsDriveColon(s, start, i) {
				i++
				continue
			}
			break
		}
		if c == '\r' || c == '\n' || c == '\t' || c == '"' || c == '\'' || c == '`' || c == '<' || c == '>' || c == '|' {
			break
		}
		if c == '/' || (windows && c == '\\') {
			lastSegHasDot = false
			i++
			continue
		}
		if c == ' ' {
			if !includePathSpace(s, i, windows, lastSegHasDot) {
				break
			}
			i++
			continue
		}
		if c == '.' {
			lastSegHasDot = true
		}
		i++
	}
	// Do not leave a trailing space as part of a path.
	for i > start && s[i-1] == ' ' {
		i--
	}
	return i
}

func isWindowsDriveColon(s string, start, colon int) bool {
	if colon == start+1 && isASCIILetter(s[start]) {
		return true
	}
	if colon == start+5 && colon > 0 && isASCIILetter(s[colon-1]) {
		prefix := s[start:colon]
		return prefix == `\\?\C` || prefix == `\\.\C`
	}
	return false
}

func includePathSpace(s string, space int, windows, lastSegHasDot bool) bool {
	if lastSegHasDot {
		return false
	}
	for i := space + 1; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c == ':' {
			return true
		}
		if c == '\r' || c == '\n' || c == '"' || c == '\'' || c == '`' || c == '<' || c == '>' || c == '|' {
			return false
		}
		if c == '/' || (windows && c == '\\') {
			return true
		}
	}
	return false
}

// redactIPv6 removes bracketed and compressed IPv6 addresses (including ::1,
// fd00::1:443 and zones) while leaving ordinary colon-separated text alone.
func redactIPv6(s string) string {
	s = bracketIPRe.ReplaceAllStringFunc(s, func(m string) string {
		if validIPv6Addr(m[1 : len(m)-1]) {
			return "<ip>"
		}
		return m
	})
	var b strings.Builder
	last := 0
	for _, loc := range ipTokenRe.FindAllStringIndex(s, -1) {
		tok := s[loc[0]:loc[1]]
		if strings.Count(tok, ":") < 2 {
			continue
		}
		prefix, candidate, suffix := validIPv6Part(tok)
		if candidate == "" {
			continue
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(prefix)
		b.WriteString("<ip>")
		b.WriteString(suffix)
		last = loc[1]
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// validIPv6Addr accepts an optional zone identifier such as %eth0 or %wlan0,
// strips it before parsing, and validates the zone's characters itself.
func validIPv6Addr(s string) bool {
	if i := strings.IndexByte(s, '%'); i >= 0 {
		if i == 0 || i == len(s)-1 || strings.IndexByte(s[i+1:], '%') >= 0 {
			return false
		}
		for j := i + 1; j < len(s); j++ {
			c := s[j]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '.' || c == '-') {
				return false
			}
		}
		s = s[:i]
	}
	_, err := netip.ParseAddr(s)
	return err == nil
}

func validIPv6Part(tok string) (prefix, candidate, suffix string) {
	if validIPv6Addr(tok) {
		return "", tok, ""
	}
	for l := 1; l < len(tok); l++ {
		if tok[l-1] != ':' && tok[l-1] != '.' {
			break
		}
		if validIPv6Addr(tok[l:]) {
			return tok[:l], tok[l:], ""
		}
	}
	for r := len(tok) - 1; r > 0; r-- {
		if tok[r] != ':' && tok[r] != '.' {
			break
		}
		if validIPv6Addr(tok[:r]) {
			return "", tok[:r], tok[r:]
		}
	}
	return "", "", ""
}

var secretValueStopwords = map[string]bool{
	"is": true, "was": true, "are": true, "were": true, "be": true, "been": true,
	"not": true, "no": true, "invalid": true, "missing": true, "expired": true,
	"required": true, "rejected": true, "denied": true, "empty": true, "in": true,
	"on": true, "at": true, "for": true, "from": true, "to": true, "with": true,
	"without": true, "error": true, "failed": true, "failure": true, "unknown": true,
	"malformed": true, "bad": true, "too": true, "already": true, "used": true,
	"found": true, "none": true, "set": true, "cleared": true, "configured": true,
	"enabled": true, "disabled": true, "supported": true, "allowed": true,
	"present": true, "absent": true, "must": true, "cannot": true, "file": true,
	"files": true, "key": true, "keys": true, "value": true, "values": true,
}

func redactCredentials(s string) string {
	s = secretAssignRe.ReplaceAllString(s, "${1}${2}${3}<redacted>")
	var b strings.Builder
	last := 0
	for _, m := range secretWordRe.FindAllStringSubmatchIndex(s, -1) {
		val := s[m[4]:m[5]]
		if val == "=" || val == ":" || secretValueStopwords[strings.ToLower(val)] {
			continue
		}
		b.WriteString(s[last:m[4]])
		b.WriteString("<redacted>")
		last = m[5]
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func needsSpaceCollapse(s string) bool {
	prevSpace := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' {
			if prevSpace {
				return true
			}
			prevSpace = true
			continue
		}
		if c == '\t' || c == '\n' || c == '\r' || c == '\f' {
			return true
		}
		prevSpace = false
	}
	return false
}

// Fingerprint groups repeated errors without keeping their text.
func Fingerprint(s string) string {
	return fingerprintSanitized(SanitizeMessage(s))
}

func fingerprintSanitized(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:6])
}

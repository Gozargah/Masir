package diagnostics

import "regexp"

// ownTags are the tags Masir gives in Xray's configuration. They name no server of the
// person's, and which of them a message is about matters.
const ownTags = `direct|block|proxy|dns-out|api|masir-proxy|tun-in|sub-[0-9a-f]{16}-[0-9a-f]+`

var ownTag = regexp.MustCompile(`^(?:` + ownTags + `)$`)

// unquoted are the messages that name a server without quoting it, which Redact can't tell
// from the sentence: what comes before the name, the name, and what comes after. A name can
// hold anything, so it is taken to reach as far as it can. That may cost a cause in the
// middle, but never leaves a part of a name.
var unquoted = []*regexp.Regexp{
	regexp.MustCompile(`(?s)(pinned config )(.+)(: )`),
	regexp.MustCompile(`(?s)(bound config with tag )(` + ownTags + `|.+)( > )`),
	// What Xray logs about an outbound names it by its tag: the one the person gave it, or
	// the provider, whose tags are often the names of its servers.
	regexp.MustCompile(`(?s)(taking detour \[)(` + ownTags + `|.+)(\] for \[)`),
	regexp.MustCompile(`(?s)(fallback to \[)(` + ownTags + `|.+)(\], due to )`),
	regexp.MustCompile(`(?s)(non existing outTag: )(.+)()`),
	regexp.MustCompile(`(?s)(the outbound )(.+)( is (?:alive|dead):)`),
	regexp.MustCompile(`(?s)(no outbound matches subjectSelector )(.+)()`),
	regexp.MustCompile(`(?s)(app/observatory/burst: checking )(.+)()`),
	regexp.MustCompile(`(?s)(error ping \S+ with )(.+)(: )`),
}

// RedactToShare is Redact for text that is made to leave the device: it also takes out the
// names that messages, from this daemon or an older one, hold without quotes.
func RedactToShare(detail string) string {
	for _, re := range unquoted {
		detail = re.ReplaceAllStringFunc(detail, func(m string) string {
			part := re.FindStringSubmatch(m)
			if ownTag.MatchString(part[2]) {
				return m
			}
			return part[1] + "<name>" + part[3]
		})
	}
	return Redact(detail)
}

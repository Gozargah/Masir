package diagnostics

import "regexp"

// ownTags are the tags Masir gives in Xray's configuration. They name no server of the
// person's, and which of them a message is about matters.
const ownTags = `direct|block|proxy|dns-out|api|masir-proxy|tun-in|sub-[0-9a-f]{16}-[0-9a-f]+`

// cause is how the next error of Xray's begins: with the package that made it. A bare arrow
// can be part of a name.
const cause = ` > (?:app|common|core|infra|main|proxy|transport)(?:/\w+)*: `

var ownTag = regexp.MustCompile(`^(?:` + ownTags + `)$`)

// unquoted are the messages that name a server without quoting it, which Redact can't tell
// from the sentence: what comes before the name, the name, and what comes after. A name can
// hold anything, so it is taken to reach as far as it can. That may cost a cause in the
// middle, but never leaves a part of a name. A pattern that begins with plain text costs a
// line almost nothing, and at debug level there are many lines.
//
// Most are Xray's, which names an outbound by its tag: the one the person gave it, or the
// provider, whose tags are often the names of its servers. TestNoXrayMessageShowsATag, in
// the daemon, reads the source of the Xray in use and fails for a message they miss.
var unquoted = []*regexp.Regexp{
	regexp.MustCompile(`(?s)(pinned config )(.+)(: )`),
	regexp.MustCompile(`(?s)(bound config with tag )(?:(` + ownTags + `|.+)(` + cause + `)|.+)`),
	regexp.MustCompile(`(?s)(detour \[)(` + ownTags + `|.+)(\] for \[)`),
	regexp.MustCompile(`(?s)(fallback to \[)(` + ownTags + `|.+)(\], due to )`),
	regexp.MustCompile(`(?s)(the outbound )(.+)( is (?:alive|dead):)`),
	regexp.MustCompile(`(?s)(proxy/tun: outbound )(` + ownTags + `|.+)( does not )`),
	regexp.MustCompile(`(?s)(reverse: outbound )(` + ownTags + `|.+)( is (?:not|closing))`),
	regexp.MustCompile(`(?s)(app/router: balancer )(.+)( not found)`),
	regexp.MustCompile(`(?s)(no outbound matches subjectSelector )(.+)()`),
	regexp.MustCompile(`(?s)(app/observatory/burst: checking )(.+)()`),
	regexp.MustCompile(`(?s)(error ping \S+ with )(.+)(: )`),
	regexp.MustCompile(`(?s)(handler not found: )((?:` + ownTags + `)$|.+)()`),
	regexp.MustCompile(`(?s)(failed to (?:get handler: |close handler |stop listening on ))(?:(` + ownTags + `|.+)(` + cause + `)|.+)`),
	// The names of Xray's counters.
	regexp.MustCompile(`(?s)(bound>>>(?:masir-flow/)?)(` + ownTags + `|.+)(>>>traffic)`),
	regexp.MustCompile(`(?s)(user>>>)(.+)(>>>(?:traffic|online))`),
	// For a message that none of these is about: what "tag" or "tags" announces, and any tag
	// from a provider's profile, which Masir puts behind a prefix. In quotes Redact takes it.
	regexp.MustCompile(`(?s)([Tt]ags?\b[^:\[>"\n]*(?:: |\[))(` + ownTags + `|.+?)(\]?)$`),
	regexp.MustCompile(`(?s)((?:^|[^"])masir-profile/)(.+)()`),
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

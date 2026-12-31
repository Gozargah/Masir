package diagnostics

import (
	"regexp"
	"strings"
	"testing"
)

func TestRedactToShareTakesOutUnquotedNames(t *testing.T) {
	const build = "xray config: infra/conf: failed to build outbound config with tag "
	for in, want := range map[string]string{
		"compose: pinned config Home VPS: unexpected end of JSON input":              "compose: pinned config <name>: unexpected end of JSON input",
		"compose: pinned config Home: VPS (2) revision: unexpected end":              "compose: pinned config <name>: unexpected end",
		"apply config: compose: pinned config Home\nVPS: outbound \"x\": bad cipher": "apply config: compose: pinned config <name>: bad cipher",
		build + "Home > VPS: 1 > infra/conf: unknown config id: nope":                build + "<name> > infra/conf: unknown config id: nope",
		build + "masir-profile/active-0a1b/🇩🇪 Home > infra/conf: bad port":           build + "<name> > infra/conf: bad port",
		// What follows Masir's own tags stays whole; the next name still goes.
		build + "proxy > infra/conf: a > infra/conf: b":                                      build + "proxy > infra/conf: a > infra/conf: b",
		build + "sub-00000000000010ca-0123456789ab > infra/conf: c":                          build + "<token> > infra/conf: c",
		build + "proxy > infra/conf: a\n" + build + "proxy VPS > infra/conf: b":              build + "proxy > infra/conf: a\n" + build + "<name> > infra/conf: b",
		"dial tcp 198.51.100.7:443: i/o timeout, get https://provider.example/sub?token=abc": "dial tcp <ip>:443: i/o timeout, get <redacted>",
	} {
		if got := RedactToShare(in); got != want {
			t.Errorf("RedactToShare(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// What no pattern was written for: tags that a message announces, and those of a provider's
// profile. TestNoXrayMessageShowsATag, in the daemon, has the messages of the Xray in use.
func TestRedactToShareTakesOutTagsInUnknownMessages(t *testing.T) {
	for in, want := range map[string]string{
		"app/new: gave up on tag: Home VPS":                                "app/new: gave up on tag: <name>",
		"app/new: outTag in use: Home > VPS":                               "app/new: outTag in use: <name>",
		"app/new: skipped tags [Home VPS proxy]":                           "app/new: skipped tags [<name>]",
		"app/new: kept tag: proxy":                                         "app/new: kept tag: proxy",
		"app/new: lost masir-profile/active-0a1b/🇩🇪 Home VPS (2), again":   "app/new: lost masir-profile/<name>",
		"masir-profile/0123456789abcdef/0123456789ab/active-01/Home VPS":   "masir-profile/<name>",
		`xray config: outbound "masir-profile/active-0a1b/Home": bad port`: "xray config: outbound <str>: bad port",
	} {
		if got := RedactToShare(in); got != want {
			t.Errorf("RedactToShare(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// The words that names come after are in messages without one too, which a fault is found by.
func TestRedactToShareKeepsWhatNamesNothing(t *testing.T) {
	for _, msg := range []string{
		"app/proxyman/outbound: failed to process outbound traffic > proxy/vless/outbound: failed to find an available destination > common/retry: EOF",
		"app/observatory: outbound failed to relay connection > transport/internet/tls: handshake failure",
		"transport/internet: there is no outbound handler for dialerProxy",
		"app/router: balancing strategy returns empty tag > app/router: cannot find tag",
		"app/dispatcher: taking detour [direct] for [7]",
		"app/dispatcher: non existing outTag: dns-out",
		"app/router: fallback to [block], due to empty tag returned",
		"app/stats: create new counter outbound>>>proxy>>>traffic>>>uplink",
		"app/stats: create new counter outbound>>>masir-flow/direct>>>traffic>>>uplink",
		"app/proxyman/inbound: handler not found: tun-in",
		"app/proxyman/inbound: failed to close handler tun-in > app/proxyman/inbound: failed to close all resources",
	} {
		if got := RedactToShare(msg); got != msg {
			t.Errorf("RedactToShare(%q)\n got %q", msg, got)
		}
	}
}

// A person's name for a server may begin with one of Masir's own tags. The whole of it is a
// name then, in every message that prints one.
func TestRedactToShareHidesANameThatStartsLikeAnOwnTag(t *testing.T) {
	for _, name := range []string{"proxy-home", "proxy Home", "direct2", "block.example", "dns-out-of-office", "tun-in-law"} {
		for _, msg := range []string{
			"app/proxyman/outbound: handler not found: %s",
			"app/proxyman/outbound: failed to get handler: %s > app/proxyman/outbound: not found",
			"app/dispatcher: taking detour [%s] for [7]",
			"app/dispatcher: non existing outTag: %s",
			"app/router: fallback to [%s], due to empty tag returned",
			"app/stats: create new counter outbound>>>%s>>>traffic>>>uplink",
			"infra/conf: failed to build outbound config with tag %s > infra/conf: unknown protocol",
		} {
			line := strings.Replace(msg, "%s", name, 1)
			got := RedactToShare(line)
			// What Masir's own tag is spelled like may stay; what the person added may not.
			own := ownTagPrefix.FindString(name)
			if rest := strings.TrimPrefix(name, own); strings.Contains(got, rest) || strings.Contains(got, name) {
				t.Errorf("RedactToShare(%q) = %q, which shows %q", line, got, rest)
			}
		}
	}
}

var ownTagPrefix = regexp.MustCompile(`^(?:` + ownTags + `)`)

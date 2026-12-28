package diagnostics

import "testing"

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
		build + "sub-00000000000010ca-0123456789ab > c":                                      build + "<token> > c",
		build + "proxy > a\n" + build + "proxy VPS > b":                                      build + "proxy > a\n" + build + "<name> > b",
		"dial tcp 198.51.100.7:443: i/o timeout, get https://provider.example/sub?token=abc": "dial tcp <ip>:443: i/o timeout, get <redacted>",
	} {
		if got := RedactToShare(in); got != want {
			t.Errorf("RedactToShare(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

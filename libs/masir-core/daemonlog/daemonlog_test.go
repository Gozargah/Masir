package daemonlog

import (
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestWindowCountsAndBounds(t *testing.T) {
	w := NewWindow(2)
	a := Key(&pb.LogEntry{TimestampMs: 1, Level: "error", Message: "same"})
	if a != Key(&pb.LogEntry{TimestampMs: 1, Level: "error", Message: "[daemon] same"}) {
		t.Fatal("component prefix changed the daemon identity")
	}
	w.Add(a)
	w.Add(a)
	if w.Count(a) != 2 {
		t.Fatalf("count = %d", w.Count(a))
	}
	b := Key(&pb.LogEntry{TimestampMs: 2, Level: "error", Message: "other"})
	c := Key(&pb.LogEntry{TimestampMs: 3, Level: "error", Message: "third"})
	w.Add(b)
	w.Add(c)
	if w.Count(a) != 0 || w.Count(b) != 1 || w.Count(c) != 1 {
		t.Fatalf("bounded counts: a=%d b=%d c=%d", w.Count(a), w.Count(b), w.Count(c))
	}
}

func TestCleanDropsControlSequences(t *testing.T) {
	got := Clean("\x1b[31mfirst\x1b[0m\nsecond\x00\x07\x1b]0;title\x07")
	if strings.ContainsAny(got, "\x00\x07\x1b") {
		t.Fatalf("control bytes survived: %q", got)
	}
	if strings.Split(got, "\n")[0] != "first" || !strings.Contains(got, "second") {
		t.Fatalf("message = %q", got)
	}
	if got := Clean("SetFallback: rpc error: code = FailedPrecondition desc = select a config"); got != "SetFallback: select a config" {
		t.Errorf("got %q", got)
	}
}

// The messages are what the daemon and Xray write to the log.
func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"xray started (tunnel)":                                  "xray started (tunnel)",
		"masir turned on in 412 ms":                              "masir turned on in 412 ms",
		"proxy set to 🇩🇪 Home server":                            "proxy set to <name>",
		"server deleted: Ali's VPS\nsecond line":                 "server deleted: <name>",
		"subscription altered: marzban":                          "subscription altered: <name>",
		"tunneling request to tcp:www.google.com:443 via a.test": "tunneling request to tcp:<domain>:443 via <domain>",
		"dial tcp 198.51.100.7:443: i/o timeout":                 "dial tcp <ip>:443: i/o timeout",
		"dial tcp [2001:db8::7]:443: refused":                    "dial tcp <ip>:443: refused",
		"open /Users/someone/.config/masir/x: denied":            "open <path>: denied",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every message of the daemon, or of the Xray it runs, that holds a name without quotes. The
// name has what the messages themselves use: spaces, colons, brackets and arrows.
func TestRedactTakesOutUnquotedNames(t *testing.T) {
	const name = "Ali: Home VPS (2 configs) > x"
	const profile = "masir-profile/active-0a1b/" + name
	for in, want := range map[string]string{
		"proxy set to " + name:                             "proxy set to <name>",
		"server duplicated: " + name:                       "server duplicated: <name>",
		"server changed: " + name:                          "server changed: <name>",
		"server deleted: " + name:                          "server deleted: <name>",
		"outbound added: " + name:                          "outbound added: <name>",
		"outbound altered: " + name:                        "outbound altered: <name>",
		"outbound removed: " + name:                        "outbound removed: <name>",
		"subscription altered: " + name:                    "subscription altered: <name>",
		"subscription added: " + name + " (12 configs)":    "subscription added: <name> (12 configs)",
		"subscription " + name + " refreshed (1 configs)":  "subscription <name> refreshed (1 configs)",
		"subscription added: Home\nVPS (0 configs)":        "subscription added: <name> (0 configs)",
		"subscription " + name + ": provider returned 403": "subscription <name>: provider returned 403",
		"subscription added: " + name + ": i/o timeout":    "subscription added: <name>",
		"subscription removed: 0123456789abcdef":           "subscription removed: <name>",
		`active config "Ali \"Home\" is no longer in" is no longer in ` + name + "; it keeps running":                     "active config <str> is no longer in <name>; it keeps running",
		`active config "` + name + `" updated from subscription`:                                                          "active config <str> updated from subscription",
		`active config "` + name + `" changed upstream; switched to its new settings`:                                     "active config <str> changed upstream; switched to its new settings",
		"Apply configuration: compose: pinned config " + name + ": bad outbound":                                          "Apply configuration: compose: pinned config <name>: bad outbound",
		"apply config: compose: pinned config " + name + ": bad outbound":                                                 "apply config: compose: pinned config <name>: bad outbound",
		"SetPower: xray config: infra/conf: failed to build outbound config with tag " + name + " > infra/conf: bad port": "SetPower: xray config: infra/conf: failed to build outbound config with tag <name> > infra/conf: bad port",

		// Xray names servers by their tags, which a provider's profile brings along.
		"[7] app/dispatcher: taking detour [" + name + "] for [tcp:www.example.com:443]":                                                               "[7] app/dispatcher: taking detour [<name>] for [tcp:<domain>:443]",
		"[7] app/dispatcher: Hit route rule: [ads] so taking detour [" + profile + "] for [tcp:198.51.100.7:1]":                                        "[7] app/dispatcher: Hit route rule: [ads] so taking detour [<name>] for [tcp:<ip>:1]",
		"[7] app/dispatcher: Hit route rule: [ads] so taking detour [direct] for [udp:198.51.100.7:53]":                                                "[7] app/dispatcher: Hit route rule: [ads] so taking detour [direct] for [udp:<ip>:53]",
		"[7] app/dispatcher: non existing outTag: " + name:                                                                                             "[7] app/dispatcher: non existing outTag: <name>",
		"app/router: fallback to [" + profile + "], due to empty tag returned":                                                                         "app/router: fallback to [<name>], due to empty tag returned",
		"app/router: fallback to [proxy], due to empty tag returned":                                                                                   "app/router: fallback to [proxy], due to empty tag returned",
		"app/observatory: the outbound " + profile + " is alive:0.12":                                                                                  "app/observatory: the outbound <name> is alive:0.12",
		"app/observatory: the outbound " + profile + " is dead: GET request failed:EOF":                                                                "app/observatory: the outbound <name> is dead: GET request failed:EOF",
		"app/observatory: no outbound matches subjectSelector [" + profile + "]":                                                                       "app/observatory: no outbound matches subjectSelector <name>",
		"app/observatory/burst: checking " + profile:                                                                                                   "app/observatory/burst: checking <name>",
		"app/observatory/burst: error ping https://probe.example/204 with " + profile + `: Get "https://probe.example/204": context deadline exceeded`: "app/observatory/burst: error ping <redacted> with <name>: context deadline exceeded",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// What names nothing stays as it is: it is what the log is read for.
func TestRedactKeepsTheRest(t *testing.T) {
	for _, msg := range []string{
		"xray started (tun)", "imported 3 server(s)", "settings updated", "tun enabled: true", "fallback set to proxy",
		"config applied after earlier failure", "rule added: ads", "rules disabled for the geo update: ads, video",
		"started without 1 rule(s) the geo data can't build: ads", "update started: geo data", "refreshing geo data",
		"analytics delivery: 2 failed sends, 0 dropped queued events", "app/observatory/burst: network is down",
	} {
		if got := Redact(msg); got != msg {
			t.Errorf("Redact(%q) = %q", msg, got)
		}
	}
}

// A sequence in the middle of a secret must not split it into parts redaction misses.
func TestRedactSeesThroughEscapes(t *testing.T) {
	for _, in := range []string{
		"password=hun\x1b[0mter2-and-more",
		"get \x1b[4mhttps\x1b[0m://provider.example/sub?tok\x1b[1men=s3cret",
	} {
		got := Redact(in)
		for _, secret := range []string{"hun", "ter2", "provider", "s3cret", "\x1b"} {
			if strings.Contains(got, secret) {
				t.Errorf("Redact(%q) = %q, which holds %q", in, got, secret)
			}
		}
	}
}

func BenchmarkRedact(b *testing.B) {
	const msg = `[1234567] app/proxyman/outbound: failed to process outbound traffic > proxy/vless/outbound: failed to find an available destination > common/retry: [dial tcp 198.51.100.7:443: i/o timeout] > "https://provider.example/sub?token=s3cret"`
	for b.Loop() {
		Redact(msg)
	}
}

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

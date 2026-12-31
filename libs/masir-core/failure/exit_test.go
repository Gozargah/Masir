package failure

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestExitHopHints(t *testing.T) {
	for msg, want := range map[string]string{
		"turn masir on first: a WARP device is registered through your server, never directly": "Connect first.",
		"the exit hop doesn't work with this server: its config has no proxy server in it":     "This config has no server",
		"the exit hop was turned off while the WARP device was being registered":               "The exit hop was turned off while",
		"Masir couldn't bring the exit hop back":                                               "WARP didn't come back after",
		"the exit hop was turned on during the latency test":                                   "WARP was turned on during the test. Test again",
		"the server answers, but WARP behind it doesn't":                                       "Your server works, but WARP doesn't answer",
		"the saved WARP device can't be read: it is a WireGuard device":                        "The saved WARP device is damaged. Get a new one",
		"register with WARP: Cloudflare refused with status 403":                               "Cloudflare refused",
		"register with WARP: Cloudflare didn't answer through the server in time":              "Cloudflare didn't answer",
		"register with WARP: no answer from Cloudflare through the server: tls handshake":      "Cloudflare couldn't be reached",
		"register with WARP: Cloudflare's answer isn't one Masir understands: no peer":         "Masir couldn't read",
	} {
		if got := Hint(status.Error(codes.Unavailable, msg), "x"); !strings.HasPrefix(got, want) {
			t.Errorf("%q reads %q, want %q", msg, got, want)
		}
	}
	if got := ExitHop("something new from 192.0.2.1"); strings.Contains(got, "192") || got == "" {
		t.Errorf("an unknown error reads %q", got)
	}
}

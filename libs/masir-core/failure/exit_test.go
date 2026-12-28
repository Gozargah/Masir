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
		"the exit hop doesn't work with this server: it is an HTTP proxy, which can't carry":   "An HTTP proxy can't carry WARP.",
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

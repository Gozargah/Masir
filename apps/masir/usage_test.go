package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestUsageErrorsSayWhatToDo(t *testing.T) {
	old := exitStatus
	t.Cleanup(func() { exitStatus = old })
	for _, tc := range []struct{ typed, want string }{
		{"conect", "masir connect"},
		{"sub ad", "masir sub add"},
		{"daemon rstart", "masir daemon restart"},
		{"daemon reboot", "`masir daemon` has no command \"reboot\""},
		{"rules nonsense", "masir rules --help"},
		{"status now", "takes no arguments"},
		{"mode banana", "proxy, direct"},
		{"settings get", "needs <key>"},
		{"settings set mixedPort", "needs <key> <value...>"},
		{"settings get a b", "takes only <key>"},
		{"status --jsn", "masir status --help"},
	} {
		t.Run(tc.typed, func(t *testing.T) {
			var err error
			out := printed(t, func() { err = executeCLI(context.Background(), strings.Fields(tc.typed)) })
			if err == nil {
				t.Error("a mistake must not succeed")
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("want %q in:\n%s", tc.want, out)
			}
			if strings.Contains(out, "arg(s)") {
				t.Errorf("cobra's own words are shown:\n%s", out)
			}
		})
	}
}

func TestMasirsOwnMessagesAreShownAsTheyAre(t *testing.T) {
	if msg, _ := describe(validateURL("notaurl")); msg != "enter an http:// or https:// URL" {
		t.Errorf("got %q", msg)
	}
	// A system error may quote a subscription's address, and with it its secret.
	raw := errors.New(`Get "https://example.com/token": dial tcp: refused`)
	if msg, _ := describe(raw); strings.Contains(msg, "token") {
		t.Errorf("an address leaked: %q", msg)
	}
	if msg, _ := describe(fmt.Errorf("fetch: %w: %v", fail("the provider refused"), raw)); strings.Contains(msg, "token") {
		t.Errorf("an address leaked through a wrapped message: %q", msg)
	}
}

func TestStartSentence(t *testing.T) {
	for in, want := range map[string]string{
		"a port is 1-65535":       "A port is 1-65535",
		`ip "1.2": not an IP`:     `IP "1.2": not an IP`,
		"masir isn't installed":   "masir isn't installed",
		"allowLan is on or off":   "allowLan is on or off",
		"--level is debug":        "--level is debug",
		"`masir sub` has no such": "`masir sub` has no such",
		"":                        "",
	} {
		if got := startSentence(in); got != want {
			t.Errorf("startSentence(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRateLimitIsNotASubscriptionProblem(t *testing.T) {
	if !rateLimited(status.Error(codes.Unavailable, "GitHub rate limit reached; try again later")) || rateLimited(errors.New("bad gateway")) {
		t.Error("a rate limit isn't recognized")
	}
}

func TestLogsDropTheRPCPrefix(t *testing.T) {
	if got := cleanLogMessage("SetFallback: rpc error: code = FailedPrecondition desc = select a config"); got != "SetFallback: select a config" {
		t.Errorf("got %q", got)
	}
}

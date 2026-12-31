package failure

import (
	"errors"
	"strings"
)

// exitHints are the daemon's words about the exit hop, each with what to tell the person.
// The first that matches wins.
var exitHints = []struct{ daemon, hint string }{
	{"select a server before turning the exit hop on", "select a server before turning the exit hop on"},
	{"select a server first: a warp device", "select a server first. A WARP device is registered through it"},
	{"turn masir on first: a warp device", "connect first. A WARP device is registered through your server, never directly"},
	{"its config has no proxy server", "this config has no server for WARP to go through. Select another one, or turn the exit hop off"},
	{"turned off while the warp device was being registered", "the exit hop was turned off while the WARP device was being registered. Turn it on again if you want it"},
	{"turned on during the latency test", "WARP was turned on during the test. Test again"},
	{"already being registered", "a WARP device is already being registered"},
	{"save the warp device", "Masir couldn't save the WARP device. Check disk space and permissions"},
	{"cloudflare is refusing new devices", "Cloudflare isn't taking new devices from this server right now. Try later, or through another server"},
	{"cloudflare refused with status", "Cloudflare refused to register a WARP device. Try later, or through another server"},
	{"cloudflare didn't answer through the server", "Cloudflare didn't answer through your server. Try again, or through another server"},
	{"no answer from cloudflare through the server", "Cloudflare couldn't be reached through your server. Try again, or through another server"},
	{"register with warp", "Masir couldn't read Cloudflare's answer. Try again later, or update Masir"},
	{"the selected server doesn't answer", "your server doesn't answer. Try another one"},
	{"but warp behind it doesn't", "your server works, but WARP doesn't answer behind it. Try another server, or get a new WARP device"},
	{"couldn't bring the exit hop back", "WARP didn't come back after a change that failed. Select another server, or turn the exit hop off"},
	{"but not as warp", "Cloudflare answers, but not as WARP. Get a new WARP device"},
	{"no warp device is registered", "the WARP device is missing. Get a new one"},
	{"saved warp device can't be read", "the saved WARP device is damaged. Get a new one"},
}

// NotTested starts the reason in a latency result of a server that wasn't tested. It is no
// failure of the server.
const NotTested = "not tested"

func exitHint(msg string) string {
	for _, h := range exitHints {
		if strings.Contains(msg, h.daemon) {
			return h.hint
		}
	}
	return ""
}

// IsExitHop reports an error about the exit hop, which Hint already explains in full.
func IsExitHop(err error) bool { return exitHint(strings.ToLower(err.Error())) != "" }

// ExitHop explains the error in the status of the exit hop.
func ExitHop(msg string) string {
	return Hint(errors.New(msg), "WARP doesn't work right now. Run masir logs for details")
}

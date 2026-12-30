package doctor

import "strings"

// Client is the program that asks for the checks. The checks are the same for
// both; what they call things, and what they suggest, is not: the command line
// answers with commands, and the app with what the app itself can do.
type Client int

const (
	CLI Client = iota
	App
)

// words picks the text for the program that asked.
func (e Env) words(cli, app string) string {
	if e.Client == App {
		return app
	}
	return cli
}

// appTitles are the names the app gives the checks, in the words its own pages use.
var appTitles = map[string]string{
	"daemon":          "Background Service",
	"versions":        "Versions",
	"daemon-error":    "Last Error",
	"xray":            "Xray",
	"proxy-port":      "Proxy Port",
	"proxy-reach":     "Proxy Connection",
	"tunnel":          "Tunnel",
	"dns":             "DNS",
	"local-dns":       "Tunnel DNS",
	"tailscale-dns":   "Tailscale DNS",
	"routing":         "Rules",
	"selinux-label":   "SELinux Label",
	"selinux-denials": "SELinux Denials",
	"xray-restarts":   "Xray Restarts",
	"default-route":   "Default Route",
	"ipv6-path":       "IPv6",
	"packet-size":     "Packet Size",
	"inbound":         "Incoming Connections",
	"leftover":        "Leftovers",
	"system-resolver": "System DNS",
}

// ChecksFor returns this platform's checks, titled for the program that shows them.
func ChecksFor(client Client) []Check {
	checks := Checks()
	if client != App {
		return checks
	}
	for i := range checks {
		if title := appTitles[checks[i].ID]; title != "" {
			checks[i].Title = title
		}
	}
	return checks
}

// Present returns the checks that have something to look at on this device: all
// but those about a program that doesn't run here. It asks the system.
func Present(checks []Check) []Check {
	var present []Check
	for _, c := range checks {
		if c.Present == nil || c.Present() {
			present = append(present, c)
		}
	}
	return present
}

// OwnNames are the file and the hosts that the checks name in what they write. They say
// nothing about the person, but redaction takes them for private domains.
var OwnNames = []string{"routing.json", "www.gstatic.com", dnsProbeHost}

// Commands returns the terminal commands a fix names, in order and without
// repeats. A fix quotes them in backticks; a quoted single word is a name, not
// a command to run.
func Commands(fix string) []string {
	var commands []string
	seen := map[string]bool{}
	parts := strings.Split(fix, "`")
	// An unclosed quote leaves an even number of parts; its tail is prose.
	for i := 1; i < len(parts)-1; i += 2 {
		if c := strings.TrimSpace(parts[i]); strings.Contains(c, " ") && !seen[c] {
			seen[c] = true
			commands = append(commands, c)
		}
	}
	return commands
}

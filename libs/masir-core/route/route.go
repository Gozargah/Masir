// Package route reads the answer of TestRouting: which rule decides where a destination
// goes, and through which server. The daemon builds its routes with the same names.
package route

import (
	"strings"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The inbounds an app's traffic arrives on.
const (
	ProxyInbound = "masir-proxy"
	TunInbound   = "tun-in"
)

// The rules Masir adds around the person's, whose names can't start with "masir-".
const (
	DNSBootstrap = "masir-dns-bootstrap" // looks up the names of proxy servers
	DNSHijack    = "masir-dns-hijack"    // answers the lookups of apps
	AntiLoop     = "masir-anti-loop"     // Masir's own connections
	DNSUpstream  = "masir-dns-upstream"  // asks the DNS over HTTPS server
	LANBypass    = "masir-lan-bypass"    // private addresses, after the person's rules
	ProxyDefault = "masir-proxy-default-route"
	Default      = "masir-default-route"
)

// Decider is what decided where a destination goes.
type Decider int

const (
	Unnamed   Decider = iota // an older daemon, or the rules changed during the test
	UserRule                 // the person's rule RuleTag names
	ByMode                   // no rule matched: Tunnel or Direct mode
	ByProxy                  // no rule matched: what comes in on the proxy port uses the server
	BuiltIn                  // one of Masir's own rules
	Undecided                // nothing matched at all, not even a default
)

// DecidedBy reads who decided out of an answer.
func DecidedBy(res *pb.TestRoutingResponse) Decider {
	switch tag := res.GetRuleTag(); {
	case !res.GetMatched():
		return Undecided
	case tag == "":
		return Unnamed
	case res.GetMatchedUserRule():
		return UserRule
	case tag == Default:
		return ByMode
	case tag == ProxyDefault:
		return ByProxy
	default:
		return BuiltIn
	}
}

// Reason says why Masir's own rule tag decides, as the rest of a sentence, or is empty for
// one there is nothing to say about.
func Reason(tag string) string {
	switch tag {
	case DNSHijack:
		return "Masir answers DNS lookups itself"
	case DNSUpstream:
		return "this is the DNS server Masir uses itself"
	case LANBypass:
		return "no rule matches, and local network addresses go direct"
	}
	return ""
}

// Inbound is where an app's traffic arrives while st holds. The route of a destination
// that no rule matches depends on it: the routing mode decides for the tunnel, and what
// reaches the proxy port goes through the server in either mode.
func Inbound(st *pb.Status) string {
	switch {
	case st.GetTunRunning():
		return TunInbound
	case st.GetProxyRunning():
		return ProxyInbound
	default:
		return ""
	}
}

// Server reads the server out of an outbound's tag. A server with routes of its own has
// several outbounds, and member is the one it picked, by the name its provider gave it. ok
// is false for the other outbounds, "proxy" (the selected server) among them.
func Server(tag string) (sub, cfg, member string, ok bool) {
	if own, scoped := strings.CutPrefix(tag, "masir-profile/"); scoped {
		parts := strings.SplitN(own, "/", 4) // sub, config, revision, outbound
		if len(parts) < 3 || parts[0] == "" || parts[1] == "" {
			return "", "", "", false
		}
		if len(parts) == 4 {
			member = parts[3]
		}
		return parts[0], parts[1], member, true
	}
	if pinned, one := strings.CutPrefix(tag, "sub-"); one {
		sub, cfg, ok = strings.Cut(pinned, "-")
		return sub, cfg, "", ok && sub != "" && cfg != ""
	}
	return "", "", "", false
}

// Package compose builds the full Xray config from masird's state. DNS is
// captured inside Xray through Masir's loopback resolver and TUN endpoint, and
// fallback is the last routing rule, pointing at a balancer the daemon can
// retarget without a rewrite.
package compose

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/route"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/localdns"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

const (
	ProxyInboundTag = route.ProxyInbound
	TunInboundTag   = route.TunInbound
	proxyTag        = "proxy"

	// FallbackBalancer is the balancer the catch-all rule points at. Its selector names
	// the outbound the fallback currently takes, and the daemon switches modes by
	// overriding that target: one atomic call, so no rule or TUN has to be rebuilt.
	FallbackBalancer = "masir-fallback"
)

// privateRanges stands in for geoip:private so the config builds without geoip.dat.
var privateRanges = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/4", "255.255.255.255/32",
	"::1/128", "fc00::/7", "fe80::/10", "ff00::/8",
}

type Input struct {
	State                store.State
	Proxy                bool            // the mixed proxy inbound
	Tun                  bool            // the TUN inbound
	TunName              string          // interface name; empty lets Xray pick
	NoIPv6               bool            // the TUN can't have an IPv6 address, see NoIPv6
	LogDir               string          // where Xray writes its error log; empty keeps it on stdout
	Active               json.RawMessage // the selected config's outbound; nil when nothing is selected
	ActiveProfile        *subs.OutboundProfile
	ActiveID             string // empty for callers that do not persist a selected config
	ActiveSubscriptionID string
	// Skip names rules left out of this config without being disabled: the daemon
	// suspends one it can't verify (see server.gate), and brings it back once it can.
	Skip map[string]bool
	// Resolve finds a pinned config, following it by name when its ID changed upstream.
	Resolve func(store.Target) (subs.Config, bool)
}

// ResolvedRule says where a user rule's traffic actually goes.
type ResolvedRule struct {
	Rule        store.Rule
	OutboundTag string
	FellBack    bool // the target couldn't be used, so OutboundTag is the fallback
}

func (r *ResolvedRule) setTarget(t profileTarget) {
	r.OutboundTag = t.tag
}

type Output struct {
	Config []byte
	Rules  []ResolvedRule
}

func profileDigest(p *subs.OutboundProfile) (string, error) {
	revision, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(revision)
	return fmt.Sprintf("%x", digest[:8]), nil
}

// dnsOutbound answers the lookups that reach port 53, all through Xray's own DNS, which
// asks the DoH server through the selected one. None is sent to a plain DNS server: some
// proxy servers drop port 53, and the network could read it when no server is selected.
//
// HTTPS and SVCB, which browsers ask for beside almost every address, get an empty answer:
// they would double the requests, and the ECH keys in them hide the name that domain rules
// match. The other types (SRV, TXT, MX...) get real answers, as apps like cloudflared
// depend on them. Xray can hijack those only with patches/xray-dns-doh-queries.patch;
// without it they get an empty answer.
func dnsOutbound() obj {
	const httpsAndSVCB = "64,65"
	return obj{"tag": "dns-out", "protocol": "dns", "settings": obj{
		"rules": []obj{{"action": "return", "qType": httpsAndSVCB}, {"action": "hijack"}},
	}}
}

func Build(in Input) (Output, error) {
	st := in.State
	hasProxy := len(in.Active) > 0 || in.ActiveProfile != nil
	proxy := profileTarget{tag: "direct"}
	var graph profileGraph
	var profiles []*subs.OutboundProfile
	if hasProxy {
		proxy.tag = proxyTag
	}

	// Outbounds: built-ins, the selection, pinned configs, custom ones, then DNS plumbing.
	outbounds := []any{
		obj{"tag": "direct", "protocol": "freedom"},
		obj{"tag": "block", "protocol": "blackhole"},
	}
	serverOutbounds := []json.RawMessage{}
	if in.ActiveProfile != nil {
		profiles = append(profiles, in.ActiveProfile)
		digest, err := profileDigest(in.ActiveProfile)
		if err != nil {
			return Output{}, fmt.Errorf("selected profile revision: %w", err)
		}
		var members []json.RawMessage
		namespace := "masir-profile/active-" + digest
		if in.ActiveSubscriptionID != "" && in.ActiveID != "" {
			namespace = fmt.Sprintf("masir-profile/%s/%s/active-%s", in.ActiveSubscriptionID, in.ActiveID, digest)
		}
		proxy, members, err = graph.add(in.ActiveProfile, namespace)
		if err != nil {
			return Output{}, fmt.Errorf("selected config: %w", err)
		}
		for _, member := range members {
			outbounds = append(outbounds, member)
		}
		serverOutbounds = append(serverOutbounds, members...)
	} else if hasProxy {
		o, err := withTag(in.Active, proxy.tag)
		if err != nil {
			return Output{}, fmt.Errorf("selected config: %w", err)
		}
		outbounds = append(outbounds, o)
		serverOutbounds = append(serverOutbounds, in.Active)
	}

	var resolved []ResolvedRule
	pinned := map[string]profileTarget{}
	for _, r := range st.Rules {
		if !st.Settings.RulesEnabled || r.Disabled || in.Skip[r.Tag] {
			continue
		}
		rr := ResolvedRule{Rule: r}
		switch r.Target.Kind {
		case store.TargetDirect, store.TargetBlock:
			rr.OutboundTag = string(r.Target.Kind)
		case store.TargetProxy:
			rr.setTarget(proxy)
			rr.FellBack = !hasProxy
		case store.TargetOutbound:
			rr.OutboundTag = r.Target.Tag
		case store.TargetConfig:
			c, ok := subs.Config{}, false
			if in.Resolve != nil {
				c, ok = in.Resolve(r.Target)
			}
			if !ok {
				rr.setTarget(proxy)
				if r.Target.BlockIfMissing {
					rr.setTarget(profileTarget{tag: "block"})
				}
				rr.FellBack = true
				break
			}
			tag := "sub-" + r.Target.SubscriptionID + "-" + c.ID
			target, exists := pinned[tag]
			if !exists {
				if c.Profile != nil {
					profiles = append(profiles, c.Profile)
					digest, err := profileDigest(c.Profile)
					if err != nil {
						return Output{}, fmt.Errorf("pinned config %s revision: %w", c.Name, err)
					}
					namespace := fmt.Sprintf("masir-profile/%s/%s/pinned-%s", r.Target.SubscriptionID, c.ID, digest)
					balancer, members, err := graph.add(c.Profile, namespace)
					if err != nil {
						return Output{}, fmt.Errorf("pinned config %s: %w", c.Name, err)
					}
					for _, member := range members {
						outbounds = append(outbounds, member)
					}
					serverOutbounds = append(serverOutbounds, members...)
					target = balancer
				} else {
					o, err := withTag(c.Outbound, tag)
					if err != nil {
						return Output{}, fmt.Errorf("pinned config %s: %w", c.Name, err)
					}
					outbounds = append(outbounds, o)
					serverOutbounds = append(serverOutbounds, c.Outbound)
					target = profileTarget{tag: tag}
				}
				pinned[tag] = target
			}
			rr.setTarget(target)
		default:
			return Output{}, fmt.Errorf("rule %q has unknown target %q", r.Tag, r.Target.Kind)
		}
		resolved = append(resolved, rr)
	}
	for _, it := range st.Outbounds {
		outbounds = append(outbounds, it.Config)
		serverOutbounds = append(serverOutbounds, it.Config)
	}
	outbounds = append(outbounds,
		dnsOutbound(),
	)

	// Inbounds.
	var inbounds []any
	if in.Proxy {
		listen := "127.0.0.1"
		if st.Settings.AllowLAN {
			listen = "0.0.0.0"
		}
		mixed := obj{
			"tag": ProxyInboundTag, "listen": listen, "port": st.Settings.ProxyPort, "protocol": "mixed",
			"settings": obj{"auth": "noauth", "udp": true},
		}
		// Sniff when a user or provider rule can use the result.
		if len(st.Rules) > 0 || graph.sniff {
			mixed["sniffing"] = sniffing(false)
		}
		inbounds = append(inbounds, mixed)
	}
	if in.Tun {
		tunDNS := []string{localdns.Address()}
		gateways := []string{st.Settings.TunGateway}
		if st.Settings.TunGateway != "" && !in.NoIPv6 {
			// Provide an IPv6 ULA gateway prefix to match the ::/0 route and ensure
			// IPv6 traffic has a valid interface address.
			gateways = append(gateways, "fd00::1/64")
		}
		settings := obj{
			"autoOutboundsInterface": "auto",
			"dns":                    tunDNS,
			"gateway":                gateways,
			"mtu":                    1500,
		}
		if in.TunName != "" {
			settings["name"] = in.TunName
		}
		if goos != "linux" { // there the daemon owns the routes, see internal/linuxroutes
			settings["autoSystemRoutingTable"] = []string{"0.0.0.0/0", "::/0"}
		}
		switch goos {
		case "windows":
			// Windows also sends lookups to the other adapters' DNS servers, bypassing the
			// TUN; Xray's filter keeps port 53 inside it, where it's resolved through Xray.
			// "misconfigtun" blocks traffic for unrouted or misconfigured IP versions.
			settings["autoSystemWfpBlockLeak"] = []string{"dns", "misconfigtun"}
			settings["desc"] = "Masir"
		case "freebsd":
			// Points resolvconf(8) to the TUN gateway, preventing system DNS
			// queries from leaking outside the TUN interface. Linux and macOS are
			// owned by the daemon's systemdns manager, which coordinates with
			// Tailscale; on FreeBSD it only cleans up after a crash.
			settings["autoSystemDnsToGateway"] = true
		}
		inbounds = append(inbounds, obj{"tag": TunInboundTag, "protocol": "tun", "settings": settings, "sniffing": sniffing(true)})
	}
	for _, it := range st.Inbounds {
		inbounds = append(inbounds, it.Config)
	}

	// DNS: everything through DoH over the proxy; proxy server names bootstrap over plain DNS, direct.
	doh := parseDoH(st.Settings.DoHDNS)
	domains := xray.BootstrapDomains(serverOutbounds)
	if !doh.isIP && !slices.Contains(domains, "full:"+doh.host) {
		domains = append(domains, "full:"+doh.host)
	}
	dnsServers := []any{obj{
		"address": st.Settings.DoHDNS,
		// On a poor line an answer can take longer than Xray's four seconds, and an error
		// is worse than a wait. Eight is the longest Xray keeps asking.
		"timeoutMs": 8000,
		// An address from the last day beats an error when no new answer comes in time:
		// see patches/xray-dns-retry.patch.
		"serveStale": true, "serveExpiredTTL": 24 * 60 * 60,
	}}
	for _, s := range st.Settings.DNSServers {
		// Bootstrap is only for these names, never a direct fallback for DoH.
		dnsServers = append(dnsServers, obj{"address": s, "domains": domains, "skipFallback": true, "finalQuery": true, "tag": "dns-bootstrap"})
	}

	// Rules: plumbing first, so no user rule can break DNS or loop Xray; then user rules;
	// then the LAN bypass; then fallback.
	upstream := obj{"ruleTag": xray.DNSUpstreamRuleTag, "port": doh.port, "outboundTag": proxy.tag}
	if doh.isIP {
		upstream["ip"] = []string{doh.host}
	} else {
		upstream["domain"] = []string{"full:" + doh.host}
	}
	rules := []any{
		// Bootstrap queries are Xray's own plain-DNS lookups for proxy server
		// names; keep them on the explicit direct path before the hijack.
		obj{"ruleTag": route.DNSBootstrap, "inboundTag": []string{"dns-bootstrap"}, "outboundTag": "direct"},
		// Hijack DNS before the self-process anti-loop rule: Masir's own
		// loopback resolver forwards through the TUN from the daemon process,
		// and must reach dns-out rather than be sent direct.
		obj{"ruleTag": route.DNSHijack, "port": 53, "network": "tcp,udp", "outboundTag": "dns-out"},
		obj{"ruleTag": route.AntiLoop, "process": []string{"self/", "xray/"}, "outboundTag": "direct"},
		upstream,
	}
	if hasProxy {
		// First, so neither the routing mode nor a user rule can send this traffic direct.
		rules = slices.Insert(rules, 0, any(obj{"ruleTag": xray.SelectedInboundTag, "inboundTag": []string{xray.SelectedInboundTag}, "outboundTag": proxy.tag}))
	}
	userIPRules := false
	for _, rr := range resolved {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(rr.Rule.Match, &m); err != nil {
			return Output{}, fmt.Errorf("rule %q: %w", rr.Rule.Tag, err)
		}
		if _, ok := m["ip"]; ok {
			userIPRules = true
		}
		m["ruleTag"], _ = json.Marshal(rr.Rule.Tag)
		m["outboundTag"], _ = json.Marshal(rr.OutboundTag)
		rules = append(rules, m)
	}
	fallback := "direct"
	if st.Settings.Fallback == store.FallbackProxy && hasProxy {
		fallback = proxy.tag
	}
	if proxy.scoped {
		fallback = "direct"
	}
	defaultRoute := obj{"ruleTag": route.Default, "network": "tcp,udp", "balancerTag": FallbackBalancer}
	if st.Settings.Fallback == store.FallbackProxy && proxy.scoped {
		delete(defaultRoute, "balancerTag")
		defaultRoute["outboundTag"] = proxy.tag
	}
	rules = append(rules, obj{"ruleTag": route.LANBypass, "ip": privateRanges, "outboundTag": "direct"})
	if in.Proxy {
		// Unmatched traffic on the mixed proxy port must use the selection.
		proxyFallback := "block"
		if hasProxy {
			proxyFallback = proxy.tag
		}
		rules = append(rules, obj{
			"ruleTag": route.ProxyDefault, "inboundTag": []string{ProxyInboundTag},
			"network": "tcp,udp", "outboundTag": proxyFallback,
		})
	}
	rules = append(rules, defaultRoute)

	// IP rules only see IP destinations under AsIs; resolve unmatched domains so they apply too.
	strategy := "AsIs"
	if userIPRules {
		strategy = "IPIfNonMatch"
	}

	level := store.NormalizeXrayLogLevel(st.Settings.XrayLogLevel)
	if level == "" {
		level = "warning"
	}
	// Access lines name every site the person visits. Without this Xray prints them, at
	// any level, and the daemon's output is kept in a file.
	log := obj{"loglevel": level, "access": "none", "error": ""}
	if in.LogDir != "" {
		// A file log lets the daemon tee Xray's own warnings into `masir logs` (see
		// xray.SetLogSink) without also capturing temporary latency-test instances.
		log["error"] = filepath.Join(in.LogDir, "xray-error.log")
	}
	config := obj{
		"log": log,
		// Apply the IPv4 policy to every resolver, including bootstrap servers.
		"dns":       obj{"servers": dnsServers, "queryStrategy": "UseIPv4", "tag": "masir-dns"},
		"inbounds":  orEmpty(inbounds),
		"outbounds": outbounds,
		"routing": obj{
			"domainStrategy": strategy,
			"balancers":      []any{obj{"tag": FallbackBalancer, "selector": []string{fallback}}},
			"rules":          rules,
		},
	}
	graph.applyObservers(config)
	if len(graph.scopes) > 0 {
		config["masirProfileRoutes"] = graph.scopes
	}
	for i, outbound := range outbounds {
		raw, err := json.Marshal(outbound)
		if err != nil {
			return Output{}, err
		}
		normalized, err := xray.NormalizeOutbound(raw)
		if err != nil {
			return Output{}, fmt.Errorf("outbound %d: %w", i+1, err)
		}
		outbounds[i] = normalized
	}
	config, err := profileBaseline(config, profiles)
	if err != nil {
		return Output{}, err
	}
	cfg, err := json.Marshal(config)
	if err != nil {
		return Output{}, err
	}
	return Output{Config: cfg, Rules: resolved}, nil
}

// goos is runtime.GOOS; tests set it to build another system's config.
var goos = runtime.GOOS

// TunName returns a free utunN on macOS and Linux, where the daemon needs the
// actual interface name for route checks and system DNS. On FreeBSD it is a free masirN:
// the daemon has to know its own interfaces again after a crash, and Xray by itself also
// uses utunN. Elsewhere Xray picks.
func TunName() string {
	prefix, first := "utun", 10 // macOS itself takes the low numbers
	switch goos {
	case "darwin", "linux":
	case "freebsd":
		prefix, first = "masir", 0
	default:
		return ""
	}
	used := map[string]bool{}
	if ifs, err := net.Interfaces(); err == nil {
		for _, i := range ifs {
			used[i.Name] = true
		}
	}
	for n := first; ; n++ {
		if name := prefix + strconv.Itoa(n); !used[name] {
			return name
		}
	}
}

// ipv6Setting is what Linux gives new interfaces. It is missing when the kernel runs
// without IPv6 (ipv6.disable=1).
var ipv6Setting = "/proc/sys/net/ipv6/conf/default/disable_ipv6"

// NoIPv6 reports whether this system refuses IPv6 on a new interface such as the TUN. Many
// servers have it turned off, and an address or a route that is refused would keep the
// tunnel from starting. There is no IPv6 traffic to take in then; if another interface does
// have it, linuxroutes turns it on for the TUN.
func NoIPv6() bool {
	if goos != "linux" {
		return false
	}
	data, err := os.ReadFile(ipv6Setting)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return strings.TrimSpace(string(data)) != "0"
}

type obj = map[string]any

func sniffing(fakedns bool) obj {
	dest := []string{"http", "tls", "quic"}
	if fakedns {
		dest = append(dest, "fakedns")
	}
	// routeOnly: the sniffed name only feeds routing; the destination is never rewritten.
	return obj{"enabled": true, "destOverride": dest, "routeOnly": true}
}

func withTag(raw json.RawMessage, tag string) (json.RawMessage, error) {
	var o map[string]json.RawMessage
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, err
	}
	o["tag"], _ = json.Marshal(tag)
	return json.Marshal(o)
}

func orEmpty(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

type dohEndpoint struct {
	host string
	isIP bool
	port int
}

func parseDoH(raw string) dohEndpoint {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return dohEndpoint{host: "1.1.1.1", isIP: true, port: 443}
	}
	port := 443
	if p, err := strconv.Atoi(u.Port()); err == nil {
		port = p
	}
	return dohEndpoint{host: u.Hostname(), isIP: net.ParseIP(u.Hostname()) != nil, port: port}
}

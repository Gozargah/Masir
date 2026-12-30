package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/localdns"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"golang.org/x/net/dns/dnsmessage"
)

// Seams: the tests replace these instead of touching the real machine.
var (
	listen              = net.Listen
	lookupHost          = net.DefaultResolver.LookupHost
	readFile            = os.ReadFile
	configDir           = paths.ConfigDirNoCreate
	proxyProbeURL       = "https://www.gstatic.com/generate_204"
	dnsProbeHost        = "example.com"
	probeProxy          = httpProbe
	queryDNS            = dnsQuery
	tailscaleUp         = detectTailscale
	tailscaleDNSEnabled = detectTailscaleDNSEnabled
	tailscaleResolver   = "100.100.100.100:53"
)

// statusKnown reports whether the daemon's own state could be read: alive, no
// status error. Checks that reason about the daemon's internals say "unknown"
// instead of guessing when it is false.
func statusKnown(env Env) bool { return env.DaemonRunning && env.StatusError == "" }

// httpProbe fetches proxyProbeURL through the proxy and reports what happened.
func httpProbe(ctx context.Context, addr string) (int, time.Duration, error) {
	u, err := url.Parse("http://" + addr)
	if err != nil {
		return 0, 0, err
	}
	tr := &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: tr,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxyProbeURL, nil)
	if err != nil {
		return 0, 0, err
	}
	start := time.Now()
	resp, err := client.Do(req)
	took := time.Since(start)
	if err != nil {
		return 0, took, err
	}
	resp.Body.Close()
	return resp.StatusCode, took, nil
}

func baseChecks() []Check {
	return []Check{
		{ID: "daemon", Title: "Daemon", Group: "Connection", Run: checkDaemon},
		{ID: "versions", Title: "Versions", Group: "Connection", Run: checkVersions},
		{ID: "daemon-error", Title: "Daemon error", Group: "Connection", Run: checkDaemonError},
		{ID: "xray", Title: "Xray core", Group: "Connection", Run: checkXray},
		{ID: "proxy-port", Title: "Proxy port", Group: "Connection", Run: checkProxyPort},
		{ID: "proxy-reach", Title: "Proxy path", Group: "Connection", Run: checkProxyReach},
		{ID: "tunnel", Title: "Tunnel", Group: "Network", Run: checkTunnel},
		{ID: "dns", Title: "DNS", Group: "Network", Run: checkDNS},
		{ID: "local-dns", Title: "Local DNS", Group: "Network", Run: checkLocalDNS},
		{ID: "tailscale-dns", Title: "Tailscale DNS", Group: "Network", Run: checkTailscaleDNS},
		{ID: "routing", Title: "Routing rules", Group: "System", Run: checkRouting},
	}
}

func checkDaemon(ctx context.Context, env Env) Result {
	if !env.DaemonRunning {
		return Result{
			State:  Fail,
			Detail: "The masir daemon is not running, so nothing is being routed.",
			Fix:    "Start it with `masir connect` (or `masir daemon start`).",
		}
	}
	if env.StatusError != "" {
		return Result{
			State:  Fail,
			Detail: fmt.Sprintf("The daemon is alive but does not answer its status request: %s.", strings.TrimSuffix(env.StatusError, ".")),
			Fix:    "Restart it (`masir daemon restart`). If it keeps failing, `masir logs --level error` shows why — a half-updated install is a common cause.",
		}
	}
	return Result{State: OK, Detail: "The daemon is running and answers.", Summary: "running"}
}

func checkVersions(ctx context.Context, env Env) Result {
	if !env.DaemonRunning {
		return Result{State: Skip, Detail: "The daemon is not running, so its version is unknown."}
	}
	if env.StatusError != "" {
		return Result{State: Skip, Detail: "The daemon's status is unknown, so its version cannot be read."}
	}
	if env.CLIVersion == "" || env.DaemonVersion == "" {
		return Result{State: Skip, Detail: "One of the two versions was not reported."}
	}
	if isDevVersion(env.CLIVersion) {
		return Result{State: Skip, Detail: "This is a development build, so there is no release version to compare with."}
	}
	if env.CLIVersion == env.DaemonVersion {
		return Result{State: OK, Detail: fmt.Sprintf("The command line and the daemon both run %s.", env.CLIVersion),
			Summary: "both " + env.CLIVersion}
	}
	return Result{
		State:  Warn,
		Detail: fmt.Sprintf("The command line is %s, the daemon is %s: the install is half updated.", env.CLIVersion, env.DaemonVersion),
		Fix:    "Run `masir update` to update the command line and daemon; restart the service (`masir daemon restart`) if its binary was already updated.",
	}
}

// isDevVersion reports versions that carry no release number: a build from
// source never matches a release, so comparing them proves nothing.
func isDevVersion(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "dev", "development", "unknown", "0.0.0", "snapshot":
		return true
	}
	return false
}

// checkDaemonError quotes the daemon's own last failure: it is usually the most
// precise sentence available about why traffic is not flowing.
func checkDaemonError(ctx context.Context, env Env) Result {
	if !env.DaemonRunning {
		return Result{State: Skip, Detail: "The daemon is not running, so it has nothing to report."}
	}
	if env.StatusError != "" {
		return Result{State: Skip, Detail: "The daemon's status is unknown, so its last error cannot be read."}
	}
	msg := strings.TrimSpace(env.LastError)
	if msg == "" {
		return Result{State: OK, Detail: "The daemon reports no error.", Summary: "none"}
	}
	detail := fmt.Sprintf("The daemon reports: %s.", strings.TrimSuffix(msg, "."))
	if !env.Power && !env.AlwaysOnProxy {
		return Result{
			State:  Warn,
			Detail: detail + " (from its last attempt; it is idle now)",
			Fix:    "Fix what the message names, then connect again with `masir connect`.",
		}
	}
	return Result{
		State:  Fail,
		Detail: detail + " Traffic is not flowing through masir.",
		Fix:    "If it names a port, another proxy or VPN client is holding it: stop that client, then reconnect. Otherwise `masir logs --level error` has the detail.",
	}
}

func checkXray(ctx context.Context, env Env) Result {
	if !env.DaemonRunning {
		return Result{State: Skip, Detail: "The daemon is not running, so Xray is not either."}
	}
	if env.StatusError != "" {
		return Result{State: Skip, Detail: "The daemon's status is unknown, so Xray cannot be checked."}
	}
	if !env.Power && !env.AlwaysOnProxy {
		return Result{State: Skip, Detail: "masir is idle (started but not connected), so Xray is off by design."}
	}
	if !env.XrayRunning {
		return Result{
			State:  Fail,
			Detail: "The daemon runs, but Xray does not: no traffic is proxied.",
			Fix:    "`masir status` and `masir logs --level error` show why; usually the active server's config failed to load or its port is taken.",
		}
	}
	detail := "Xray is running."
	summary := "running"
	if env.XrayVersion != "" {
		detail = fmt.Sprintf("Xray is running (core %s).", env.XrayVersion)
		summary = "v" + env.XrayVersion
	}
	return Result{State: OK, Detail: detail, Summary: summary}
}

func checkProxyPort(ctx context.Context, env Env) Result {
	addr := env.ProxyAddress
	if addr == "" {
		return Result{State: Skip, Detail: "The daemon did not report a proxy address."}
	}
	ln, err := listen("tcp", addr)
	free := err == nil
	if ln != nil {
		ln.Close()
	}
	if err != nil && !portInUse(err) {
		// Not a conflict: permission, a bad address, a firewall. Say what happened
		// instead of blaming another program.
		return Result{
			State:  Skip,
			Detail: fmt.Sprintf("The proxy port %s could not be tested: %v.", addr, err),
			Fix:    "Run the command as the user who runs masir, not as root.",
		}
	}
	if !statusKnown(env) {
		if free {
			return Result{State: Skip, Detail: fmt.Sprintf("The proxy port %s is free; masir's own state is unknown.", addr)}
		}
		return Result{
			State:  Warn,
			Detail: fmt.Sprintf("%s is in use, and masir's own state is unknown, so the owner cannot be told.", addr),
			Fix:    "Restart the daemon (`masir daemon restart`) and run this again.",
		}
	}
	switch {
	case env.XrayRunning && free:
		return Result{
			State:  Warn,
			Detail: fmt.Sprintf("Xray reports running, but nothing is listening on %s yet.", addr),
			Fix:    "Give it a moment; if it persists, restart the daemon (`masir daemon restart`).",
		}
	case env.XrayRunning:
		return Result{State: OK, Detail: fmt.Sprintf("The proxy port %s is in use by masir's Xray.", addr),
			Summary: "in use by Xray"}
	case free:
		return Result{State: OK, Detail: fmt.Sprintf("The proxy port %s is free.", addr), Summary: "free"}
	default:
		return Result{
			State:  Fail,
			Detail: fmt.Sprintf("Another process holds %s, so masir cannot bind its port.", addr),
			Fix:    "Stop that process — another proxy client can hold the same port — then `masir connect`.",
		}
	}
}

// portInUse reports whether a bind error is a conflict rather than a different
// failure (permission, bad address). The messages are the ones the kernels
// produce on Linux, macOS and Windows.
func portInUse(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{"address already in use", "only one usage of each socket address", "eaddrinuse"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func checkProxyReach(ctx context.Context, env Env) Result {
	addr := env.ProxyAddress
	if addr == "" || !env.XrayRunning {
		return Result{State: Skip, Detail: "The proxy is not running, so there is nothing to reach."}
	}
	if !statusKnown(env) {
		return Result{State: Skip, Detail: "masir's own state is unknown, so a successful request could belong to another client on the port."}
	}
	status, took, err := probeProxy(ctx, probeHost(addr))
	if err != nil {
		return Result{
			State:  Warn,
			Detail: fmt.Sprintf("The proxy port answers, but a request through it failed: %v.", err),
			Fix:    "Check the active server: `masir status` shows its latency, `masir logs --level error` shows the reason.",
		}
	}
	if status >= 400 {
		return Result{
			State:  Warn,
			Detail: fmt.Sprintf("A request through the proxy returned HTTP %d.", status),
			Fix:    "Check the active server and the routing rules for the probe address.",
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf("A request through the proxy succeeded in %d ms.", took.Milliseconds()),
		Summary: fmt.Sprintf("%d ms", took.Milliseconds())}
}

// probeHost turns the address the daemon reports into one a client can dial.
// Status.ProxyAddress is 0.0.0.0:<port> while allowLan is on, and connecting to
// an unspecified address fails on Windows instead of reaching this machine.
func probeHost(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return addr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return addr
}

func checkDNS(ctx context.Context, env Env) Result {
	start := time.Now()
	_, err := lookupHost(ctx, dnsProbeHost)
	took := time.Since(start)
	if err != nil {
		return Result{
			State:  Fail,
			Detail: fmt.Sprintf("DNS resolution failed for %s.", dnsProbeHost),
			Fix:    "If the tunnel is on, DNS goes through masir: disconnect once and resolve again. Otherwise check the system resolver settings (`masir settings` has the DNS options).",
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf("%s resolved in %d ms.", dnsProbeHost, took.Milliseconds()),
		Summary: fmt.Sprintf("%d ms", took.Milliseconds())}
}

// dnsQuery sends one A query to server and reports whether it answered with
// success. It bypasses the system resolver so the local and Tailscale
// endpoints can be checked directly.
func dnsQuery(ctx context.Context, server, host string) error {
	name, err := dnsmessage.NewName(strings.TrimSuffix(host, ".") + ".")
	if err != nil {
		return err
	}
	q := dnsmessage.Message{
		Header:    dnsmessage.Header{RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
	}
	packet, err := q.Pack()
	if err != nil {
		return err
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "udp", server)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	}
	if _, err := conn.Write(packet); err != nil {
		return err
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		return err
	}
	var resp dnsmessage.Message
	if err := resp.Unpack(buf[:n]); err != nil {
		return fmt.Errorf("invalid reply: %w", err)
	}
	if resp.Header.RCode != dnsmessage.RCodeSuccess {
		return &dnsRCodeError{rcode: resp.Header.RCode}
	}
	return nil
}

// dnsRCodeError means the server answered with a DNS error status such as
// SERVFAIL or REFUSED, as opposed to not answering at all.
type dnsRCodeError struct{ rcode dnsmessage.RCode }

func (e *dnsRCodeError) Error() string {
	return fmt.Sprintf("server returned %s", e.rcode)
}

func checkLocalDNS(ctx context.Context, env Env) Result {
	if !env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is off, so the local resolver is not in use."}
	}
	if !statusKnown(env) {
		return Result{State: Skip, Detail: "masir's own state is unknown, so the local resolver cannot be judged."}
	}
	addr, _ := localdns.Endpoint(env.TunGateway)
	if err := queryDNS(ctx, addr, dnsProbeHost); err != nil {
		return Result{
			State:  Fail,
			Detail: fmt.Sprintf("Masir's local DNS at %s did not answer: %v.", addr, err),
			Fix:    "If another DNS server or VPN holds port 53, stop it, then reconnect (`masir disconnect` then `masir connect`). Otherwise restart the daemon (`masir daemon restart`).",
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf("Masir's local DNS at %s answers queries.", addr), Summary: addr}
}

// detectTailscale reports whether a Tailscale interface is up. Tailscale
// names its interface tailscale0 on Linux and "Tailscale" on Windows; its
// IPv6 range fd7a:115c:a1e0::/48 is specific to Tailscale, and its macOS utun
// is point-to-point self-peered. A CGNAT 100.64/10 address alone is not
// enough, because mobile uplinks and Masir's configurable TUN gateway can use
// that range too.
func detectTailscale() bool {
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	_, ula, _ := net.ParseCIDR("fd7a:115c:a1e0::/48")
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		if strings.Contains(strings.ToLower(iface.Name), "tailscale") {
			return true
		}
		var cgnatIPs []net.IP
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err != nil {
				continue
			}
			if ula.Contains(ip) {
				return true
			}
			if cgnat.Contains(ip) {
				cgnatIPs = append(cgnatIPs, ip)
			}
		}
		if len(cgnatIPs) > 0 && tailscaleSelfPeered(iface, cgnatIPs) {
			return true
		}
	}
	return false
}

// detectTailscaleDNSEnabled reports whether Tailscale is configured to handle
// DNS. known is false when the tailscale CLI is unavailable or its output
// cannot be parsed.
func detectTailscaleDNSEnabled(ctx context.Context) (enabled, known bool) {
	out, err := exec.CommandContext(ctx, "tailscale", "dns", "status", "--json").Output()
	if err != nil {
		return false, false
	}
	var status struct {
		TailscaleDNS bool `json:"TailscaleDNS"`
	}
	if json.Unmarshal(out, &status) != nil {
		return false, false
	}
	return status.TailscaleDNS, true
}

func checkTailscaleDNS(ctx context.Context, env Env) Result {
	if !tailscaleUp() {
		return Result{State: Skip, Detail: "Tailscale is not running."}
	}
	if !env.TunRunning {
		return Result{State: Skip, Detail: "Tailscale is running, but masir's tunnel is off."}
	}
	if !statusKnown(env) {
		return Result{State: Skip, Detail: "masir's own state is unknown, so the Tailscale DNS hand-off cannot be judged."}
	}
	// Endpoint health alone does not prove the OS resolver path works, so check
	// an ordinary lookup through the system resolver first.
	if _, err := lookupHost(ctx, dnsProbeHost); err != nil {
		return Result{
			State:  Fail,
			Detail: fmt.Sprintf("The OS resolver cannot resolve %s while Tailscale is running: %v.", dnsProbeHost, err),
			Fix:    "Check the system resolver settings; reconnect masir (`masir disconnect` then `masir connect`) or restart Tailscale if its DNS settings changed.",
		}
	}
	enabled, known := tailscaleDNSEnabled(ctx)
	if known && !enabled {
		return Result{State: Skip, Detail: "Tailscale DNS is disabled (`--accept-dns=false`); the OS resolver resolves ordinary names."}
	}
	if err := queryDNS(ctx, tailscaleResolver, dnsProbeHost); err != nil {
		var rcode *dnsRCodeError
		if errors.As(err, &rcode) {
			// Tailscale's resolver is alive but declined this name. Do not
			// claim forwarding from this result; the OS lookup above is the
			// separate system-DNS check.
			return Result{
				State:   OK,
				Detail:  fmt.Sprintf("Tailscale's resolver at %s answered with %s; the OS resolver resolves ordinary names.", tailscaleResolver, rcode.rcode),
				Summary: "endpoint answers",
			}
		}
		if known && enabled {
			return Result{
				State:  Warn,
				Detail: fmt.Sprintf("Tailscale DNS is enabled, but its resolver at %s did not answer: %v.", tailscaleResolver, err),
				Fix:    "Tailnet names may fail while both are connected. Reconnect masir (`masir disconnect` then `masir connect`); if it persists, check Tailscale's DNS settings (`tailscale status`).",
			}
		}
		return Result{State: Skip, Detail: fmt.Sprintf("Tailscale's resolver at %s did not answer; MagicDNS may be disabled or unused.", tailscaleResolver)}
	}
	return Result{State: OK, Detail: fmt.Sprintf("Tailscale's resolver at %s answered and the OS resolver resolves ordinary names.", tailscaleResolver), Summary: "endpoint + OS DNS"}
}

// routingRule and routingTarget mirror the daemon store's portable routing schema
// (store.Rule / store.Target) so doctor rejects wrong field types that Load would
// reject, without importing the daemon package.
type routingRule struct {
	Tag            string          `json:"tag"`
	Match          json.RawMessage `json:"match"`
	Target         routingTarget   `json:"target"`
	Disabled       bool            `json:"disabled,omitempty"`
	DisabledReason string          `json:"disabledReason,omitempty"`
}

type routingTarget struct {
	Kind           string `json:"kind"`
	SubscriptionID string `json:"subscriptionId,omitempty"`
	ConfigID       string `json:"configId,omitempty"`
	Name           string `json:"name,omitempty"`
	Tag            string `json:"tag,omitempty"`
}

func checkRouting(ctx context.Context, env Env) Result {
	dir, err := configDir()
	if err != nil {
		return Result{State: Skip, Detail: "The configuration directory could not be found."}
	}
	data, err := readFile(filepath.Join(dir, "routing.json"))
	if err != nil {
		return Result{State: Skip, Detail: "No saved routing rules were found."}
	}
	// Decode the way the daemon's loader does ({"rules":[{tag,match,target}]}),
	// so a file that parses as JSON but would be rejected at load is caught here.
	var routing struct {
		Rules []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(data, &routing); err != nil {
		return Result{
			State:  Fail,
			Detail: fmt.Sprintf("The saved routing rules (routing.json) cannot be read the way masir reads them: %v.", err),
			Fix:    "`masir rules list` reports the same error; restore the file from a backup or re-add the rules.",
		}
	}
	for i, raw := range routing.Rules {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return Result{
				State:  Fail,
				Detail: fmt.Sprintf("Routing rule %d is not an object, so the rule list cannot load.", i+1),
				Fix:    "`masir rules list` reports the same error; re-add the rules or restore a backup.",
			}
		}
		var rule routingRule
		if err := json.Unmarshal(trimmed, &rule); err != nil {
			return Result{
				State:  Fail,
				Detail: fmt.Sprintf("Routing rule %d cannot be read the way masir reads it: %v.", i+1, err),
				Fix:    "`masir rules list` reports the same error; restore the file from a backup or re-add the rules.",
			}
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf("The saved routing rules load (%d rules).", len(routing.Rules)),
		Summary: fmt.Sprintf("%d rules", len(routing.Rules))}
}

// interfaceFor finds the network interface carrying ip. It looks at the
// interface's own addresses first, then at point-to-point peers: macOS gives the
// TUN its local address plus the gateway as the peer (utunN inet 10.10.20.2 -->
// 10.10.20.1), and the peer is not part of net.Interface.Addrs.
func interfaceFor(ip string) (string, error) {
	target := net.ParseIP(ip)
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok {
				if target != nil {
					if ipNet.IP.Equal(target) {
						return iface.Name, nil
					}
				} else if ipNet.IP.String() == ip {
					return iface.Name, nil
				}
			} else if got, _, err := net.ParseCIDR(a.String()); err == nil && got.String() == ip {
				return iface.Name, nil
			}
		}
	}
	return peerInterfaceFor(ip)
}

func checkTunnel(ctx context.Context, env Env) Result {
	if !env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is off; only proxy-mode checks apply."}
	}
	gw := strings.TrimSpace(env.TunGateway)
	if i := strings.IndexByte(gw, '/'); i >= 0 {
		gw = gw[:i]
	}
	if gw == "" {
		return Result{State: Skip, Detail: "The daemon did not report the tunnel's gateway."}
	}
	name, err := interfaceFor(gw)
	if err != nil {
		return Result{State: Skip, Detail: "Network interfaces could not be listed."}
	}
	if name != "" {
		return Result{State: OK, Detail: fmt.Sprintf("The tunnel interface %s is up and carries %s.", name, gw),
			Summary: fmt.Sprintf("%s · %s", name, gw)}
	}
	return Result{
		State:  Fail,
		Detail: fmt.Sprintf("The daemon reports the tunnel on, but no interface carries its gateway address %s.", gw),
		Fix:    "Disconnect and reconnect: `masir disconnect` then `masir connect`. If that does not stick, look at `masir logs --level error`.",
	}
}

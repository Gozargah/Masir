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

	"github.com/Gozargah/Masir/libs/masir-core/failure"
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
		{ID: "tailscale-dns", Title: "Tailscale DNS", Group: "Network", Run: checkTailscaleDNS, Present: func() bool { return tailscaleUp() }},
		{ID: "routing", Title: "Routing rules", Group: "System", Run: checkRouting},
	}
}

func checkDaemon(ctx context.Context, env Env) Result {
	if !env.DaemonRunning {
		return Result{
			State: Fail,
			Detail: env.words("The masir daemon is not running, so nothing is being routed.",
				"Masir's background service is not running, so nothing is being routed."),
			Fix: env.words("Start it with `masir connect` (or `masir daemon start`).",
				"Turn Masir on. If the service is installed but stopped, start it in Settings."),
		}
	}
	if env.StatusError != "" {
		return Result{
			State: Fail,
			Detail: env.words(fmt.Sprintf("The daemon is alive but does not answer its status request: %s.", strings.TrimSuffix(env.StatusError, ".")),
				"Masir's background service is running but does not answer."),
			Cause: env.StatusError,
			Fix: env.words("Restart it (`masir daemon restart`). If it keeps failing, `masir logs --level error` shows why — a half-updated install is a common cause.",
				"Restart it with `masir daemon restart`. If it keeps failing, `masir logs --level error` shows why."),
		}
	}
	return Result{State: OK, Detail: env.words("The daemon is running and answers.", "Masir's background service is running and answers."), Summary: "running"}
}

func checkVersions(ctx context.Context, env Env) Result {
	if !env.DaemonRunning {
		return Result{State: Skip, Detail: env.words("The daemon is not running, so its version is unknown.", "The background service is not running, so its version is unknown.")}
	}
	if env.StatusError != "" {
		return Result{State: Skip, Detail: env.words("The daemon's status is unknown, so its version cannot be read.", "The background service does not answer, so its version is unknown.")}
	}
	if env.ClientVersion == "" || env.DaemonVersion == "" {
		return Result{State: Skip, Detail: "One of the two versions was not reported."}
	}
	if isDevVersion(env.ClientVersion) {
		return Result{State: Skip, Detail: "This is a development build, so there is no release version to compare with."}
	}
	if strings.TrimPrefix(env.ClientVersion, "v") == strings.TrimPrefix(env.DaemonVersion, "v") {
		return Result{State: OK, Detail: fmt.Sprintf(env.words("The command line and the daemon both run %s.", "The app and its background service both run %s."), env.ClientVersion),
			Summary: "both " + env.ClientVersion}
	}
	return Result{
		State: Warn,
		Detail: fmt.Sprintf(env.words("The command line is %s, the daemon is %s: the install is half updated.",
			"The app is %s but its background service is %s, so the update is half finished."), env.ClientVersion, env.DaemonVersion),
		Fix: env.words("Run `masir update` to update the command line and daemon; restart the service (`masir daemon restart`) if its binary was already updated.",
			"Update Masir in Settings. If the versions still differ, restart the service with `masir daemon restart`."),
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
		return Result{State: Skip, Detail: env.words("The daemon is not running, so it has nothing to report.", "The background service is not running, so it has nothing to report.")}
	}
	if env.StatusError != "" {
		return Result{State: Skip, Detail: env.words("The daemon's status is unknown, so its last error cannot be read.", "The background service does not answer, so its last error is unknown.")}
	}
	msg := strings.TrimSpace(env.LastError)
	if msg == "" {
		return Result{State: OK, Detail: env.words("The daemon reports no error.", "Masir reports no error."), Summary: "none"}
	}
	if env.Client == App {
		return appDaemonError(env, msg)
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

// appDaemonError says what the daemon's last failure means instead of quoting it,
// with the guidance the app's connection banner gives for the same error.
func appDaemonError(env Env, msg string) Result {
	hint := failure.Hint(errors.New(msg), "check your server and rules, then reconnect")
	if !env.Power && !env.AlwaysOnProxy {
		return Result{
			State:  Warn,
			Detail: "The last attempt to connect failed. Masir is off now.",
			Cause:  msg,
			Fix:    hint + " Then turn Masir on.",
		}
	}
	detail := "Masir couldn't connect, so no traffic goes through it."
	if env.XrayRunning {
		detail = "Masir couldn't apply the last change to the connection."
	}
	return Result{
		State:  Fail,
		Detail: detail,
		Cause:  msg,
		Fix:    hint + " For the details, run `masir logs --level error`.",
	}
}

func checkXray(ctx context.Context, env Env) Result {
	if !env.DaemonRunning {
		return Result{State: Skip, Detail: env.words("The daemon is not running, so Xray is not either.", "The background service is not running, so Xray is not either.")}
	}
	if env.StatusError != "" {
		return Result{State: Skip, Detail: env.words("The daemon's status is unknown, so Xray cannot be checked.", "The background service does not answer, so Xray cannot be checked.")}
	}
	if !env.Power && !env.AlwaysOnProxy {
		return Result{State: Skip, Detail: env.words("masir is idle (started but not connected), so Xray is off by design.", "Masir is off, so Xray is too.")}
	}
	if !env.XrayRunning {
		return Result{
			State: Fail,
			Detail: env.words("The daemon runs, but Xray does not: no traffic is proxied.",
				"Masir is on, but Xray is not running, so no traffic goes through it."),
			Fix: env.words("`masir status` and `masir logs --level error` show why; usually the active server's config failed to load or its port is taken.",
				"Turn Masir off and on again, or pick another server. If that doesn't help, `masir logs --level error` shows why."),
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
		return Result{State: Skip, Detail: env.words("The daemon did not report a proxy address.", "Masir did not report a proxy port.")}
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
			State: Skip,
			Detail: env.words(fmt.Sprintf("The proxy port %s could not be tested: %v.", addr, err),
				fmt.Sprintf("The proxy port %s could not be tested.", addr)),
			Cause: err.Error(),
			Fix:   env.words("Run the command as the user who runs masir, not as root.", ""),
		}
	}
	if !statusKnown(env) {
		if free {
			return Result{State: Skip, Detail: fmt.Sprintf(env.words("The proxy port %s is free; masir's own state is unknown.", "The proxy port %s is free, but Masir's own state is unknown."), addr)}
		}
		return Result{
			State: Warn,
			Detail: fmt.Sprintf(env.words("%s is in use, and masir's own state is unknown, so the owner cannot be told.",
				"The proxy port %s is in use, but Masir's own state is unknown, so it isn't clear by what."), addr),
			Fix: env.words("Restart the daemon (`masir daemon restart`) and run this again.",
				"Restart the background service with `masir daemon restart`, then check again."),
		}
	}
	switch {
	case env.XrayRunning && free:
		return Result{
			State: Warn,
			Detail: fmt.Sprintf(env.words("Xray reports running, but nothing is listening on %s yet.",
				"Masir is running, but nothing listens on its proxy port %s yet."), addr),
			Fix: env.words("Give it a moment; if it persists, restart the daemon (`masir daemon restart`).",
				"Check again in a moment. If it stays this way, turn Masir off and on again."),
		}
	case env.XrayRunning:
		return Result{State: OK, Detail: fmt.Sprintf(env.words("The proxy port %s is in use by masir's Xray.", "Masir is using its proxy port %s."), addr),
			Summary: env.words("in use by Xray", "in use by Masir")}
	case free:
		return Result{State: OK, Detail: fmt.Sprintf("The proxy port %s is free.", addr), Summary: "free"}
	default:
		return Result{
			State: Fail,
			Detail: fmt.Sprintf(env.words("Another process holds %s, so masir cannot bind its port.",
				"Another program is using %s, so Masir can't open its proxy port."), addr),
			Fix: env.words("Stop that process — another proxy client can hold the same port — then `masir connect`.",
				"Quit that program, often another proxy or VPN app, or choose another Port Number in Settings. Then turn Masir on."),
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
		return Result{State: Skip, Detail: env.words("masir's own state is unknown, so a successful request could belong to another client on the port.",
			"Masir's own state is unknown, so an answer could come from another program on the port.")}
	}
	status, took, err := probeProxy(ctx, probeHost(addr))
	if err != nil {
		return Result{
			State: Warn,
			Detail: env.words(fmt.Sprintf("The proxy port answers, but a request through it failed: %v.", err),
				"Masir's proxy is running, but a test request through it failed."),
			Cause: err.Error(),
			Fix: env.words("Check the active server: `masir status` shows its latency, `masir logs --level error` shows the reason.",
				"Pick another server, then check again. If they all fail, `masir logs --level error` shows the reason."),
		}
	}
	if status >= 400 {
		return Result{
			State:  Warn,
			Detail: fmt.Sprintf(env.words("A request through the proxy returned HTTP %d.", "A test request through the proxy was refused (HTTP %d)."), status),
			Fix: env.words("Check the active server and the routing rules for the probe address.",
				"Pick another server, and make sure no rule blocks www.gstatic.com, the address of the test."),
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf(env.words("A request through the proxy succeeded in %d ms.", "A test request through the proxy took %d ms."), took.Milliseconds()),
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
			Detail: fmt.Sprintf(env.words("DNS resolution failed for %s.", "This device couldn't look up %s."), dnsProbeHost),
			Cause:  err.Error(),
			Fix: env.words("If the tunnel is on, DNS goes through masir: disconnect once and resolve again. Otherwise check the system resolver settings (`masir settings` has the DNS options).",
				"If Masir is on, turn it off and check again. If that helps, change the DNS options in Settings. If not, check this device's own network and DNS settings."),
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf(env.words("%s resolved in %d ms.", "This device looked up %s in %d ms."), dnsProbeHost, took.Milliseconds()),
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
		return Result{State: Skip, Detail: env.words("The tunnel is off, so the local resolver is not in use.", "The tunnel is off, so Masir's own DNS is not in use.")}
	}
	if !statusKnown(env) {
		return Result{State: Skip, Detail: env.words("masir's own state is unknown, so the local resolver cannot be judged.", "Masir's own state is unknown, so its DNS cannot be judged.")}
	}
	addr, _ := localdns.Endpoint(env.TunGateway)
	if err := queryDNS(ctx, addr, dnsProbeHost); err != nil {
		return Result{
			State: Fail,
			Detail: env.words(fmt.Sprintf("Masir's local DNS at %s did not answer: %v.", addr, err),
				fmt.Sprintf("Masir's own DNS at %s did not answer.", addr)),
			Cause: err.Error(),
			Fix: env.words("If another DNS server or VPN holds port 53, stop it, then reconnect (`masir disconnect` then `masir connect`). Otherwise restart the daemon (`masir daemon restart`).",
				"If another DNS server or VPN uses port 53, quit it. Then turn Masir off and on again."),
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf(env.words("Masir's local DNS at %s answers queries.", "Masir's own DNS at %s answers."), addr), Summary: addr}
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
	out, err := quiet(exec.CommandContext(ctx, "tailscale", "dns", "status", "--json")).Output()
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
		return Result{State: Skip, Detail: env.words("Tailscale is running, but masir's tunnel is off.", "Tailscale is running, but Masir's tunnel is off.")}
	}
	if !statusKnown(env) {
		return Result{State: Skip, Detail: env.words("masir's own state is unknown, so the Tailscale DNS hand-off cannot be judged.", "Masir's own state is unknown, so Tailscale's DNS cannot be judged.")}
	}
	// Endpoint health alone does not prove the OS resolver path works, so check
	// an ordinary lookup through the system resolver first.
	if _, err := lookupHost(ctx, dnsProbeHost); err != nil {
		return Result{
			State: Fail,
			Detail: env.words(fmt.Sprintf("The OS resolver cannot resolve %s while Tailscale is running: %v.", dnsProbeHost, err),
				fmt.Sprintf("This device can't look up %s while Tailscale is running.", dnsProbeHost)),
			Cause: err.Error(),
			Fix: env.words("Check the system resolver settings; reconnect masir (`masir disconnect` then `masir connect`) or restart Tailscale if its DNS settings changed.",
				"Turn Masir off and on again. If that doesn't help, restart Tailscale and check this device's DNS settings."),
		}
	}
	enabled, known := tailscaleDNSEnabled(ctx)
	if known && !enabled {
		return Result{State: Skip, Detail: env.words("Tailscale DNS is disabled (`--accept-dns=false`); the OS resolver resolves ordinary names.", "Tailscale's DNS is turned off, and ordinary names work.")}
	}
	if err := queryDNS(ctx, tailscaleResolver, dnsProbeHost); err != nil {
		var rcode *dnsRCodeError
		if errors.As(err, &rcode) {
			// Tailscale's resolver is alive but declined this name. Do not
			// claim forwarding from this result; the OS lookup above is the
			// separate system-DNS check.
			return Result{
				State:   OK,
				Detail:  fmt.Sprintf(env.words("Tailscale's resolver at %s answered with %s; the OS resolver resolves ordinary names.", "Tailscale's DNS at %s answers (with %s), and ordinary names work."), tailscaleResolver, rcode.rcode),
				Summary: env.words("endpoint answers", "answers"),
			}
		}
		if known && enabled {
			return Result{
				State: Warn,
				Detail: env.words(fmt.Sprintf("Tailscale DNS is enabled, but its resolver at %s did not answer: %v.", tailscaleResolver, err),
					fmt.Sprintf("Tailscale's DNS is on, but it did not answer at %s.", tailscaleResolver)),
				Cause: err.Error(),
				Fix: env.words("Tailnet names may fail while both are connected. Reconnect masir (`masir disconnect` then `masir connect`); if it persists, check Tailscale's DNS settings (`tailscale status`).",
					"Names on your Tailscale network may not work while both are connected. Turn Masir off and on again. If it stays this way, check Tailscale's DNS settings."),
			}
		}
		return Result{State: Skip, Detail: fmt.Sprintf(env.words("Tailscale's resolver at %s did not answer; MagicDNS may be disabled or unused.", "Tailscale's DNS at %s did not answer. It may be turned off."), tailscaleResolver)}
	}
	return Result{State: OK, Detail: fmt.Sprintf(env.words("Tailscale's resolver at %s answered and the OS resolver resolves ordinary names.", "Tailscale's DNS at %s answers, and ordinary names work."), tailscaleResolver), Summary: env.words("endpoint + OS DNS", "answers")}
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

const appRulesFix = "Restore the file routing.json in Masir's settings folder from a backup, or add the rules again. `masir rules list` shows the same error."

func checkRouting(ctx context.Context, env Env) Result {
	dir, err := configDir()
	if err != nil {
		return Result{State: Skip, Detail: env.words("The configuration directory could not be found.", "Masir's settings folder could not be found.")}
	}
	data, err := readFile(filepath.Join(dir, "routing.json"))
	if err != nil {
		return Result{State: Skip, Detail: env.words("No saved routing rules were found.", "You have no saved rules.")}
	}
	// Decode the way the daemon's loader does ({"rules":[{tag,match,target}]}),
	// so a file that parses as JSON but would be rejected at load is caught here.
	var routing struct {
		Rules []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(data, &routing); err != nil {
		return Result{
			State: Fail,
			Detail: env.words(fmt.Sprintf("The saved routing rules (routing.json) cannot be read the way masir reads them: %v.", err),
				"The file with your saved rules is damaged, so they can't load."),
			Cause: err.Error(),
			Fix: env.words("`masir rules list` reports the same error; restore the file from a backup or re-add the rules.",
				appRulesFix),
		}
	}
	for i, raw := range routing.Rules {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return Result{
				State:  Fail,
				Detail: fmt.Sprintf(env.words("Routing rule %d is not an object, so the rule list cannot load.", "Saved rule %d is damaged, so your rules can't load."), i+1),
				Fix:    env.words("`masir rules list` reports the same error; re-add the rules or restore a backup.", appRulesFix),
			}
		}
		var rule routingRule
		if err := json.Unmarshal(trimmed, &rule); err != nil {
			return Result{
				State: Fail,
				Detail: env.words(fmt.Sprintf("Routing rule %d cannot be read the way masir reads it: %v.", i+1, err),
					fmt.Sprintf("Saved rule %d is damaged, so your rules can't load.", i+1)),
				Cause: err.Error(),
				Fix: env.words("`masir rules list` reports the same error; restore the file from a backup or re-add the rules.",
					appRulesFix),
			}
		}
	}
	if env.Client == App {
		count := fmt.Sprintf("%d rules", len(routing.Rules))
		if len(routing.Rules) == 1 {
			count = "1 rule"
		}
		return Result{State: OK, Detail: "Your saved rules load (" + count + ").", Summary: count}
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
		return Result{State: Skip, Detail: env.words("The tunnel is off; only proxy-mode checks apply.", "The tunnel is off.")}
	}
	gw := strings.TrimSpace(env.TunGateway)
	if i := strings.IndexByte(gw, '/'); i >= 0 {
		gw = gw[:i]
	}
	if gw == "" {
		return Result{State: Skip, Detail: env.words("The daemon did not report the tunnel's gateway.", "Masir did not report the tunnel's address.")}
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
		State: Fail,
		Detail: fmt.Sprintf(env.words("The daemon reports the tunnel on, but no interface carries its gateway address %s.",
			"Masir says the tunnel is on, but this device has no network interface with its address %s."), gw),
		Fix: env.words("Disconnect and reconnect: `masir disconnect` then `masir connect`. If that does not stick, look at `masir logs --level error`.",
			"Turn Masir off and on again. If that doesn't help, `masir logs --level error` shows why."),
	}
}

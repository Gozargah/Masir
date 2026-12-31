//go:build linux

package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	"github.com/Gozargah/Masir/libs/masir-core/tunroute"
)

var (
	mtuRe             = regexp.MustCompile(`mtu\s*[= ]\s*(\d+)`)
	deniedBytes       = []byte("denied")
	masirBytes        = []byte("masir")
	journalPermMarker = []byte("not seeing messages from other users")
)

// Seams: the tests replace these instead of touching the real machine.
var (
	runCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		// Combined output: `ping` puts "message too long" on stderr, and the MTU
		// check needs that text to tell a local rejection from a blackhole.
		return exec.CommandContext(ctx, service.SystemCommand(name), args...).CombinedOutput()
	}
	selinuxEnforcing = service.SelinuxEnforcing
	binaryLabelOK    = service.LabelOK
	serviceBinary    = service.BinaryPath
	ipv6ProbeTarget  = "[2606:4700:4700::1111]:443"
	mtuProbeTarget   = "1.1.1.1"
	hasIPv6          = hasGlobalIPv6
	lookPath         = exec.LookPath
	findLeftover     = leftover.Look
	replyMarkNote    = filepath.Join(paths.PrivilegedRunDir, leftover.ReplyMarkNote)
	dialIPv6         = func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
)

func platformChecks() []Check {
	return []Check{
		{ID: "selinux-label", Title: "SELinux label", Group: "System", Run: checkSELinux},
		{ID: "selinux-denials", Title: "SELinux denials", Group: "System", Run: checkAVC},
		{ID: "xray-restarts", Title: "Xray restarts", Group: "System", Run: checkChurn},
		{ID: "default-route", Title: "Default route", Group: "Network", Run: checkDefaultRoute},
		{ID: "leftover", Title: "Leftovers", Group: "Network", Run: checkLeftover},
		{ID: "inbound", Title: "Inbound connections", Group: "Network", Run: checkInbound},
		{ID: "ipv6-path", Title: "IPv6 path", Group: "Network", Run: checkIPv6},
		{ID: "packet-size", Title: "Packet size", Group: "Network", Run: checkMTU},
	}
}

// checkSELinux catches the update-aftermath that confines the daemon: a
// replaced binary keeps the directory's label instead of bin_t.
func checkSELinux(ctx context.Context, env Env) Result {
	if !selinuxEnforcing() {
		return Result{State: Skip, Detail: "SELinux is not enforcing on this system."}
	}
	bin := serviceBinary()
	if bin == "" {
		return Result{State: Skip, Detail: "No service binary is known on this system."}
	}
	if _, err := os.Stat(bin); err != nil {
		return Result{State: Skip, Detail: fmt.Sprintf("There is no service binary at %s.", bin)}
	}
	if binaryLabelOK(bin) {
		return Result{State: OK, Detail: fmt.Sprintf("The service binary %s carries the label it needs.", bin), Summary: "bin_t"}
	}
	detail := fmt.Sprintf("The service binary %s does not carry the bin_t label", bin)
	if label := service.BinaryLabel(bin); label != "" {
		detail += fmt.Sprintf(" (it is %s)", label)
	}
	return Result{
		State: Fail,
		Detail: env.words(detail+", so the next service start runs in a confined domain with no network.",
			fmt.Sprintf("SELinux has the wrong label for Masir's service program %s, so the service has no network the next time it starts.", bin)),
		Fix: env.words("Relabel it and restart the service: `masir daemon label`.", "Repair the label and restart the service with `masir daemon label`."),
	}
}

func checkAVC(ctx context.Context, env Env) Result {
	if !selinuxEnforcing() {
		return Result{State: Skip, Detail: "SELinux is not enforcing on this system."}
	}
	// No -q here: journalctl's warning that this account cannot read the system
	// journal goes to stderr, and that warning is the difference between "no
	// denials" and "denials I was not allowed to see".
	out, err := runCommand(ctx, "journalctl", "--no-pager", "_TRANSPORT=audit", "--since", "-10 min")
	if err != nil {
		return Result{State: Skip, Detail: "The audit log is not readable here."}
	}
	if bytes.Contains(out, journalPermMarker) {
		return Result{
			State:  Skip,
			Detail: "This account cannot read the system journal, so SELinux denials cannot be confirmed.",
			Fix:    env.words("Run it as a user in the `adm`, `systemd-journal` or `wheel` group.", ""),
		}
	}
	denials := 0
	for line := range bytes.SplitSeq(out, []byte("\n")) {
		if bytes.Contains(line, deniedBytes) && bytes.Contains(line, masirBytes) {
			denials++
		}
	}
	if denials > 0 {
		return Result{
			State:  Warn,
			Detail: fmt.Sprintf(env.words("%d SELinux denials mention masir in the last 10 minutes.", "%d SELinux denials mention Masir in the last 10 minutes."), denials),
			Fix: env.words("If masir cannot connect or open its tunnel, relabel its service binary (`masir daemon label`) and restart it.",
				"If Masir can't connect or open its tunnel, repair its service program with `masir daemon label`."),
		}
	}
	// An empty audit stream is also what a journal without the audit transport
	// looks like. Only say "none" when the journal demonstrably carries audit
	// records; otherwise denials could exist outside what this user can read.
	probe, perr := runCommand(ctx, "journalctl", "-q", "--no-pager", "-n", "1", "_TRANSPORT=audit")
	if perr != nil || strings.TrimSpace(string(probe)) == "" {
		return Result{State: Skip, Detail: "The journal carries no audit records here, so SELinux denials cannot be confirmed."}
	}
	return Result{State: OK, Detail: env.words("No SELinux denials mention masir in the last 10 minutes.", "No SELinux denials mention Masir in the last 10 minutes."), Summary: "none in 10 min"}
}

// routeProbes are public addresses in both halves of IPv4: some VPNs replace the default
// route with two routes that cover half of it each. Nothing is sent to them.
var routeProbes = []string{"1.1.1.1", "208.67.222.222"}

// checkDefaultRoute asks the kernel where traffic to the internet goes. The answer counts
// the routing rules of everybody, which the list of default routes doesn't show.
func checkDefaultRoute(ctx context.Context, env Env) Result {
	if !env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is off."}
	}
	gw, _, _ := strings.Cut(strings.TrimSpace(env.TunGateway), "/")
	tun, _ := interfaceFor(gw)
	if tun == "" {
		return Result{State: Skip, Detail: "The tunnel interface could not be identified."}
	}
	for _, probe := range routeProbes {
		out, err := runCommand(ctx, "ip", "-4", "route", "get", probe)
		if err != nil {
			return Result{State: Skip, Detail: env.words("The route to the internet could not be read with `ip`.", "The system's routes could not be read.")}
		}
		dev := ""
		fields := strings.Fields(string(out))
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] == "dev" {
				dev = fields[i+1]
				break
			}
		}
		if dev == "" {
			return Result{State: Skip, Detail: "There is no IPv4 route to the internet to inspect."}
		}
		if dev != tun {
			return Result{
				State: Warn,
				Detail: fmt.Sprintf(env.words("Traffic to the internet leaves through %s, not through the tunnel (%s): it bypasses masir.",
					"Traffic leaves through %s instead of the tunnel (%s), so it bypasses Masir."), dev, tun),
				Fix: env.words("Another VPN or a routing rule comes first. Turn that one off, or find it with `ip rule` and `ip route`.",
					"Another VPN is probably taking over. Disconnect it, then turn Masir off and on again."),
			}
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf("Traffic to the internet goes through the tunnel (%s).", tun), Summary: tun}
}

// checkLeftover finds what a daemon that was killed left in the system's network. It breaks
// name lookups while everything about masir looks off.
func checkLeftover(ctx context.Context, env Env) Result {
	if env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is on, so its rules are in use."}
	}
	if left := findLeftover(ctx); left.Any() {
		return leftBehind(env, left)
	}
	return Result{State: OK, Detail: "No earlier masir left anything in the system's network.", Summary: "none"}
}

// checkInbound looks for the rules that keep connections from the network out of the
// tunnel. Only root can read the firewall table that marks their replies, so it relies on
// the rules, which the daemon sets up differently when it can't mark.
func checkInbound(ctx context.Context, env Env) Result {
	if !env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is off."}
	}
	out, err := runCommand(ctx, "ip", "-4", "rule", "show")
	if err != nil {
		return Result{State: Skip, Detail: env.words("The routing rules could not be read with `ip`.", "The system's routes could not be read.")}
	}
	marked, byAddress := false, false
	for line := range strings.Lines(string(out)) {
		switch {
		case strings.HasPrefix(line, fmt.Sprintf("%d:", tunroute.PriorityTunnel)):
			marked = marked || strings.Contains(line, fmt.Sprintf("fwmark %#x", tunroute.ReplyMark))
		case strings.HasPrefix(line, fmt.Sprintf("%d:", tunroute.PriorityAddress)):
			byAddress = byAddress || addressRule(line)
		}
	}
	switch {
	case !marked:
		return Result{
			State:  Warn,
			Detail: "The rules that keep connections from the network out of the tunnel are missing, so SSH and other services of this machine can be unreachable.",
			Fix: env.words("Reconnect masir (`masir disconnect` then `masir connect`). If that doesn't help, `masir logs --level error` shows why.",
				"Turn Masir off and on again."),
		}
	case byAddress:
		const effect = "Services of this machine stay reachable, but published container ports and some UDP services don't."
		if problem := markProblem(); problem != "" {
			return Result{
				State: Warn,
				Detail: env.words("nftables refused the rules that mark replies to connections from the network: "+problem+". ",
					"This system's firewall refused the rules that mark replies to connections from the network. ") + effect,
				Cause: problem,
				Fix:   "This system's kernel probably lacks a part of nftables that they need. With a kernel that has it, " + env.words("reconnect masir (`masir disconnect` then `masir connect`).", "turn Masir off and on again."),
			}
		}
		return Result{
			State:  Warn,
			Detail: "Replies to connections from the network can't be marked. " + effect,
			// Masir marks replies as soon as nft is there, but adds its DNS rule only when it connects.
			Fix: "Install nftables (the `nft` command), then " + env.words("reconnect masir (`masir disconnect` then `masir connect`).", "turn Masir off and on again."),
		}
	}
	return Result{State: OK, Detail: "Connections from the network to this machine stay outside the tunnel.", Summary: "outside the tunnel"}
}

// markProblem is nft's error, which the daemon noted, or empty: without nft there is none.
func markProblem() string {
	data, err := os.ReadFile(replyMarkNote)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// addressRule reports whether a line of `ip rule show` sends what one address of the machine
// sends to the main table. The priority doesn't tell whose rule it is: Linux gives a rule that
// is added without one the number before the lowest, which is Masir's own while the tunnel
// runs. wg-quick adds its rules that way.
func addressRule(line string) bool {
	f := strings.Fields(line) // 32762: from 192.0.2.7 lookup main
	if len(f) != 5 || f[1] != "from" || f[3] != "lookup" || f[4] != "main" {
		return false
	}
	_, err := netip.ParseAddr(f[2])
	return err == nil
}

// checkIPv6 verifies how the tunnel handles IPv6 traffic. Masir's TUN refuses
// IPv6 TCP with RST so IPv6-preferring apps fall back to IPv4 immediately; a
// silent drop makes them stall instead, which is the warning this check catches.
func checkIPv6(ctx context.Context, env Env) Result {
	if !env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is off."}
	}
	if !hasIPv6() {
		return Result{State: Skip, Detail: "This host has no global IPv6 address, so there is no IPv6 path to test."}
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := dialIPv6(cctx, "tcp6", ipv6ProbeTarget)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(strings.ToLower(err.Error()), "connection refused") {
			return Result{
				State:   OK,
				Detail:  "The tunnel refuses IPv6 connections immediately, so IPv6-preferring apps fall back to IPv4.",
				Summary: "fast-fail",
			}
		}
		return Result{
			State:  Warn,
			Detail: "IPv6 traffic does not get through the tunnel: a well-known address did not answer.",
			Fix: env.words("Apps that prefer IPv6 can stall or disconnect while packets are silently dropped. Reconnect masir (`masir disconnect` then `masir connect`); if it persists, `masir logs --level error` shows why.",
				"Apps that prefer IPv6 can stall. Turn Masir off and on again. If it stays this way, `masir logs --level error` shows why."),
		}
	}
	conn.Close()
	return Result{State: OK, Detail: "IPv6 traffic gets through the tunnel.", Summary: "through the tunnel"}
}

// hasGlobalIPv6 reports whether the host has a routable IPv6 address at all;
// a link-local address alone means IPv6 is not configured and the probe would
// fail for reasons unrelated to masir.
func hasGlobalIPv6() bool {
	ifaces, err := net.Interfaces()
	if err != nil {
		return true // cannot tell: let the probe speak for itself
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			if ipNet, ok := a.(*net.IPNet); ok {
				ip = ipNet.IP
			} else if parsed, _, err := net.ParseCIDR(a.String()); err == nil {
				ip = parsed
			}
			if ip == nil || ip.To4() != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			return true
		}
	}
	return false
}

// checkMTU separates the two ways a full-size probe fails: the kernel refusing
// a packet it knows is too large (the path MTU is simply below 1500, nothing is
// lost) versus a silent blackhole, which really does stall large transfers.
func checkMTU(ctx context.Context, env Env) Result {
	if !env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is off."}
	}
	if _, err := lookPath("ping"); err != nil {
		return Result{State: Skip, Detail: env.words("`ping` is not installed, so packet size cannot be probed.", "The ping tool is not installed, so packet size cannot be tested.")}
	}
	if out, err := runCommand(ctx, "ping", "-q", "-c", "1", "-W", "1", mtuProbeTarget); err != nil {
		return Result{State: Skip, Detail: env.words(fmt.Sprintf("The network did not answer a plain ping (%s), so the size probe proves nothing.", firstLine(out)),
			"The network did not answer a ping, so packet size could not be tested."), Cause: firstLine(out)}
	}
	out, err := runCommand(ctx, "ping", "-q", "-M", "do", "-s", "1472", "-c", "1", "-W", "1", mtuProbeTarget)
	if err == nil {
		return Result{State: OK, Detail: "Full-size packets pass the tunnel path.", Summary: "1500-byte packets pass"}
	}
	if text := strings.ToLower(string(out)); strings.Contains(text, "option") && (strings.Contains(text, "unrecognized") || strings.Contains(text, "invalid")) {
		// busybox's ping can't forbid fragmentation, and says so instead of probing.
		return Result{State: Skip, Detail: env.words("This system's `ping` cannot probe packet size; the one from iputils can.",
			"This system's ping tool can't test packet size.")}
	}
	if pmtu := localMTURejection(string(out)); pmtu != "" {
		return Result{
			State:   OK,
			Detail:  fmt.Sprintf("This path's MTU is below 1500 (%s): oversized packets are rejected locally, not dropped, so large transfers still work.", pmtu),
			Summary: "path " + pmtu,
		}
	}
	return Result{
		State: Warn,
		Detail: env.words(fmt.Sprintf("Small packets pass, but a full-size (1500-byte) packet gets no reply: %s.", firstLine(out)),
			"Small packets pass, but full-size ones get lost, so downloads can stall halfway."),
		Cause: firstLine(out),
		Fix: env.words("This is the classic MTU blackhole — downloads stall halfway. Lower the tunnel MTU (1400 usually works); the setting is not exposed yet, so please report this.",
			"Masir has no setting for this yet. Please report it, with a copy of this report."),
	}
}

// localMTURejection reports the "message too long"-style local error (with the
// MTU the kernel names, when it does) and "" for a timeout or lost packet.
func localMTURejection(output string) string {
	text := strings.ToLower(output)
	for _, marker := range []string{"message too long", "frag needed", "emsgsize", "too long"} {
		if !strings.Contains(text, marker) {
			continue
		}
		if m := mtuRe.FindStringSubmatch(text); m != nil {
			return "mtu " + m[1]
		}
		return "rejected locally"
	}
	return ""
}

// firstLine keeps multi-line command output from flooding a one-line result.
func firstLine(out []byte) string {
	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return "no output"
	}
	return line
}

// churnWindow is how far back checkChurn counts starts.
const churnWindow = 10 * time.Minute

// checkChurn counts the Xray starts the daemon recorded in its log history: a
// core that keeps restarting (a config that fails at start, an app or script
// toggling masir, or a supervisor retrying) looks like instability from outside.
func checkChurn(ctx context.Context, env Env) Result {
	if !env.DaemonRunning {
		return Result{State: Skip, Detail: env.words("The daemon is not running, so there are no Xray starts to count.", "The background service is not running, so there are no Xray starts to count.")}
	}
	if env.StatusError != "" || env.LogsError != "" {
		return Result{State: Skip, Detail: env.words("The daemon's log could not be read, so Xray's starts cannot be counted.", "Masir's log could not be read, so Xray's starts cannot be counted.")}
	}
	cutoff := time.Now().Add(-churnWindow)
	starts := 0
	for _, at := range env.XrayStarts {
		if at.After(cutoff) {
			starts++
		}
	}
	minutes := int(churnWindow.Minutes())
	if starts > 6 {
		return Result{
			State:  Warn,
			Detail: fmt.Sprintf("Xray was started %d times in the last %d minutes.", starts, minutes),
			Fix: env.words("Something keeps restarting Xray: a config that fails at start, an app or script toggling masir, or a supervisor retrying. `masir logs --level error` names the reason.",
				"Something keeps restarting it, such as a server that fails to start or an app that turns Masir on and off. `masir logs --level error` shows the reason."),
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf("Xray was started %d times in the last %d minutes.", starts, minutes),
		Summary: fmt.Sprintf("%d starts in %d min", starts, minutes)}
}

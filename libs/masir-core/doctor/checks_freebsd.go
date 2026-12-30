package doctor

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// Seams: the tests replace these instead of touching the real machine.
var (
	runCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	resolvConf  = "/etc/resolv.conf"
	inboundFile = paths.InboundFile
	interfaceUp = func(name string) bool {
		iface, err := net.InterfaceByName(name)
		return err == nil && iface.Flags&net.FlagUp != 0
	}
)

func platformChecks() []Check {
	return []Check{
		{ID: "default-route", Title: "Default route", Group: "Network", Run: checkDefaultRoute},
		{ID: "inbound", Title: "Inbound connections", Group: "Network", Run: checkInbound},
		{ID: "system-resolver", Title: "System resolver", Group: "Network", Run: checkSystemResolver},
	}
}

// checkDefaultRoute catches another VPN or a manual route that wins over the tunnel's.
func checkDefaultRoute(ctx context.Context, env Env) Result {
	if !env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is off."}
	}
	const outside = "1.1.1.1"
	out, err := runCommand(ctx, "route", "-n", "get", outside)
	if err != nil {
		return Result{State: Skip, Detail: "The route table could not be read with `route`."}
	}
	via := routeInterface(string(out))
	tun, _ := interfaceFor(gatewayAddress(env))
	if via == "" || tun == "" {
		return Result{State: Skip, Detail: "The tunnel interface could not be identified."}
	}
	if via != tun {
		return Result{
			State:  Warn,
			Detail: fmt.Sprintf("Traffic to the internet goes through %s, not through the tunnel (%s), so it bypasses masir.", via, tun),
			Fix:    "Another VPN or a manual route is winning. Disconnect the other one, then reconnect masir.",
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf("Traffic to the internet goes through the tunnel (%s).", tun), Summary: tun}
}

// checkInbound tells what the daemon found out when the tunnel came up.
func checkInbound(_ context.Context, env Env) Result {
	if !env.TunRunning {
		return Result{State: Skip, Detail: "The tunnel is off."}
	}
	raw, err := os.ReadFile(inboundFile)
	if err != nil {
		return Result{State: Skip, Detail: "The daemon doesn't say whether connections from other networks stay outside the tunnel."}
	}
	switch strings.TrimSpace(string(raw)) {
	case paths.InboundPFState:
		return Result{
			State:  Warn,
			Detail: "pf blocks the replies to connections from other networks while the tunnel runs, so SSH and other services of this machine can't be reached from there.",
			Fix:    "Its states are bound to an interface. Add `pass out quick on masir0 no state` to its rules, reload them, and reconnect masir.",
		}
	case paths.InboundNoUDP:
		return Result{
			State:  Warn,
			Detail: "UDP services of this machine don't answer clients on other networks while the tunnel runs. TCP services, such as SSH, do.",
			Fix:    "masir can't open /dev/bpf, which shows it who asked. In a jail, unhide it in devfs.rules.",
		}
	}
	return Result{State: OK, Detail: "Connections from the network to this machine stay outside the tunnel.", Summary: "outside the tunnel"}
}

// routeInterface reads the interface from what `route -n get` prints.
func routeInterface(out string) string {
	for line := range strings.Lines(out) {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "interface: "); ok {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

// checkSystemResolver catches what a killed daemon leaves: a resolver that points at a
// tunnel which isn't there, so that no name resolves at all.
func checkSystemResolver(ctx context.Context, env Env) Result {
	// resolvconf remembers which interface it took a resolver from. That needs nothing
	// from masir, so it works when the daemon is the thing that is gone.
	if name := deadTunnel(ctx); name != "" {
		return Result{
			State:  Fail,
			Detail: fmt.Sprintf("DNS was handed to masir's tunnel (%s), which isn't running, so no name resolves.", name),
			Fix:    fmt.Sprintf("A daemon was killed before it could put DNS back. `resolvconf -d %s`, run as root, does it now, and so does the next `masir connect`.", name),
		}
	}
	if !statusKnown(env) {
		return Result{State: OK, Detail: "The system resolver doesn't point to a tunnel that is gone.", Summary: "system"}
	}
	if !env.TunRunning {
		return Result{State: OK, Detail: "The tunnel is off and the system uses its own resolver.", Summary: "system"}
	}
	raw, err := os.ReadFile(resolvConf)
	if err != nil {
		return Result{State: Skip, Detail: resolvConf + " could not be read."}
	}
	gateway := gatewayAddress(env)
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "nameserver" && f[1] == gateway {
			return Result{State: OK, Detail: "The system resolver asks the tunnel.", Summary: gateway}
		}
	}
	// Xray checked when it connected, so either local_unbound forwards to it or something
	// rewrote the file since. local_unbound refuses a signed name whose answer has no
	// signatures, and masir's answers have none.
	if _, err := lookupHost(ctx, dnsProbeHost); err != nil {
		return Result{
			State:  Fail,
			Detail: fmt.Sprintf("A local resolver forwards to the tunnel, but %s doesn't resolve. local_unbound checks DNSSEC signatures, which masir's answers don't carry.", dnsProbeHost),
			Fix:    "Turn that check off: put `server:` and `module-config: \"iterator\"` in /var/unbound/conf.d/masir.conf, then run `service local_unbound restart` as root.",
		}
	}
	return Result{State: OK, Detail: fmt.Sprintf("%s doesn't name the tunnel itself; a local resolver such as local_unbound forwards to it.", resolvConf), Summary: "through a local resolver"}
}

var tunnelName = regexp.MustCompile(`^masir([0-9]+|-update)$`)

// deadTunnel returns the masir interface resolvconf still uses though it isn't up, or the entry
// that an update left.
func deadTunnel(ctx context.Context) string {
	out, err := runCommand(ctx, "resolvconf", "-i")
	if err != nil {
		return ""
	}
	for _, name := range strings.Fields(string(out)) {
		if tunnelName.MatchString(name) && !interfaceUp(name) {
			return name
		}
	}
	return ""
}

func gatewayAddress(env Env) string {
	address, _, _ := strings.Cut(strings.TrimSpace(env.TunGateway), "/")
	return address
}

// peerInterfaceFor finds the tunnel by its gateway. On FreeBSD nothing has that address:
// the interface has the next one, and routes the gateway into the tunnel.
func peerInterfaceFor(ip string) (string, error) {
	gateway, err := netip.ParseAddr(ip)
	if err != nil {
		return "", nil
	}
	local := gateway.Next().String()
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
			if n, ok := a.(*net.IPNet); ok && n.IP.String() == local {
				return iface.Name, nil
			}
		}
	}
	return "", nil
}

package systemdns

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"

	helper "github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

// On FreeBSD, Xray's TUN points the system's resolver at itself through resolvconf(8) and
// puts that back when it closes (autoSystemDnsToGateway in compose). What is left for the
// daemon is what Xray can't do: clean up after a daemon that was killed, keep the DNS where
// it is while an update replaces the daemon (see Manager), and make sure the kernel has the
// second routing table that Xray's own connections leave through.

// EscapeFIB is the routing table Xray keeps the physical default route in.
const EscapeFIB = 1

// EnsureEscapeFIB makes the kernel have a second routing table. It has one unless
// /boot/loader.conf says otherwise, and since FreeBSD 13 more can be added while it runs.
func EnsureEscapeFIB(ctx context.Context) error {
	n, err := unix.SysctlUint32("net.fibs")
	if err != nil {
		return fmt.Errorf("read net.fibs: %w", err)
	}
	if n > EscapeFIB {
		return nil
	}
	if _, err := command(ctx, "sysctl", "net.fibs="+strconv.Itoa(EscapeFIB+1)); err != nil {
		return fmt.Errorf("the tunnel needs a second routing table: add net.fibs=2 to /boot/loader.conf and restart the computer (%w)", err)
	}
	log.Print("net.fibs is 2 now: the tunnel needs a second routing table")
	return nil
}

var tunNameRe = regexp.MustCompile(`^masir\d+$`)

// removeStale removes what a daemon that was killed left behind: the TUN interface, its
// entry in resolvconf(8), without which no name resolves, and the routes in the escape table,
// which may name a router or an interface that isn't there any more. What a running process
// uses stays. With keepDNS so do all entries in resolvconf(8).
func removeStale(ctx context.Context, keepDNS bool) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ifs, err := net.Interfaces()
	if err != nil {
		return err
	}
	var errs []error
	var stale, live []string
	for _, i := range ifs {
		if !tunNameRe.MatchString(i.Name) {
			continue
		}
		// A daemon that serves another account may run beside this one.
		out, err := command(ctx, "ifconfig", i.Name)
		if err == nil && strings.Contains(out, "Opened by PID") {
			live = append(live, i.Name)
			continue
		}
		stale = append(stale, i.Name)
		if _, err := command(ctx, "ifconfig", i.Name, "destroy"); err != nil {
			errs = append(errs, err)
		}
	}
	var entries string
	if !keepDNS {
		// It fails when it keeps no entries or isn't there: nothing to take back.
		entries, _ = command(ctx, "resolvconf", "-i")
	}
	for _, name := range strings.Fields(entries) {
		if name != handoverEntry && (!tunNameRe.MatchString(name) || slices.Contains(live, name)) {
			continue
		}
		if !slices.Contains(stale, name) {
			stale = append(stale, name)
		}
		if _, err := command(ctx, "resolvconf", "-f", "-d", name); err != nil {
			errs = append(errs, err)
		}
	}
	if len(stale) > 0 && len(live) == 0 {
		clearEscapeFIB(ctx)
	}
	if len(stale) > 0 {
		log.Printf("removed what an earlier daemon left behind: %s", strings.Join(stale, ", "))
	}
	return errors.Join(errs...)
}

// clearEscapeFIB empties the escape table of what a killed daemon's Xray wrote there: a default
// route, and the network of its gateway. Such a network misleads the next tunnel when that uses
// another interface: routers have the same link-local address in every network, so its default
// route would lead to the old one. Only for when no tunnel is up.
func clearEscapeFIB(ctx context.Context) {
	for _, family := range []string{"-inet", "-inet6"} {
		// There may be no such route; Xray adds what it needs.
		_, _ = command(ctx, "setfib", strconv.Itoa(EscapeFIB), "route", "-qn", "delete", family, "default")
	}
	table, err := command(ctx, "setfib", strconv.Itoa(EscapeFIB), "netstat", "-rn")
	if err != nil {
		return
	}
	for _, r := range writtenNetworks(table) {
		if i, err := net.InterfaceByName(r.iface); err == nil {
			err = deleteNetwork(EscapeFIB, r.prefix, i.Index)
			if err != nil {
				log.Printf("remove the route to %s from the second routing table: %v", r.prefix, err)
			}
		}
	}
}

type network struct {
	prefix netip.Prefix // without a zone, as Xray writes it
	iface  string
}

// writtenNetworks finds in what `netstat -rn` prints the networks on an interface that a
// program added: static, and not by way of a gateway. The kernel's own aren't static.
func writtenNetworks(table string) []network {
	var found []network
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) < 4 || !strings.Contains(f[2], "S") || strings.ContainsAny(f[2], "GH") {
			continue
		}
		address, bits, ok := strings.Cut(f[0], "/")
		address, _, _ = strings.Cut(address, "%")
		if prefix, err := netip.ParsePrefix(address + "/" + bits); ok && err == nil {
			found = append(found, network{prefix.Masked(), f[3]})
		}
	}
	return found
}

// deleteNetwork removes a route through the routing socket: route(8) can't name a link-local
// network that was added without its zone.
func deleteNetwork(fib int, prefix netip.Prefix, index int) error {
	mask := net.CIDRMask(prefix.Bits(), prefix.Addr().BitLen())
	message := route.RouteMessage{Version: unix.RTM_VERSION, Type: unix.RTM_DELETE, Flags: unix.RTF_STATIC, Index: index, Seq: 1}
	link := &route.LinkAddr{Index: index}
	if prefix.Addr().Is4() {
		message.Addrs = []route.Addr{unix.RTAX_DST: &route.Inet4Addr{IP: prefix.Addr().As4()},
			unix.RTAX_NETMASK: &route.Inet4Addr{IP: [4]byte(mask)}, unix.RTAX_GATEWAY: link}
	} else {
		message.Addrs = []route.Addr{unix.RTAX_DST: &route.Inet6Addr{IP: prefix.Addr().As16()},
			unix.RTAX_NETMASK: &route.Inet6Addr{IP: [16]byte(mask)}, unix.RTAX_GATEWAY: link}
	}
	request, err := message.Marshal()
	if err != nil {
		return err
	}
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_SETFIB, fib); err != nil {
		return err
	}
	if _, err = unix.Write(fd, request); errors.Is(err, unix.ESRCH) {
		return nil // gone already
	}
	return err
}

// tunnelsUp reports whether any daemon has a tunnel, or holds traffic in one.
func tunnelsUp() bool {
	ifs, err := net.Interfaces()
	return err != nil || slices.ContainsFunc(ifs, func(i net.Interface) bool {
		return tunNameRe.MatchString(i.Name) && i.Flags&net.FlagUp != 0
	})
}

// commandLimit bounds one of these commands: resolvconf waits for its lock, and the daemon's
// start and stop wait for all of them.
var commandLimit = limits.Local

func command(ctx context.Context, name string, args ...string) (string, error) {
	out, err := helper.CombinedOutput(ctx, commandLimit, exec.Command(name, args...))
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

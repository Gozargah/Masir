package systemdns

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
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
// entry in resolvconf(8), without which no name resolves, and the default route in the
// escape table, which may name a router that isn't there any more. What a running process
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
		for _, family := range []string{"-inet", "-inet6"} {
			// There may be no such route; Xray adds what it needs.
			_, _ = command(ctx, "setfib", strconv.Itoa(EscapeFIB), "route", "-qn", "delete", family, "default")
		}
	}
	if len(stale) > 0 {
		log.Printf("removed what an earlier daemon left behind: %s", strings.Join(stale, ", "))
	}
	return errors.Join(errs...)
}

func command(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

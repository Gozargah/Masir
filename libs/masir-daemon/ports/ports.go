// Package ports answers whether the TCP ports Xray would bind are still taken.
//
// A daemon must know this before it starts Xray: a bind failure after Xray's API feature
// has started makes xray-core's commander race its own Close (it reads its gRPC server
// from a goroutine while Close nils it), which is a nil-pointer crash in a goroutine the
// daemon can't recover. The app asks the same question from the other side, while a
// service hands over to another daemon, so the addresses are worked out in one place:
// a port the new daemon will bind is a port the old one has to have let go of.
package ports

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
)

// Busy binds every TCP port the state asks for and closes them again, failing on the
// first one that is taken. The error names the port the way Xray would ("proxy: listen
// tcp 0.0.0.0:7890: bind: address already in use"), so a person reading it can act.
//
// Every probe listener stays open until the end, so conflicting TCP inbounds (or an
// inbound on the proxy's port) are caught too.
func Busy(st store.State) error { return probe(listenersOf(st)) }

// BusyNew is Busy for the ports next asks for and running doesn't, while the Xray of
// running holds its own.
func BusyNew(running, next store.State) error {
	held := listenersOf(running)
	all := listenersOf(next)
	var added []listener
	for i, l := range all {
		if slices.ContainsFunc(held, func(h listener) bool { return h.port == l.port }) {
			// Xray has it, and gives it up only for the change itself. What can be told now is
			// whether two would want it then.
			for j, other := range all {
				if i != j && l.port == other.port && l.overlaps(other) && !slices.Contains(held, l) {
					return fmt.Errorf("%s: port %d is also the one of %s", l.what, l.port, other.what)
				}
			}
			continue
		}
		added = append(added, l)
	}
	return probe(added)
}

type listener struct {
	what, host string
	port       int
}

func (l listener) overlaps(o listener) bool {
	any := func(host string) bool { return host == "0.0.0.0" || host == "::" }
	return l.host == o.host || any(l.host) || any(o.host)
}

func probe(wanted []listener) error {
	var open []net.Listener
	defer func() {
		for _, l := range open {
			_ = l.Close()
		}
	}()
	for _, w := range wanted {
		l, err := net.Listen("tcp", net.JoinHostPort(w.host, strconv.Itoa(w.port)))
		if err != nil {
			return fmt.Errorf("%s: %w", w.what, err)
		}
		open = append(open, l)
	}
	return nil
}

// listenersOf lists the TCP ports the state asks for.
func listenersOf(st store.State) []listener {
	var out []listener
	if port := st.Settings.ProxyPort; port != 0 {
		host := "127.0.0.1"
		if st.Settings.AllowLAN {
			host = "0.0.0.0"
		}
		out = append(out, listener{"proxy", host, port})
	}
	for _, inbound := range st.Inbounds {
		var config struct {
			Protocol string          `json:"protocol"`
			Listen   string          `json:"listen"`
			Port     json.RawMessage `json:"port"`
		}
		if err := json.Unmarshal(inbound.Config, &config); err != nil {
			continue // Xray accepted the config; a shape we don't parse must not block it
		}
		if config.Protocol == "wireguard" {
			continue // WireGuard opens UDP itself; it has no TCP listener to probe.
		}
		port, ok := singlePort(config.Port)
		if !ok {
			continue // no single TCP port: a range, a list, a unix socket or port 0
		}
		if strings.HasPrefix(config.Listen, "/") || strings.HasPrefix(config.Listen, "@") {
			continue // a unix socket, not a TCP address
		}
		host := config.Listen
		if host == "" {
			host = "0.0.0.0"
		}
		out = append(out, listener{"inbound " + inbound.Tag, host, port})
	}
	return out
}

// singlePort reads Xray's port field, which may be a number or a quoted number. Ranges
// and lists are left to Xray: probing every port in them is not what a startup check is
// for.
func singlePort(raw json.RawMessage) (int, bool) {
	text := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if text == "" || text == "null" || strings.ContainsAny(text, "-,") {
		return 0, false
	}
	port, err := strconv.Atoi(text)
	if err != nil || port <= 0 || port > 65535 {
		return 0, false
	}
	return port, true
}

// WaitFree waits until Busy reports nothing, or timeout passes. A stop that answers a
// supervisor is not the same as a process that has closed its listeners: launchd's
// bootout and systemd's stop return while the old daemon is still tearing Xray down, so
// whoever starts the replacement has to wait for the ports, not for the job to vanish.
// WaitFree waits until Busy reports nothing, or timeout passes.
func WaitFree(st store.State, timeout time.Duration) error {
	return WaitFreeContext(context.Background(), st, timeout)
}

// WaitFreeContext waits until Busy reports nothing, ctx is cancelled, or timeout passes.
func WaitFreeContext(ctx context.Context, st store.State, timeout time.Duration) error {
	if err := Busy(st); err == nil {
		return nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return Busy(st)
		case <-tick.C:
			if err := Busy(st); err == nil {
				return nil
			}
		}
	}
}

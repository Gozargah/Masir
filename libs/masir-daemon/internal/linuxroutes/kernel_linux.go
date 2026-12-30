package linuxroutes

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/tunroute"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// New returns a Manager for this machine's routing.
func New() *Manager {
	m := newManager(system{})
	m.notes = paths.PrivilegedRunDir
	return m
}

// system talks to the kernel over netlink, for which CAP_NET_ADMIN is enough.
type system struct{}

func family(v6 bool) int {
	if v6 {
		return netlink.FAMILY_V6
	}
	return netlink.FAMILY_V4
}

func (system) rules(v6 bool) ([]rule, error) {
	list, err := netlink.RuleList(family(v6))
	if errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.EOPNOTSUPP) {
		return nil, errNoFamily
	}
	if err != nil {
		return nil, err
	}
	rules := make([]rule, 0, len(list))
	for _, l := range list {
		r := rule{v6: v6, priority: l.Priority, mark: l.Mark, not: l.Invert, table: l.Table}
		if l.Mask != nil {
			r.mask = *l.Mask
		}
		if l.Src != nil {
			if a, ok := netip.AddrFromSlice(l.Src.IP); ok {
				bits, _ := l.Src.Mask.Size()
				r.from = netip.PrefixFrom(a, bits)
			}
		}
		r.noDefault = l.SuppressPrefixlen == 0
		r.other = l.Dst != nil || l.IifName != "" || l.OifName != "" || l.Tos != 0 || l.TunID != 0 ||
			l.Goto >= 0 || l.IPProto != 0 || l.Sport != nil || l.Dport != nil || l.UIDRange != nil ||
			l.SuppressPrefixlen > 0 || l.SuppressIfgroup >= 0
		rules = append(rules, r)
	}
	return rules, nil
}

func netlinkRule(r rule) *netlink.Rule {
	n := netlink.NewRule()
	n.Family, n.Priority, n.Table, n.Invert = family(r.v6), r.priority, r.table, r.not
	if r.mask != 0 {
		n.Mark, n.Mask = r.mark, &r.mask
	}
	if r.from.IsValid() {
		n.Src = &net.IPNet{IP: r.from.Addr().AsSlice(), Mask: net.CIDRMask(r.from.Bits(), r.from.Addr().BitLen())}
	}
	if r.noDefault {
		n.SuppressPrefixlen = 0
	}
	return n
}

func (system) addRule(r rule) error {
	if err := netlink.RuleAdd(netlinkRule(r)); !errors.Is(err, unix.EEXIST) {
		return err
	}
	return nil
}

func (system) delRule(r rule) error {
	if err := netlink.RuleDel(netlinkRule(r)); !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}

func tableRoutes(v6 bool) ([]netlink.Route, error) {
	return netlink.RouteListFiltered(family(v6), &netlink.Route{Table: tunroute.Table}, netlink.RT_FILTER_TABLE)
}

func (system) setDefault(v6 bool, tun string) error {
	link, err := netlink.LinkByName(tun)
	if err != nil {
		return err
	}
	routes, err := tableRoutes(v6)
	if err != nil {
		return err
	}
	for _, r := range routes {
		if r.LinkIndex == link.Attrs().Index {
			return nil
		}
	}
	everything := &net.IPNet{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)}
	if v6 {
		everything = &net.IPNet{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)}
	}
	return netlink.RouteReplace(&netlink.Route{LinkIndex: link.Attrs().Index, Dst: everything, Table: tunroute.Table})
}

func (system) clearTable(v6 bool) error {
	routes, err := tableRoutes(v6)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range routes {
		if err := netlink.RouteDel(&r); err != nil && !errors.Is(err, unix.ESRCH) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (system) addresses(tun string) ([]netip.Addr, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var found []netip.Addr
	for _, iface := range ifs {
		if iface.Name == tun || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap().IsGlobalUnicast() {
				found = append(found, ip.Unmap())
			}
		}
	}
	return found, nil
}

func (system) watch(ctx context.Context, changed func()) {
	go listen(ctx, changed, unix.NETLINK_NETFILTER, unix.NFNLGRP_NFTABLES)
	listen(ctx, changed, unix.NETLINK_ROUTE, unix.RTNLGRP_IPV4_RULE, unix.RTNLGRP_IPV6_RULE)
}

func listen(ctx context.Context, changed func(), protocol int, groups ...uint) {
	s, err := nl.Subscribe(protocol, groups...)
	if err != nil {
		return // the regular check still runs
	}
	defer context.AfterFunc(ctx, s.Close)()
	for {
		_, _, err := s.Receive()
		if ctx.Err() != nil {
			return
		}
		changed()
		if err != nil {
			// Usually there were more changes than the socket had room for.
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

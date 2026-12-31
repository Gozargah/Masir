# Linux TUN routing

While the tunnel runs, the traffic that this machine starts goes into it, and the
connections that others open to this machine stay outside. That matters most on a server:
if the replies of its SSH server went into the tunnel, nobody could log in anymore.

The daemon does this itself (`libs/masir-daemon/internal/linuxroutes`), so on Linux Masir
doesn't use Xray's `autoSystemRoutingTable`, which adds a default route with metric 1 to
the main table. That route also took the replies, and lost to a default route without a
metric.

## Rules

The tunnel's default routes are in a table of their own, 7353. The main table isn't
changed. Three rules come right before the main table's:

```
32763: from all fwmark 0x353 lookup main
32764: not from all fwmark 0x2000/0x2000 lookup main suppress_prefixlength 0
32765: not from all fwmark 0x2000/0x2000 lookup 7353
```

- Xray's own sockets carry the mark `0x353` and use the main table. They are bound to the
  physical interface as well.
- Other traffic uses the main table without its default routes, so the local network and
  containers stay reachable. The rest goes into the tunnel, whatever the metric of the
  default routes that main has.
- A packet with the bit `0x2000` meets neither rule. It is routed as if Masir weren't
  there, including by rules that the machine has of its own, such as one per network card.

The nftables table `inet masir_tun` sets that bit on replies: packets of a connection
whose first packet came in from outside, unless it came out of the tunnel. This covers
services of the machine and connections that it forwards, such as a container's published
port. A connection that a container opens goes into the tunnel.

A kernel without the `inet` family gets the same rules in a table `ip masir_tun`, and in
`ip6 masir_tun` if it has IPv6. The rules need nftables' `ct` expressions with connection
marks, for which nothing can stand in: without the marks, some of what belongs in the tunnel
would leave outside. Where the kernel lacks them, it is as [without nft](#without-nft).

This is how `wg-quick` does it. The alternative, a copy of the default route for replies
beside Xray's route in main, would have to follow each DHCP change, and needs something
else for a default route without a metric.

## Existing connections

On a machine without a firewall, the kernel tracks connections only once the table is
there, and can't tell who opened an older one. The daemon therefore reads which ports have
a service when it adds the table. Connections to those stay outside the tunnel. What the
machine itself had opened moves into the tunnel, which ends it.

The table is added before the routes and removed after them: Xray answers a packet of a
connection that it doesn't know with a reset. It is added before the DNS table too, since
that one makes the kernel track connections, which must not begin without these rules.

## Others

- **Other VPNs.** Rules with a lower number win, as they did before. A full tunnel of
  `wg-quick`, or a Tailscale exit node, takes the traffic first; `masir connect` and
  `masir doctor` say so. OpenVPN's two half default routes win as well, since they are more
  specific.
- **Tailscale** sends its own packets to the main table with a rule at 5210. While that rule
  is there, Masir adds the same pair for its mark (`0x80000`) at 5208 and 5209, so that its
  connections still go through the tunnel.
- **Marks.** Masir adds a bit and keeps the rest of a mark. Where a rule of somebody else
  compares that bit too, packets with their mark are left alone.
- **Strict reverse path filter** (`rp_filter=1`). The kernel then drops a packet if the way
  back is another interface. Masir marks incoming packets too and turns on
  `net.ipv4.conf.all.src_valid_mark` until the tunnel stops.

## Latency measurements

A latency measurement is of the real network. It never goes through masir's own tunnel, also
not while that runs: a measurement through the selected server would say nothing about
another one.

The daemon measures in a helper process, which is the same executable started again
(`libs/masir-daemon/internal/xray/probe*.go`). As in the daemon, each socket that Xray opens
there gets the mark `0x353` (`mark_linux.go`), so rule 32763 sends it to the main table and
the DNS table lets it pass. The helper isn't bound to the physical interface, so the mark is
all that keeps it out. A config can set a mark of its own (`sockopt.mark`), which Xray applies
later; while the tunnel runs, the helper removes that.

What this doesn't cover is the name of a server. The helper asks the system's resolver, and
that is Masir's while the tunnel runs. The fastest of two requests counts, and the second one
uses the connection of the first, so the lookup isn't part of the result.

Another VPN that takes the machine's traffic takes the measurements too.

## IPv6

Masir has no IPv6 of its own: the tunnel takes IPv6 in to refuse it, so that programs use
IPv4 at once instead of going around the tunnel. Where IPv6 is off, there is nothing to take
in, and the kernel refuses what Masir would set up for it. Then the tunnel gets no IPv6
address, route or rule:

- with the sysctl `net.ipv6.conf.default.disable_ipv6=1`, which `all` sets as well;
- with the kernel parameter `ipv6.disable=1`, or a kernel without IPv6.

If only new interfaces have it off and another one has an address, the daemon turns it on for
the tunnel. The hold during an update doesn't do that: such a machine's IPv6 leaves directly
until the new version runs. When somebody turns IPv6 on or off while the tunnel runs, the
regular check notices within ten seconds.

## Lifecycle

Everything goes away on disconnect and when the daemon stops. After a crash the rules stay,
but the tunnel's table is empty without its interface, so traffic is direct. The next start
or `masir disconnect` removes them ([how it tells them from a running
tunnel's](linux-tun-dns.md#what-a-killed-daemon-left)), and turns `src_valid_mark` off again if
Masir turned it on.

`sudo masir daemon cleanup` does only that, and removes the DNS table too. Use it as long as
Masir is installed. Without Masir, these commands do the same. Other programs can have rules
with these numbers, so each command names the whole rule:

```sh
for f in -4 -6; do
  # the tunnel's rule, and the one for Tailscale
  while sudo ip $f rule del lookup 7353 2>/dev/null; do :; done
  sudo ip $f rule del pref 32764 not fwmark 0x2000/0x2000 lookup main suppress_prefixlength 0
  sudo ip $f rule del pref 32763 fwmark 0x353 lookup main
  # the other one for Tailscale; only there if Tailscale ran
  sudo ip $f rule del fwmark 0x80000/0xff2000 lookup main suppress_prefixlength 0
  ip $f rule show pref 32762
done
sudo nft delete table inet masir_tun
sudo nft delete table inet masir_dns
```

On a kernel without the `inet` family the tables are `ip` and `ip6` ones; `sudo nft list tables`
shows them. "No such file or directory" means that this one wasn't there. The firewall table
`inet masir_tun` is gone already where the daemon could keep it to itself.

- What the loop shows at 32762 is from a time [without `nft`](#without-nft). Remove each rule
  of the form `from <one address> lookup main`, with `-6` for IPv6:
  `sudo ip rule del pref 32762 from <address> lookup main`. Any other rule there isn't Masir's.
- If the file `/run/masir/src-valid-mark` exists, Masir turned that setting on. Turn it off
  with `sudo sysctl net.ipv4.conf.all.src_valid_mark=0`, then delete the file.

A reload of the system's firewall removes the tables of others. A reply that leaves before
the table is back would end its connection, so the table belongs to a process, `nft -i`,
which the daemon keeps running: Linux lets nobody else remove such a table. It needs Linux
5.12; before that the daemon adds a table that was removed, which can be too late for a busy
connection. The process ignores the signal that systemd sends to the whole service, and ends
with the daemon.

systemd-networkd removes routing rules that it doesn't know. The kernel tells the daemon, and
it adds them again at once. It also looks every ten seconds.

## Without nft

Replies can't be marked then. Rules at 32762 send what has one of the machine's own
addresses as its source to the main table:

- TCP services of the machine keep working, and so do existing connections to them.
- Published container ports don't answer, and neither do UDP services that listen on all
  addresses.
- A program that picks the address of the physical interface itself goes past the tunnel.

The same holds if `nft` is there and the kernel refuses the rules. `masir connect` and
`masir doctor` then show nft's error, which the daemon keeps in `/run/masir/reply-marks`, and the
daemon tries again every minute.

The daemon logs this, `masir connect` and `masir doctor` warn, and once `nft` is installed
the daemon marks replies within seconds. The [DNS table](linux-tun-dns.md) comes only with the
next connect, so reconnect after installing it.

## Limits

- A UDP service that listens on all addresses and doesn't choose the source address of its
  answers (OpenVPN without `multihome`, some game servers) answers from the tunnel's
  address, so its clients get nothing. Binding it to the machine's address helps. Services
  that use `IP_PKTINFO`, such as WireGuard and most DNS and QUIC servers, aren't affected.
- Connections that the firewall excludes from tracking (`notrack`) aren't recognised.
- If something else, such as Docker, made the kernel start to track connections while an SSH
  session was open already, the kernel may take that session for one that this machine opened.
  Then it ends when masir connects.
- With the strict reverse path filter, connections that the machine forwards without NAT to
  a public address behind it are dropped.

## macOS and Windows

There Xray adds the routes. Nothing below was tested; it is what the code implies.

- **macOS:** Xray adds routes to the tunnel that cover all addresses and are more specific
  than the default route, which stays. macOS can route a packet by the interface that owns
  its source address, so replies of TCP services probably leave by the right one. Forwarded
  connections (Internet Sharing, virtual machines) and UDP services on all addresses have
  no such help.
- **Windows:** Xray adds default routes with metric 0. Windows by default sends a packet
  only through the interface that owns its source address, so TCP services probably keep
  working too, with the same exceptions.

To test one, use a client that is outside the machine's own network, because the local
network's route hides the problem: a phone on mobile data with a forwarded port, or a
server with a public address.

1. Open an SSH or Remote Desktop session from that client and leave something running that
   prints every second.
2. Connect Masir in TUN mode. The output has to go on.
3. Open a second session. Fetch a page from a web server on the machine.
4. Disconnect. Both sessions have to go on.
5. Repeat with a UDP service that listens on all addresses.

Keep another way in, such as the console, in case it locks you out.

`scripts/lima-test.sh` runs these checks for Linux, with the internet and a container
played by network namespaces.

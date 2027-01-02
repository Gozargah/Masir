# Linux TUN DNS

While the tunnel runs, the daemon points systemd-resolved's link for the TUN at Masir's
loopback listener and makes it the default for every name. Tailscale's link is left alone.
What happens to a lookup after that is the same on every platform; see the policy in
[macOS TUN DNS](macos-tun-dns.md). How the rest of the traffic gets into the tunnel is in
[Linux TUN routing](linux-tun-routing.md).

That isn't enough on its own. systemd-resolved still asks a network's own resolver about
names under that network's search domain, and an application whose lookup failed tries the
name again with that domain added. So `example.com`, when it failed, left as
`example.com.home` in plain text. Programs can also ask the router's address directly,
because the local network's route is more specific than the tunnel's.

The daemon therefore adds one nftables table, `inet masir_dns`. A program that asks the
network's resolver gets Masir's instead, which also keeps DNS working where
`/etc/resolv.conf` names the router. What can't be redirected is refused: IPv6, and
systemd-resolved, whose sockets are bound to a link. The table leaves alone:

- loopback;
- VPN interfaces (Tailscale, WireGuard, OpenVPN), so their DNS keeps working;
- sockets carrying Masir's mark (`0x353`), which Xray needs to look up proxy server names.
  An outbound with its own `sockopt.mark` replaces it, which matters only for a server on
  port 53.

Some kernels are built without the `inet` family, which has IPv4 and IPv6 in one table, or
without `reject`. The daemon then uses the first of these that the kernel takes, each in one
transaction:

1. `inet` with `reject`
2. `ip` and `ip6` with `reject`
3. `inet` with `drop`
4. `ip` and `ip6` with `drop`

With `drop`, a program that isn't redirected may wait for its lookup to time out. The `ip6`
table has no redirect, as the `inet` one has none for IPv6: Masir's resolver listens on
127.0.2.2 alone. Where the kernel runs without IPv6 there is no `ip6` table. Where it has
IPv6 and takes none of these, the tunnel doesn't start, not with systemd-resolved either: IPv6
lookups could leave in plain text. The daemon logs which form it uses when it
isn't the first, and one line with nft's error when none works.

Routing rules can't do this: Linux ignores a failed route for a socket bound to a link,
which is how systemd-resolved asks.

Without systemd-resolved there is no link to configure. Programs then ask the servers in
`/etc/resolv.conf` themselves: Xray answers what goes into the tunnel, and the table brings
the rest to Masir. The table is required there. Without `nft` either, the tunnel doesn't
start, because lookups to the router would leave in plain text. If `/etc/resolv.conf`
names only the stopped systemd-resolved, nothing could answer, so the tunnel doesn't start
either. An `/etc/resolv.conf` that names only IPv6 resolvers gets no answers, since IPv6
can't be redirected.

A reload of the system's firewall can remove the table. The daemon checks every two seconds
that it is still there and adds it again, with systemd-resolved as well as without.

The table goes away with the tunnel, except while an update restarts the service: then it
stays until the new daemon replaces it, or until `masir daemon hold` gives up
([updates](updates.md#traffic-while-the-service-restarts)). After a crash it stays until the
daemon starts again, so lookups fail rather than leak. The service restarts by itself. If a
daemon that somebody started with `sudo` is killed, none with those rights comes after it, and
names stop resolving. `masir status` and `masir doctor` say so, and `masir disconnect` removes
the table and the [routing rules](linux-tun-routing.md#lifecycle) as root, through
`masir daemon cleanup`. By hand it is `sudo nft delete table inet masir_dns`, or `ip` and `ip6`
in place of `inet` where the kernel has no such tables (`sudo nft list tables` shows them).

Limits:

- Names that only the local network knows (`printer.home`) don't resolve while the tunnel
  is up, as on Windows and macOS. That includes the sign-in page of a hotel's network, if it
  has such a name. The system's check for one is answered: while the tunnel is silent, Masir asks
  the network's resolver for a few [listed names](captive-portals.md), on a socket with its mark.
- The packages depend on `nftables`. Without the `nft` command (a command-line install on a
  minimal system) the tunnel still works beside systemd-resolved, and the daemon logs that
  it can't block these lookups. Installing `nft` while connected isn't enough for them: the
  daemon marks [replies](linux-tun-routing.md#without-nft) with it within seconds, but adds
  this table only at the next connect.
- A program that binds its DNS socket to a network link gets no answer.
- If Tailscale sends a private domain to a nameserver on the local network, Masir answers
  that lookup, so names only that server knows don't resolve.
- Traffic forwarded for containers and virtual machines isn't filtered.

`scripts/lima-test.sh` counts the DNS packets that leave while connected and after
disconnecting. To see it yourself, run `tcpdump -ni eth0 port 53` and look
up a name that doesn't exist.

## What a killed daemon left

`status`, `doctor` and `disconnect` run without root, which alone can list the firewall's
tables. So the daemon keeps a note, `/run/masir/dns-rule`, for as long as its table may be
there. With the note, masir asks an address that nobody has (192.0.2.53) for the root's name
servers: the table sends that to Masir's resolver, where the system refuses it at once. After
a reload of the firewall the table is gone, and nothing comes back, or an answer from a router
that answers every DNS packet. The routing rules can be listed by anybody.

Nothing counts as left over, and `masir daemon cleanup` refuses to remove anything, while

- a process has `/run/masir/dns.lock`: every daemon does while its tunnel is up, whoever it
  serves, and the system drops it with the process;
- a process has `/run/masir/hold.lock`: an update holds traffic for the next daemon;
- something listens on 127.0.2.2:53: a daemon from before the first lock;
- the service is installed and not stopped for good (`service.Ended`). systemd calls it
  `inactive` or `failed` then, and `activating` between a crash and its restart. OpenRC keeps it
  started while its supervisor lives, which covers that time too.

Who has a lock is in `/proc/locks`, which needs no rights. The cleanup takes `dns.lock` itself,
so no daemon can set up a tunnel meanwhile, and looks at the rest again after it has it.

`masir connect` says what it found before a tunnel comes up over it, on trial or not. The daemon
with the rights for the tunnel repairs it as it starts; in proxy mode nothing asks for root, so
masir only says how. A daemon that is killed while its tunnel is on trial leaves the same, and
its tunnel is saved as off.

`scripts/lima/leftover-test.sh` kills daemons in a guest and checks all of this, and
`scripts/lima/container-test.sh` kills one in a container that has no service manager.

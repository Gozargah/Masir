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
daemon that somebody started with `sudo` crashes, one without those rights can't remove the
table; `sudo nft delete table inet masir_dns` removes it by hand.

Limits:

- Names that only the local network knows (`printer.home`) don't resolve while the tunnel
  is up, as on Windows and macOS.
- The packages depend on `nftables`. Without the `nft` command (a command-line install on a
  minimal system) the tunnel still works beside systemd-resolved, and the daemon logs that
  it can't block these lookups.
- A program that binds its DNS socket to a network link gets no answer.
- If Tailscale sends a private domain to a nameserver on the local network, Masir answers
  that lookup, so names only that server knows don't resolve.
- Traffic forwarded for containers and virtual machines isn't filtered.

`scripts/lima-test.sh` counts the DNS packets that leave while connected and after
disconnecting. To see it yourself, run `tcpdump -ni eth0 port 53` and look
up a name that doesn't exist.

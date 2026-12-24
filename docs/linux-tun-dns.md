# Linux TUN DNS

While the tunnel runs, the daemon points systemd-resolved's link for the TUN at Masir's
loopback listener and makes it the default for every name. Tailscale's link is left alone.
What happens to a lookup after that is the same on every platform; see the policy in
[macOS TUN DNS](macos-tun-dns.md).

That isn't enough on its own. systemd-resolved still asks a network's own resolver about
names under that network's search domain, and an application whose lookup failed tries the
name again with that domain added. So `example.com`, when it failed, left as
`example.com.home` in plain text. Programs can also ask the router's address directly,
because the local network's route is more specific than the tunnel's.

The daemon therefore adds one nftables table, `inet masir_dns`, that refuses port 53 on
every interface except:

- loopback;
- VPN interfaces (Tailscale, WireGuard, OpenVPN), so their DNS keeps working;
- sockets carrying Masir's mark (`0x353`), which Xray needs to look up proxy server names.

Routing rules can't do this: Linux ignores a failed route for a socket bound to a link,
which is how systemd-resolved asks.

The table goes away with the tunnel. After a crash it stays until the daemon starts again,
so lookups fail rather than leak; `sudo nft delete table inet masir_dns` removes it by hand.

Limits:

- Names that only the local network knows (`printer.home`) don't resolve while the tunnel
  is up, as on Windows and macOS.
- The packages depend on `nftables`. Without the `nft` command (a command-line install on a
  minimal system) the tunnel still works, and the daemon logs that it can't block
  these lookups.
- Traffic forwarded for containers and virtual machines isn't filtered.

`scripts/lima-test.sh` checks that the network's resolver is out of reach while connected
and back after disconnecting. To see it yourself, run `tcpdump -ni eth0 port 53` and look
up a name that doesn't exist.

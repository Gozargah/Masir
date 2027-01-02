# macOS TUN DNS

Masir runs a loopback DNS listener at `127.0.0.1:53`. The privileged daemon sets
enabled physical network services in the current network location to use that
listener while Masir's TUN runs. The listener forwards every query to the TUN
DNS endpoint derived from the TUN gateway (`198.18.0.1/30` -> `198.18.0.2:53`),
where Xray's `dns-out` applies the DoH-over-proxy and IPv4-only policy.

A loopback resolver is also what lets Masir coexist with Tailscale. Tailscale's
macOS DNS proxy reads the system base resolver (`127.0.0.1`), and its `netns`
code deliberately does not bind loopback connections to a physical interface.
When Tailscale is the primary resolver it answers MagicDNS and split-DNS names
locally and forwards every other query to Masir's loopback listener. When
Tailscale is stopped or split-only, the OS reaches the same listener directly.
Masir does not need to modify Tailscale's settings or parse its domains.

## Connection and recovery

Before changing system DNS, the daemon binds the loopback listener (UDP and
TCP), verifies that the TUN DNS endpoint routes through the TUN interface, and
checks the route to that endpoint. Upstream DNS failures do not prevent
installing the override; the listener answers SERVFAIL and never falls back to
physical DNS, except for the name of the system's own
[sign-in check](captive-portals.md) while the tunnel is silent.

Masir then uses SystemConfiguration to replace `ServerAddresses` for enabled
physical network services in the current network location, including Wi-Fi,
Ethernet and tethering; PPPoE over a physical interface counts. VPN services and
domain-specific resolvers are left alone. Other DNS properties, including search
domains, are preserved. A service that has no DNS protocol yet gets one added,
and a DNS protocol that is inactive (`__INACTIVE__`) is re-enabled for the
override.

An update is the exception: while `masir daemon hold` keeps traffic in
([updates](updates.md#traffic-while-the-service-restarts)), the stopping daemon leaves the
override and its journal, and the next one takes both over without restoring in between.
Names don't resolve meanwhile. If no tunnel comes up, the hold or the new daemon restores
from the journal.

Original **configured** addresses are recorded by service UUID in
`/var/db/masir-dns/recovery.json`, before preferences are committed. The record
also carries whether the protocol was inactive and whether Masir had to create
it. No configured addresses means automatic DNS; recovery removes the override,
restores an inactive protocol to inactive and deletes a protocol Masir added,
rather than saving an old DHCP server as a manual address. The directory is
root-owned and a machine-wide lock prevents concurrent daemons from owning DNS.
After a committed change Masir flushes the macOS DNS cache so lookups do not
answer from entries cached before the override.

SystemConfiguration notifications handle new services, network-location changes,
DHCP/network changes and wake. Services leaving the current location have their
original DNS restored. The manager restores before replacing/removing the TUN,
on power-off (including Always-on Proxy), shutdown, and update/restart. An idle or
proxy-only privileged daemon also recovers a journal left by a previous crash.
If restoration fails, the journal remains for the next recovery attempt.

Restoration only changes a service whose configured addresses still match the
Masir override. If the user, administrator or another VPN replaces those addresses
while connected, Masir logs a warning and leaves that service alone until the TUN
reconnects; that service may then resolve outside Masir. This avoids fighting
external configuration and overwriting a person's new settings at disconnect.

## Slow and lossy networks

This part and the next are the same on macOS, Windows and Linux. An app shows a failed lookup
as "name not resolved", so a lookup tries hard before it fails
(`patches/xray-dns-retry.patch`), and always over DoH through the proxy:

- Without an answer after 1.5 seconds, and again after 5, it also asks over a second
  connection, which then stays ready. The first answer counts, and a silent connection is
  replaced.
- When a new connection brings its first answer, the lookups that still wait on a silent one
  ask over it at once.
- An address that expired within the last day is used when no new answer comes within a
  second. A new answer always wins, also one that says the name is gone.
- It fails after eight seconds, where Xray's default is four.

## Changing networks and sleep

Lookups share one connection to the DoH server, and XHTTP, gRPC and QUIC share theirs to
the proxy server. When the computer moves to another network, those connections often die
without being closed. Xray notices after a minute of silence.

`internal/xray/reconnect.go` therefore replaces the connection for DNS and the outbounds,
so that new connections start afresh, when:

- an address of this computer is gone (checked every two seconds; the tunnel's own
  addresses don't count, and neither does a new address);
- the computer slept, which shows as a check that comes more than 15 seconds late;
- DNS is silent: for 2.5 seconds after a lookup began the DNS server sends nothing at all, and
  a question of Masir's own gets nothing within another 1.5. The second question tells a dead
  connection from a name that has trouble of its own. A lookup that got an expired address
  counts too: the connections to the proxy server are as dead as DNS's. This covers what the first two miss,
  such as a router that restarted, or a system that keeps an address while its network is down.

Then `internal/xray/recover.go` doesn't rest until DNS answers. A server can't announce that it
is back, so there is always a question on its way to it:

- Every four seconds without an answer it opens new connections and asks again. A server that
  refuses at once is asked every second. If the DNS server sends anything, the line is only
  slow, and the connections stay.
- After two minutes, or without a network address, it asks every 12 seconds, and sooner when a
  server sends something again.
- A new address is tried at once, and the two minutes begin again.
- Only a real answer ends it. Its question asks for a random name under `.invalid`, which
  exists nowhere, so no cache can answer it, and goes past the static hosts of a provider.

Connections that got stuck on a dead server can take minutes to end. While it tries, Masir
closes an outbound of its own after two more tries if the server sent nothing meanwhile. The
outbound from before is left alone, since its connections may only be paused.

What DNS already found stays in its cache. Connections already open keep the outbound they
use until they end, so one that still works isn't cut. WireGuard is the exception: two
tunnels with one key would take the server's session from each other, so the old one
closes at once. It is replaced only after a network change or sleep. Lookups still never
fall back to plain or direct DNS; the system's [sign-in check](captive-portals.md) is the one
exception, and isn't part of this. The daemon's log says `opening new connections`, why, and
which servers sent nothing back, then `DNS answers again after` how long.

## Scope and limitations

This manages ordinary unicast system DNS. It is not a DNS kill switch. Because
the OS resolver points at Masir's loopback listener, a daemon crash leaves DNS
unavailable until the service restarts, rather than leaking to physical DNS.
Startup route checks do not eliminate handover races or verify upstream
availability.

`dnsServers` is the plain DNS list for proxy server names, which must resolve before the proxy
works, while `dohDns` is the encrypted upstream for every other lookup.

Scoped/supplemental DNS (including corporate VPN and `/etc/resolver` rules),
Bonjour/multicast DNS, application-owned encrypted DNS and Private Relay require
separate policy. Local-only names may require disconnecting or using an appropriate
split-DNS configuration. The page of a network that wants a sign-in may too; see
[Networks that want a sign-in](captive-portals.md).

The policy itself lives in Xray's shared DNS outbound (`dnsOutbound` in
`internal/compose`) and is the same on every platform:

- A/AAAA queries are answered by DoH through the proxy.
- HTTPS/SVCB queries get an empty answer. Browsers send one beside almost every address
  lookup, and it carries the site's name. Without it they connect normally; they don't
  get Encrypted Client Hello keys, which would also hide the name domain rules match.
- Other types (SRV, TXT, MX and so on) go to the same DoH server, unchanged, through
  `patches/xray-dns-doh-queries.patch`. They don't use port 53, which some proxy servers
  drop. A failure is answered with SERVFAIL at once. An answer too big for an app that
  asked over UDP comes back marked truncated, and the app asks again over TCP.
- With no server selected, DoH goes direct. It stays encrypted.

## Verification

Use `scutil --dns` to inspect the effective resolver configuration. Capture UDP and
TCP port 53 on the current physical interface and Masir's actual utun interface.
Compare `dig @127.0.0.1 example.com`, `dig @198.18.0.2 example.com`,
`dig +tcp ...`, and a fresh lookup through `dns-sd -G v4v6 <hostname>` or an
application using the system resolver. Cached answers produce no packets. Verify
Xray's logs show `dns-out` and the intended DoH proxy route. With Tailscale
running, verify `tailscale dns status --json` reports `127.0.0.1` in
`SystemDNS.Nameservers`, MagicDNS names still resolve, and ordinary names still
return the Masir answer.

Exercise automatic/manual DNS, Wi-Fi/Ethernet handover, network locations,
sleep/wake, power-off, daemon restart and a killed-daemon recovery. On disconnect,
check configured DNS preferences as well as `scutil --dns`: automatic DNS should
follow the current network's DHCP data again.

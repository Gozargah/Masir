# Latency probes and the tunnel

A latency probe measures the real network. While Masir's TUN runs, a probe's connections leave
by the physical network and don't go through Masir's own tunnel. Its name lookups don't either,
except on Linux. `masir status` and the app's connection check use the same probes.

Each probe is a helper process that runs Xray without a TUN of its own, so nothing about it
is outside the tunnel by itself. The daemon tells it which interface is its TUN and which
DNS servers to ask.

## Connections

The helper binds each TCP, UDP and ICMP socket to an interface that isn't the TUN, with the
code that Xray uses for the daemon's own sockets. When there is no such interface, the
connection fails. It never falls back to the routes. Sockets to this computer itself
(`127.0.0.1`, `::1`) aren't bound.

- **Linux**: no interface, but the mark `0x353` that the daemon's own sockets have, for which a
  routing rule leads past the tunnel ([Linux routing](linux-tun-routing.md#latency-measurements)).
- **macOS**: `IP_BOUND_IF`, on the interface of the best route to that address that isn't
  the TUN's.
- **Windows**: `IP_UNICAST_IF` and `IPV6_UNICAST_IF`, on the interface that Xray picks for
  itself: the default route that isn't the TUN's, Wi-Fi first. Masir's WFP filter permits
  its own executable on every interface. The filter therefore doesn't block a probe, and it
  doesn't keep one out of the tunnel either; the binding does that.
- **FreeBSD**: a socket can't be bound to an interface, so it gets the second routing table
  (`SO_SETFIB`), as the daemon's own do. That table only has the machine's default route and
  its gateway's network, never a way into the TUN ([FreeBSD](freebsd.md)).

The TUN is looked up by name for every socket, because applying a change can recreate it
with another index. If it is gone, the helper stops and the daemon measures once more with
the TUN there is then, or without one. A probe that began without a TUN is also measured
again when one has started by its end. Its first connections may have entered the new tunnel.

## Name lookups

The system's resolver leads into the tunnel: to Masir's listener on macOS, through the
DNS Client service, which the WFP filter keeps inside, on Windows, and to the TUN's own
address on FreeBSD. A probe asks the plain
servers in the `dnsServers` setting ("Bootstrap DNS") instead, over bound sockets, as the
running Xray does for the names of proxy servers. If those servers can't be reached, the
lookup fails and doesn't use the system's resolver. Without the TUN, probes use the system's
resolver as before.

On Linux a probe still asks the system's resolver, which is Masir's while the tunnel runs. The
time a lookup takes isn't measured, but where names don't resolve in the tunnel, a server with a
name can't be measured.

On the other systems the direct probe can work while names don't resolve inside the tunnel.
`masir status` and the app's connection check look a name up on their own for that.

## Limits

- With Mobile Hotspot or Internet Connection Sharing on, Windows ignores the binding on the
  shared interface. This is also true for Xray's own connections, which logs a warning.
- A build with stock Xray doesn't bind probes. `scripts/with-xray.sh` makes the build Masir
  ships.

## Checking it on Windows

The tests read the socket options back on a Windows runner, but no test there opens a real
tunnel. To confirm the whole path you need a Windows computer with Wireshark, a network with
IPv4, and two servers in Masir: **A**, and **B** with a host name as its address that no
other server uses.

1. Install the build and its service. Run `masir use A`, then `masir connect`, and check
   that `masir status` shows the tunnel.
2. Note the DNS servers from `masir settings get dnsServers`, the host name of B, and its
   addresses: `Resolve-DnsName <host of B> -Server 1.1.1.1`.
3. Find the TUN with
   `Get-NetAdapter | Where-Object InterfaceDescription -like 'Masir*'`. Its name looks like
   `utun123`.
4. In Wireshark, capture on the TUN and on the physical adapter (Wi-Fi or Ethernet), in two
   windows, both with this display filter:
   `ip.addr == <address of B> || ipv6.addr == <IPv6 address of B> || dns.qry.name contains "<host of B>"`.
   Leave out the IPv6 part if B has none. If the TUN isn't in Wireshark's list, use
   `pktmon start --capture --comp <id>` with the id from `pktmon list`.
5. Run `masir sub test <subscription of B>`, or test B in the app.

It passes when all of these hold:

- The physical adapter shows a DNS query for B's host name to one of the servers from step
  2, and then the connection to B's address.
- The TUN shows neither.
- The test reports a latency for B.

It fails when the TUN shows a query for B's name or a packet to B's address. If the test
reports `iface not found`, Masir found no physical interface; keep the output of
`Get-NetRoute -DestinationPrefix 0.0.0.0/0,::/0`.

Then repeat step 5 in these cases:

- With a server that uses UDP (Hysteria, WireGuard, or XHTTP over HTTP/3).
- On a network with IPv6, with a server that has only an IPv6 address.
- With a subscription of many servers, while you run `masir disconnect` and `masir connect`.
  The test finishes, and doesn't leave a run of servers that failed with
  `probe TUN interface disappeared`. A connection that was open at that moment can fail.

On macOS the same check works with `tcpdump -ni en0` and `tcpdump -ni utun10`, and the same
filter terms.

# Patched Xray builds

`patches/xray-xicmp-outbound-interface.patch` applies to the Xray-core version
pinned in `libs/masir-daemon/go.mod` (`cb0b20ee851d`, the v26.12.22 release). Like the MyGo patches, it is
applied to a downloaded source copy; the upstream module is not vendored.

What the patches change for somebody who runs masir's config with an unpatched Xray is in
[the config `masir get-config` prints](xray-config.md).

The patch applies outbound socket controllers to XICMP's IPv4 and IPv6
sockets. Each peer, including its IPv6 zone, gets its own socket. A single
required peer opens at dial time so setup errors reach the caller. Optional
peers open on first use. Bindings refresh on the first write after ten seconds
or on the next write after a send fails. A failed periodic refresh can reuse
the live socket. Retired sockets drain replies for two seconds after their last
active send. Raw ICMP IDs remain reserved until their sockets close, then
become available for reuse. Reads honor deadlines before a socket opens and
return EOF after the connection closes.

The patch also gives the process one dialer controller for this binding, which follows the
TUN that runs. Stock Xray adds a controller at every TUN start and can't remove it, so from
the second connect on each socket was bound twice. Linux refuses that without
`CAP_NET_RAW`, which the systemd unit doesn't have: the tunnel came up and nothing passed.
Sockets are no longer bound once the TUN closes.

On macOS, binding selects a matching non-TUN route, respecting interface scope
and including connected LAN and local host routes. With Masir's TUN off, probes use
normal system routing, including routes owned by other VPNs; with it on, see
[latency probes](latency-probes.md). On
Linux, automatic binding uses a scoped IPv6 peer's zone first, then the
peer address family's default route for unscoped peers. Explicit interface
settings take precedence.

`scripts/with-xray.sh` prepares a patched copy in an ignored `.xray-patched.<hash>`
directory and runs a command with a private Go workspace replacing only Xray-core. It
preserves the caller's working directory, uses the repository's Go toolchain, and removes
the workspace on exit. Tracked module/workspace files and the module cache are not edited.
Nested invocations reuse the prepared source.

The copy stays for later runs, because its path is part of Go's build and test cache keys:
a new path each time recompiled Xray and threw away every cached test result. The hash
covers the Xray version, the patches and the script, so a change to any of them prepares a
new copy, and a run removes the copies no running command uses. The copy is read-only; to
try something in Xray, change a patch rather than the copy.

Use the normal Make targets for patched CLI/desktop builds and project checks:

```sh
make build
make gui-local
make test
make test-race
```

The desktop build/dev scripts, Lima tests, and CLI release/snapshot workflows
also enter the preparer. To run a focused command with the patch:

```sh
sh scripts/with-xray.sh go test ./libs/masir-daemon/internal/xray
sh scripts/with-xray.sh go build -o dist/masir ./apps/masir
```

On macOS and Windows the probe helper detects the added `BindSocket` API through a small
interface. A prepared-build regression test requires that capability to exist.
Stock Xray builds retain their no-op helper, while prepared builds install the
binding regardless of caller-supplied build tags. The preparer does not inspect
or modify `GOFLAGS` or `-tags`; Go handles their quoting and validation directly.

`make test`/`make test-race` and CI also run the patched dependency's XICMP and
TUN packages. ICMP integration tests skip only when socket support is denied or
unavailable; CI enables Linux ping sockets and sets `XRAY_REQUIRE_ICMP=1` so
these assertions must run on capable macOS/Linux jobs. The full upstream suite
additionally needs GeoIP/GeoSite fixtures in the prepared module's `resources`
directory; it has known public DNS/ECH
failures and races that reproduce on unmodified upstream. The targeted patched
packages and Masir checks pass.

When upgrading Xray, the preparer fails if the patch no longer applies. Rebase
the patch, run the project and patched-dependency tests, and verify an XICMP
probe with TUN enabled. Remove the patch and conditional API use when upstream
provides the equivalent socket controller behavior and binding API.

`patches/xray-probe-windows-binding.patch` adds `SetExcludedTunIndex` on Windows, which the
patch above has for macOS. A probe helper names the daemon's TUN with it, and then binds its
sockets with the same code as the daemon.

`patches/xray-wfp-tailscale-dns.patch` permits DNS traffic to Tailscale's
MagicDNS service addresses (`100.100.100.100`, `fd7a:115c:a1e0::53`) through the
Windows WFP DNS block, while leaving the block in place for other outside-TUN
DNS.

`patches/xray-dns-doh-queries.patch` lets the DNS outbound hijack every query type, not
only A and AAAA: the message goes unchanged to the DoH server and its answer comes back.
Masir needs this for SRV, TXT, MX and similar lookups. Forwarding them to port 53, which
stock Xray can do, fails on proxy servers that drop that port. A failed lookup is answered
with SERVFAIL, and an answer larger than a UDP client accepts is marked truncated so that
it asks again over TCP. `internal/xray/live_dns.go` passes the calls to the current client.

`patches/xray-dns-retry.patch` keeps lookups working on a slow or lossy line. Stock Xray asks
once, over one shared connection, so a single silent connection fails every lookup. With the
patch a lookup asks again over a second connection after 1.5 and 5 seconds, and the first
answer counts. A connection's first answer also makes the lookups that wait on a silent or
replaced one ask over it at once. An expired address, where the server's settings allow it, is used only when no
new answer comes within a second. `ResetConnections` lets the daemon open new connections
after sleep or a network change without emptying the cache. Without the patch the daemon
replaces the whole DNS client instead.

`patches/xray-tun-block-ipv6.patch` makes Xray's TUN stack refuse IPv6 TCP
connections with RST (and drop other IPv6 packets) when Masir sets
`MASIR_TUN_BLOCK_IPV6=1`. Masir's DNS is IPv4-only, and this lets IPv6-preferring
applications fall back to IPv4 immediately instead of waiting for a proxy with no
IPv6 egress. Tailscale's more specific IPv6 routes bypass Masir's TUN.

`patches/xray-tun-cloexec.patch` sets close-on-exec on the macOS TUN, kqueue and
route sockets and on Linux's `/dev/net/tun` descriptor. Masir's latency probes
run as child processes; an inherited utun or TUN descriptor kept the old
interface and its routes alive after a quick disconnect, so the immediate
reconnect picked a new interface name whose routes conflicted with the stale
one and failed the macOS DNS check or left Linux's stale interface behind. The
macOS sockets are created under `ForkLock` with `FD_CLOEXEC`; Linux opens the
TUN with `O_CLOEXEC`. A probe spawned during setup cannot inherit them.

`patches/xray-tun-loss-test.patch` changes only a test. `TestTCPLossAgain` slept 5 ms and
expected the stack to still be within the 25 ms it gives an answer. A sleep takes 15 ms or
more on a busy Windows runner, so the stack rightly sent the segment again and CI failed. The
test now sets the time itself.

`patches/xray-tun-windows-retry.patch` shortens the wait for a new Wintun adapter. Windows
lists it in its IP tables a moment after it is created, and Xray slept a whole second before
it asked again, on every connect that met that moment. It now asks again after 10 ms, then
less and less often, for the same 15 seconds.

`patches/xray-local-address-cache.patch` lets app rules match as soon as the TUN has an
address. Before Xray looks for the program behind a connection it checks that the source
address is this machine's, against a list it keeps for a minute. When something had filled
that list just before the TUN started or got another address (a request on the proxy port is
enough), every connection through the TUN counted as another machine's and no app rule
matched until the minute was over. The TUN handler now drops the list once the interface has
its address (`ForgetLocalIPs`), on every system. An address that something else adds, such as
DHCP or a new container bridge, is found within a second: a list older than that is read
again before it says no. So connections forwarded from containers or from the LAN, whose
addresses are never on the list, read it once a second and not each time.

`patches/xray-balancer-observation-races.patch` makes Xray's standard observatory return a
locked copy of its probe results, which routing can read while probes update them. The
observatory also copies the outbound manager's cached tags before sorting them.

`patches/xray-profile-traffic.patch` tracks bytes and active links at the
profile dispatch boundary. The daemon uses those counters to retain
superseded outbound graphs while their links drain and attribute traffic to
the original subscription entry.

`patches/xray-dispatcher-router.patch` lets the dispatcher take any router, not only Xray's.
Since v26.12 Xray builds its parts from fixed types instead of a feature registry, and
Masir puts its own router in front to apply a provider's rules. A build with stock Xray
routes with Xray's router and doesn't apply them. Everything else it swaps
while Xray runs (the DNS client and the observers) needs no patch: `internal/xray/instance.go`
builds the instance around them.

`patches/xray-drain-handlers.patch` lets a removed inbound or outbound finish its open
connections and then close. Since v26.12 a handler takes its connections with it, so
switching servers, or adding the first routing rule (which replaces the proxy port's
inbound), would cut them. A TUN inbound still closes at once.

`patches/xray-freebsd-find-process.patch` finds the program behind a connection on FreeBSD,
where stock Xray has no lookup and app rules never match. It reads the kernel's socket and
open-file lists as `sockstat` does. It also asks for the machine's addresses each time: Xray
keeps them for a minute, and the address of a tunnel that just came up isn't among them, so
app rules were ignored until the minute was over.

`patches/xray-tun-freebsd-escape-routes.patch` keeps FreeBSD's second routing table empty after
a disconnect. The route monitor could write its routes again while the tunnel closed, and they
then named a gateway the next network may not have.

`patches/xray-tun-freebsd-replies.patch` keeps the connections that others open to a FreeBSD
machine outside the tunnel. The system sends their replies into the TUN, as it routes by
destination only. The TUN's reader tells them from what the machine opened itself
(`proxy/tun/replies.go`, tested on every system) and sends them on through raw sockets that use
the second routing table, before Xray's stack sees them. See [FreeBSD](freebsd.md). It also
sets that table up before the TUN's routes and clears it after them, names the interface of a
link-local IPv6 gateway in it (without that every IPv6 connection of Xray's own failed), and
lets the system remove the TUN when the process dies.

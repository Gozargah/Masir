# FreeBSD

masir runs on FreeBSD as a command line and a daemon, on amd64 and arm64. There is no
desktop app. It is tested by hand in a FreeBSD 15.1 arm64 virtual machine; the amd64 build is
compiled and vetted, not run.

Install `sudo` or `doas` first (`pkg install doas`; FreeBSD comes with neither). masir runs as
you and asks through that for the tunnel and the service. Where you log in as root it needs
neither, and serves root.

## The service

`masir daemon enable` installs an rc.d service that starts at boot:

| | |
|---|---|
| Script | `/usr/local/etc/rc.d/masird` |
| Switch | `masird_enable="YES"` in `/etc/rc.conf`, set with `sysrc` |
| Program and geo data | `/usr/local/lib/masir`, owned by root, as on Linux |
| Log | `/var/log/masird.log`, readable by the user it serves; the daemon keeps it small |
| Supervisor | `daemon(8)`; its pid is in `/var/run/masird.pid` |

`service masird start|stop|restart|status` works too. `masir daemon unit` prints the script,
and an update rewrites it when it changed (`masir daemon sync-unit`), so don't edit it.

`daemon -r` starts its program again however it ended, while systemd and launchd leave a
daemon that exited cleanly alone. So the daemon tells its supervisor when an exit was asked
for (`service.EndSupervision`): `masir daemon stop` stays stopped, a crash is restarted within
seconds. An update replaces the binary and re-executes in the same process.

## The tunnel

The interface is `masir0`. FreeBSD has no way to bind a socket to an interface, so Xray sends
its own connections through a second routing table, FIB 1, which holds only the machine's
default route and the network of its gateway. This needs `net.fibs` to be 2 or more. The daemon
raises it when the tunnel starts; where the kernel refuses, add `net.fibs=2` to
`/boot/loader.conf` and restart the computer.

What follows from that:

- FIB 1 is masir's while the tunnel runs. A machine that already uses FIB 1 for something else
  can't run the tunnel beside it.
- Traffic a rule sends direct, to a network behind a second interface, goes to the default
  gateway, because FIB 1 has no route to that network. Local networks the system routes itself
  aren't affected: they don't enter the tunnel.
- IPv6 is refused at once inside the tunnel, as on the other systems, so programs fall back to
  IPv4 without waiting.

App rules work, by name, path and folder. The daemon looks up a connection's program the way
`sockstat` does.

### DNS

The daemon hands the tunnel's address (`198.18.0.1`) to `resolvconf`, exclusively, and takes it
back on disconnect. A hand-written `/etc/resolv.conf` comes back too. There is no loopback
listener, as Linux and macOS have.

- With `resolvconf=NO` or `inclusive_interfaces` in `/etc/resolvconf.conf` the tunnel doesn't
  start, because lookups would leave in plain text. Proxy mode works.
- `local_unbound` forwards to masir, but it checks DNSSEC signatures and masir's answers carry
  none, so signed names don't resolve. Turn the check off in `/var/unbound/conf.d/masir.conf`
  and run `sudo service local_unbound restart`:

  ```
  server:
  	module-config: "iterator"
  ```

  `masir doctor` says so when it happens.
- A program that asks a resolver on the local network itself, not the system's, isn't
  redirected. [Linux](linux-tun-dns.md) catches that with nftables; here, as on
  [macOS](macos-tun-dns.md), it leaves in plain text.
- After a crash the resolver points to a tunnel that is gone, so nothing resolves, until the
  service has started the daemon again. Where none starts, `masir status` and `masir doctor` say
  so, and `masir disconnect` puts DNS back, as on [Linux](linux-tun-dns.md#what-a-killed-daemon-left).
  By hand it is `resolvconf -d masir0`, as root. That is all a killed daemon leaves that matters:
  the kernel takes `masir0` and its routes away with the process, and masir never changes pf.
  Its routes in FIB 1 stay, which nothing else uses. They would mislead a later tunnel on another
  interface, as routers have the same link-local address in every network, so the repair and
  every new tunnel remove them. While the
  service's `daemon(8)` lives, or a tunnel is up, nothing counts as left over.

### Connections from outside

While the tunnel runs, the traffic that this machine starts goes into it, and the
connections that others open to this machine stay outside: an SSH session from another
network goes on when you connect, and new ones work. Nobody has to set anything up.

FreeBSD routes a packet by its destination only, so the replies come out of the tunnel's
interface with everything else. The daemon recognises them there and sends them out again
unchanged, through FIB 1 (`patches/xray-tun-freebsd-replies.patch`). It never touches a
firewall, so this works with pf off, with pf or ipfw on and rules of your own, and across a
reload of them. It is in place before the tunnel's routes and goes away after them. The
interface belongs to the process (`TUNSTRANSIENT`), so a daemon that is killed takes it and its
routes along, and replies leave directly then as well. A release without `TUNSTRANSIENT` keeps
the interface's IPv6 routes until the daemon is back, and IPv6 goes nowhere until then.

What counts as a reply:

- **TCP:** the packets of a connection whose first packet came from outside. For a connection
  that is older than the tunnel, the daemon looks whether a program listens on its port here.
- **UDP:** the packets of an exchange in which the other side was first. The daemon watches the
  first bytes of incoming UDP packets on the interface of the default route (`/dev/bpf`) to
  know that. So a program that binds the machine's own address to reach out, as browsers do
  for WebRTC, still goes into the tunnel.
- **ICMP:** answers to a ping, and errors.
- Connections that this machine forwards, such as to a jail behind a pf `rdr` rule, count as
  well. With IPv6 only the machine's own addresses do.

Limits:

- A UDP service that listens on all addresses and doesn't choose the source address of its
  answers (OpenVPN without `multihome`, some game servers) answers from the tunnel's address,
  so its clients on other networks get nothing. Binding it to the machine's address helps.
- A connection from before the tunnel started whose program has stopped listening ends.
- Protocols other than TCP, UDP and ICMP (GRE, IPsec) aren't recognised.
- A reply passes your firewall twice, on `masir0` and on the way out. pf's states cover both
  as long as they aren't bound to an interface (`set state-policy if-bound`). With a ruleset
  that does that and blocks by default, add `pass out quick on masir0 no state`; without
  it `masir connect` and `masir doctor` warn. They know the rules from when the tunnel came up,
  not from a later reload.
- Replies pass through the daemon, so a large upload from this machine to a client on another
  network costs more CPU and is slower than without the tunnel.
- During an update, connections pause while the new version starts, usually under a second
  and a few on a busy machine, and go on.

If the machine can't open what this needs (raw sockets, in a jail without
`allow.raw_sockets`), the tunnel doesn't start, and the error says why. Without `/dev/bpf` it
starts, UDP services don't answer clients on other networks, and `masir connect` and
`masir doctor` say so.

Three other ways were tried or weighed. pf's `reply-to` works, but only in the main ruleset:
masir would have to edit rules that belong to the administrator, or turn pf on, and a reload
would lock people out. ipfw's `fwd` and `setfib` need a module whose default rule drops
everything, and a `flush` takes them away. Giving the interface FIB 1 (`ifconfig vtnet0 fib 1`)
helps ping only, because a server answers in the table of its own socket.

### Latency tests

A latency test measures the real network and never goes through masir's own tunnel. Its
connections use FIB 1, and it asks the plain DNS servers of the settings (`dnsServers`)
itself, over FIB 1 too, instead of the system's resolver, which is the tunnel. See
[latency probes](latency-probes.md).

### Updates

An update holds traffic while the new version starts, as on the other systems
([updates](updates.md)). `masir daemon hold` has an interface of its own, `masir1`, until the
new daemon has `masir0`. The system's resolver keeps pointing into the tunnel meanwhile: the
daemon that stops leaves an entry `masir-update` in `resolvconf`, which the next one removes.

## Testing

`GOOS=freebsd go vet ./...` in `apps/masir`, `libs/masir-core` and `libs/masir-daemon` runs in
CI. Nothing there runs on FreeBSD, so test a change to the service, the tunnel or DNS in a VM.
Lima has a FreeBSD template (`limactl create --name fbsd-test template:freebsd`). Unit tests
cross-compile:

```sh
sh scripts/with-xray.sh sh -c 'cd libs/masir-daemon &&
  GOOS=freebsd GOARCH=arm64 CGO_ENABLED=0 go test -c -o /tmp/server.test ./internal/server'
```

Copy the binary into the guest beside the package's `testdata` and run it there.
`scripts/lima/cli/build.sh freebsd DIR` builds a signed release to update to, which
`scripts/lima/cli/fixtures.py releases` serves in the guest.

`scripts/freebsd-guest-test.sh` checks the tunnel in a guest that has no masir service and
keeps pf off. Two jails play the router and a client on another network, so it needs no
internet. It checks connections from outside before, during and after the tunnel, across a
crash and with pf across a reload, that nothing is left behind, and that a latency test stays
out of the tunnel:

```sh
sh scripts/with-xray.sh sh -c 'cd apps/masir &&
  GOOS=freebsd GOARCH=arm64 CGO_ENABLED=0 go build -o /tmp/masir .'
limactl copy /tmp/masir build/geo/geoip.dat build/geo/geosite.dat \
  scripts/freebsd-guest-test.sh fbsd-test:/tmp/
limactl shell fbsd-test sudo sh /tmp/freebsd-guest-test.sh
limactl shell fbsd-test sudo env AS=root sh /tmp/freebsd-guest-test.sh
```

The second run is for a machine whose person is root. Both also put the tunnel on trial over SSH
from the client: `masir connect` and the daemon's `start`, `restart` and `enable`, confirmed,
not confirmed, without a terminal, and with pf rules that make the tunnel cut the session off.

`scripts/freebsd-doas-test.sh`, copied and run the same way, is masir for an account that has
`doas` and can't run `sudo`: with `nopass`, with a password typed in a terminal, and without a
terminal. Then sudo refuses that account, or allows it with a password, and masir falls back to
`doas` or says what to do. The last part is an account that has never used sudo, whose lecture comes
before the words that masir looks for. It installs the `doas` package. Each script stops after 15
minutes.

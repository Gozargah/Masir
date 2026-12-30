# FreeBSD

masir runs on FreeBSD as a command line and a daemon, on amd64 and arm64. There is no
desktop app. It is tested by hand in a FreeBSD 15.1 arm64 virtual machine; the amd64 build is
compiled and vetted, not run.

Install `sudo` first (`pkg install sudo`; FreeBSD doesn't come with it). masir runs as you
and asks through sudo for the tunnel and the service.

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

The daemon hands the tunnel's address (`10.10.20.1`) to `resolvconf`, exclusively, and takes it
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
  service has started the daemon again. If the daemon can't start, `sudo resolvconf -d masir0`
  puts DNS back. `masir doctor` recognizes this state without a daemon.

### Connections from outside

While the tunnel runs, a machine on another network can't reach a server on this one: the
reply to a foreign address is routed into the tunnel. Machines on the same network can. This
matters most for ssh to a remote server: **connect to it from its own network, use proxy mode,
or add the rule below first.**

pf can send replies back the way the connection came. With `vtnet0` as the interface and
`192.0.2.1` as its gateway, in `/etc/pf.conf`:

```
pass in quick on vtnet0 reply-to (vtnet0 192.0.2.1) inet from any to (vtnet0) keep state
```

This was tried with TCP, UDP and ping. masir doesn't do it for you: the rule has to stand in
the main ruleset, which belongs to the machine's administrator, and an anchor there isn't
evaluated unless that ruleset names it. Giving the interface FIB 1 instead helps ping only,
since a server answers in the table its own socket uses.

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

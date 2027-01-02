# Networks that want a sign-in

A hotel, an airport or a train lets you on its Wi-Fi and blocks everything until you signed in
on a page of its own. The system notices that by itself and opens the page. With the tunnel
on it can't always do so: the tunnel's server is blocked like everything else, and the
system's lookups go through the tunnel.

Masir therefore lets one thing out: **when the tunnel is silent, the name that the system's own
sign-in check asks for is looked up with the network's DNS server.** So the system notices the
network. The sign-in itself may still need masir off; see [what is left](#what-is-left).

## What leaves the tunnel

All of this has to hold (`libs/masir-daemon/internal/signin`, the one place that knows the list):

- The name is on the list below. It has to match exactly; a name under it doesn't.
- It is an IPv4 lookup (type A).
- It went to the tunnel first, and the tunnel's DNS sent nothing at all, for 2.5 seconds or until
  the lookup failed. A slow tunnel that sends anything keeps the lookup.
- No update [holds traffic](updates.md#traffic-while-the-service-restarts).

| System | Names | Who asks for them |
|---|---|---|
| macOS | `captive.apple.com` | the system's check ([Apple](https://support.apple.com/en-us/101555)) |
| | `netcts.cdn-apple.com` | the same, as [Mullvad found](https://github.com/mullvad/mullvadvpn-app/blob/main/docs/allow-macos-network-check.md) |
| Linux | `connectivity-check.ubuntu.com` | NetworkManager on Ubuntu |
| | `network-test.debian.org` | NetworkManager on Debian |
| | `ping.archlinux.org` | NetworkManager on Arch |
| | `conncheck.opensuse.org` | NetworkManager on openSUSE |
| | `nmcheck.gnome.org` | GNOME's sign-in window |

The question goes to the servers that the network gave by DHCP or in its router advertisements,
on that network's interface. It is a new question with nothing in it but the name. Servers that
somebody typed into the system's settings aren't asked on macOS. Of the answer Masir keeps the
addresses for this name, for five seconds, and drops those of this computer. If the tunnel sends
something before that answer comes, the tunnel's counts.

Nothing else changes. No connection leaves because of this, other names fail as before, and if
the network's DNS doesn't answer either, so does this one. There is no setting: a working tunnel
never uses the exception.

A name belongs on the list only if it serves nothing but the check, because then looking it up
says no more than "the check runs". **Fedora's is missing** for that reason: it is
`fedoraproject.org`, the project's website. A name that is missing, or that a system stops
using, costs the detection and nothing else.

## How each system checks

| | Request | Its lookup, with the tunnel on | The request itself |
|---|---|---|---|
| macOS | `http://captive.apple.com/hotspot-detect.html` | the resolver of that interface, which Masir set to its own | bound to the interface, so outside the tunnel |
| Linux, NetworkManager | the address in its `[connectivity]` section, plain HTTP | systemd-resolved on that link, which the `masir_dns` table refuses; then the system's resolver, so Masir's | bound to the interface (`SO_BINDTODEVICE`), so outside the tunnel |
| Windows | `http://www.msftconnecttest.com/connecttest.txt`, per interface | the adapter's own DNS server, which Xray's filter blocks, or Masir's | per interface |
| FreeBSD | none | | |

Where that comes from:

- macOS: Apple documents the name and port 80. That the check and the sign-in window are bound to
  the interface is read from the programs (`captiveagent` and Captive Network Assistant both use
  `setBoundInterfaceIdentifier`), not from documentation. A lookup on the interface of a Mac whose
  tunnel was up did reach Masir's resolver.
- Linux: [`nm-connectivity.c`](https://github.com/NetworkManager/NetworkManager/blob/main/src/core/nm-connectivity.c)
  falls back to the system's resolver after any error but `NoNameServers`. An older NetworkManager
  may not. A [strict reverse path filter](https://networkmanager.dev/docs/api/latest/NetworkManager.conf.html)
  (`rp_filter=1`) breaks this check with any tunnel.
- Windows: [Microsoft](https://learn.microsoft.com/en-us/windows-server/networking/ncsi/ncsi-overview)
  documents the request, and that it is made on each interface. How its name is looked up isn't.

A check often works without the exception: Xray hands out an address that expired
[within the last day](macos-tun-dns.md#slow-and-lossy-networks) when no new one comes, and a
network intercepts the request whatever its address is. The exception covers the rest, such as
a daemon that just started.

**Windows is unchanged.** Xray's filter keeps port 53 inside the tunnel for every program but
Masir and can't tell names apart, so what Windows asks on the Wi-Fi adapter can't be let through
by name. A rule in the Name Resolution Policy Table could send these names to Masir. It is a
setting of the system that outlives a crash, and nobody has tested whether the check obeys it.

With only the proxy on, Masir doesn't touch the system's DNS or routes, so nothing here applies.

## What a network can do with it

- **Learn something?** That the check runs. The check's request is plain HTTP outside the tunnel on
  macOS and Linux, so the network sees it anyway, and DHCP tells it the kind of device.
- **Lie?** The answer is used for five seconds, for this name alone. The check then asks the wrong
  address and the system says "no internet" or shows a page. On a censored network that can
  happen while the tunnel is down, as it would without masir. It can't while the tunnel works.
- **Show a page of its own?** Yes, a network that blocks the tunnel's server can have the sign-in
  window open. It can do that to every device without masir. Don't type a password into it that
  isn't the network's.
- **Send a program's traffic astray?** An ordinary program that opens one of these names within
  the five seconds goes into the tunnel to the address that the network gave, or directly if
  that is a private one, as [local addresses](#what-is-left) do. Nothing but the check lives
  at these names.

## What is left

After the detection comes the page, and its address is the network's choice:

| The page is at | macOS | Linux |
|---|---|---|
| a private address | works | works: local addresses go directly, unless a rule says otherwise |
| a public address | works, as the window is bound to the interface | the browser's request goes into the tunnel and fails |
| a name | fails, unless the tunnel knows the name: its lookup goes into the tunnel | fails the same way |

GNOME's window also opens the check's own address first, unbound, so a network that only
intercepts requests isn't reached. **If the page stays empty, turn masir off, sign in and turn it
on again.** Afterwards Masir finds its server within seconds, as after
[any change of network](macos-tun-dns.md#changing-networks-and-sleep).

Going further means that names nobody can list in advance, and connections, leave the tunnel. That
has to be the person's decision each time, so Masir doesn't do it by itself.

## Testing

`go test ./internal/signin` in `libs/masir-daemon` covers who is asked and what comes back, and
`./internal/systemdns` where each system keeps the network's servers. No test has a real network.

A captive network in a Linux guest, as root, with the tunnel on. Nobody has run this yet, and it
must not run on a machine that somebody uses:

```sh
ip netns add hotel
ip link add hotel0 type veth peer name out0 netns hotel
ip addr add 10.77.0.2/24 dev hotel0 && ip link set hotel0 up
ip -n hotel addr add 10.77.0.1/24 dev out0 && ip -n hotel link set out0 up
ip -n hotel link set lo up
ip netns exec hotel dnsmasq --no-resolv --address=/#/10.77.0.1   # every name is the portal
resolvectl dns hotel0 10.77.0.1
# and no way to the tunnel's server, for instance:
ip route replace blackhole SERVER_ADDRESS
```

- `resolvectl query connectivity-check.ubuntu.com` answers `10.77.0.1` after about 2.5 seconds.
- `resolvectl query example.com` fails.
- `ip netns exec hotel tcpdump -ni out0 port 53` shows the first name and not the second.
- With the route back, the first name has its true address again and nothing more shows up.
- With NetworkManager on that link and a web server in `hotel` that redirects, `nmcli networking
  connectivity check` says `portal`.

On a Mac, use a router or a phone that shows a sign-in page. Restart the daemon first, so that no
address from the last day is left, and try one page with an address and one with a name.

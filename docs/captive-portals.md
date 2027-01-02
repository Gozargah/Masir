# Networks that want a sign-in

A hotel, an airport or a train lets you on its Wi-Fi and blocks everything until you signed in
on a page of its own. The system notices that by itself and opens the page. With the tunnel
on it can't always do so: the tunnel's server is blocked like everything else, and the
system's lookups go through the tunnel.

Masir therefore lets one thing out: **when the tunnel is silent, the name that the system's own
sign-in check asks for is looked up with the network's DNS server.** So the system notices the
network. On [Windows](#windows) this covers only a part of the check. The sign-in itself may still
need masir off; see [what is left](#what-is-left).

## What leaves the tunnel

All of this has to hold (`libs/masir-daemon/internal/signin`, the one place that knows the list):

- The name is on the list below. It has to match exactly; a name under it doesn't.
- It is an IPv4 lookup (type A).
- It went to the tunnel first, and the tunnel's DNS sent nothing at all, for 2.5 seconds or until
  the lookup failed. A slow tunnel that sends anything keeps the lookup. So does an address that
  Masir still knows. One that expired, which Xray gives after
  [a second without a new one](macos-tun-dns.md#slow-and-lossy-networks), is used only if the network
  has no answer either. If the tunnel's server refuses at once, Xray gives it sooner and Masir can't
  tell the two apart, so the network isn't asked.
- No update [holds traffic](updates.md#traffic-while-the-service-restarts).

| System | Names | Who asks for them |
|---|---|---|
| macOS | `captive.apple.com` | the system's check ([Apple](https://support.apple.com/en-us/101555)) |
| | `netcts.cdn-apple.com` | the same, as [Mullvad found](https://github.com/mullvad/mullvadvpn-app/blob/main/docs/allow-macos-network-check.md) |
| Linux | `connectivity-check.ubuntu.com` | NetworkManager on Ubuntu |
| | `network-test.debian.org` | NetworkManager on Debian |
| | `ping.archlinux.org` | NetworkManager on Arch |
| | `conncheck.opensuse.org` | NetworkManager on openSUSE |
| | `networkcheck.kde.org` | NetworkManager on KDE neon |
| | `fedoraproject.org` | NetworkManager on Fedora; **also the project's website** |
| | `static.redhat.com` | NetworkManager on RHEL, AlmaLinux and Rocky Linux; **also in the pages of Red Hat's websites** |
| | `nmcheck.gnome.org` | GNOME's sign-in window |
| | `capnet.elementary.io` | elementary's sign-in window |
| Windows | `www.msftconnecttest.com` | the system's check, and the page that it opens in the browser ([Microsoft](https://learn.microsoft.com/en-us/windows-server/networking/ncsi/ncsi-overview)) |

The question goes to the servers that the network gave by DHCP or in its router advertisements,
on that network's interface. It is a new question with nothing in it but the name. Servers that
somebody typed into the system's settings aren't asked on macOS. On Windows they are, as Windows
itself asks them for that adapter. Of the answer Masir keeps the
addresses for this name, for five seconds, and drops those of this computer. If the tunnel sends
something before that answer comes, the tunnel's counts.

Nothing else changes. No connection leaves because of this, other names fail as before, and if
the network's DNS doesn't answer either, so does this one. There is no setting: a working tunnel
never uses the exception.

### Names that are more than a check

Most names on the list serve only the check, so looking one up says "the check runs" and no more.
Two serve more:

- `fedoraproject.org` is the project's website.
- `static.redhat.com` has files that pages of Red Hat's websites load, `www.redhat.com` and
  `access.redhat.com` among them.

A lookup of one of these while the tunnel is silent tells the network that the check runs **or
that somebody may have opened that website**; it can't tell which. That is what covering Fedora and
RHEL costs, and it applies to every Linux system, as the list is the same for all. The limits are
those of the other names: with a working tunnel the network sees nothing, only the exact name is on
the list (`docs.fedoraproject.org` and `www.redhat.com` stay in the tunnel), and no connection to
the website's own address goes around the tunnel.

### Where the Linux names come from

- Fedora: [`20-connectivity-fedora.conf`](https://src.fedoraproject.org/rpms/NetworkManager/blob/rawhide/f/20-connectivity-fedora.conf)
  has `http://fedoraproject.org/static/hotspot.txt`.
- RHEL: [`20-connectivity-redhat.conf`](https://gitlab.com/redhat/centos-stream/rpms/NetworkManager/-/blob/c10s/20-connectivity-redhat.conf)
  has `http://static.redhat.com/test/rhel-networkmanager.txt`.
  [AlmaLinux](https://git.almalinux.org/rpms/NetworkManager/src/branch/c9/SOURCES/20-connectivity-redhat.conf)
  and Rocky Linux ship the same file.
- KDE neon: [`30-connectivity-kde.conf`](https://invent.kde.org/neon/neon/settings/-/blob/Neon/release/usr/lib/NetworkManager/conf.d/30-connectivity-kde.conf).
  Plasma has no check of its own: it
  [opens the address that NetworkManager has](https://invent.kde.org/plasma/plasma-nm/-/blob/master/kded/connectivitymonitor.cpp),
  so elsewhere KDE uses the distribution's.
- elementary: the address its sign-in window
  [opens](https://github.com/elementary/capnet-assist/blob/HEAD/src/MainWindow.vala). Its check is Ubuntu's.
- Ubuntu, Debian and GNOME's window: their packages and GNOME's source. Arch: its wiki. openSUSE: its mailing list.

A name that is missing, or that a system stops using, costs the detection and nothing else.

### What isn't on the list

Browsers also check, and their lookups do come to Masir's resolver, unless the browser has a proxy
or encrypted DNS of its own. They aren't the system: it decides about the network, and its check is
enough for that.

| Name | Who asks | Why not |
|---|---|---|
| `firefox-portal-detection.com`, `detectportal.firefox.com` | Firefox, and older ones | It would tell the network that Firefox runs, and Firefox only shows a bar about what the system noticed already. Its request goes into the tunnel, so it mostly fails anyway |
| `connectivitycheck.gstatic.com` | Chromium, when a page doesn't load | The same |
| `www.gstatic.com` | Chromium, in older versions | Countless ordinary pages load from it |
| `ping.manjaro.org` | NetworkManager on Manjaro, by [its forum](https://forum.manjaro.org/t/what-is-you-need-to-log-in-to-this-network-when-activating-a-wired-connection/112137) | Its package couldn't be read, and the check's address there doesn't exist anymore |

## How each system checks

| | Request | Its lookup, with the tunnel on | The request itself |
|---|---|---|---|
| macOS | `http://captive.apple.com/hotspot-detect.html` | the resolver of that interface, which Masir set to its own | bound to the interface, so outside the tunnel |
| Linux, NetworkManager | the address in its `[connectivity]` section, plain HTTP | systemd-resolved on that link, which the `masir_dns` table refuses; then the system's resolver, so Masir's | bound to the interface (`SO_BINDTODEVICE`), so outside the tunnel |
| Windows | `http://www.msftconnecttest.com/connecttest.txt`, per interface | on Masir's adapter Masir's resolver; on any other that adapter's own servers, which Xray's filter blocks | per interface: on Masir's adapter it goes into the tunnel, on any other outside |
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
- Windows: see [below](#windows).

On macOS and Linux a check often works without the exception, as long as Masir has any address for
the name: the request leaves on the interface, and a network intercepts it whatever its address is.

With only the proxy on, Masir doesn't touch the system's DNS or routes, so nothing here applies.

## Windows

Nobody has tried any of this on a real Windows machine yet; the [steps](#on-windows) are below.

Windows calls its check NCSI. What Microsoft documents:

- It requests `http://www.msftconnecttest.com/connecttest.txt`
  [on each interface](https://learn.microsoft.com/en-us/windows-server/networking/ncsi/ncsi-overview).
  Any other content than the expected one means that the network wants a sign-in. That needs an
  answer to the request, so a name that can't be looked up
  [isn't a sign-in but "no internet"](https://learn.microsoft.com/en-us/windows-server/networking/ncsi/ncsi-frequently-asked-questions).
- It looks the name up [only on the interface that it checks](https://learn.microsoft.com/en-us/windows/client-management/mdm/policy-csp-admx-ncsi),
  unless the policy "Specify global DNS" is set.
- It then opens
  [`http://www.msftconnecttest.com/redirect`](https://learn.microsoft.com/en-us/troubleshoot/windows-client/networking/internet-explorer-edge-open-connect-corporate-public-network)
  in the browser.

What follows from that with the tunnel on. The filter is Xray's (`autoSystemWfpBlockLeak` in
`internal/compose`) and keeps port 53 inside the tunnel for every program but Masir:

| Lookup | Goes to | On a captive network |
|---|---|---|
| the check, on Masir's adapter | Masir's resolver, as that is this adapter's DNS server | **answered by the exception** |
| the browser, for the page above | Masir's resolver | **answered by the exception** |
| the check, on the Wi-Fi adapter | the Wi-Fi's DNS servers | blocked by the filter, so Windows makes no request there |

So Windows can notice a network that answers every name with a private address: the check on Masir's
adapter gets that address, the request goes directly as [local addresses](#what-is-left) do, and the
sign-in page comes back. Whether Windows then opens the browser, for an adapter that isn't the
Wi-Fi's, isn't documented. A network that tells the true address and only intercepts the request
isn't noticed: from Masir's adapter the request goes into the tunnel.

`dns.msftncsi.com`, which Windows 10 also looks up, isn't on the list. Its right answer alone can
mean "internet" to Windows, and a sign-in is recognized by the request, not by this.

### The rest of it, by a policy

Microsoft's own switch for a computer with a filter like this one is the policy **"Specify global
DNS"** (Computer Configuration > Administrative Templates > Network > Network Connectivity Status
Indicator), since Windows 10 1709. Without the policy editor it is a value in the registry:

```bat
reg add HKLM\SOFTWARE\Policies\Microsoft\Windows\NetworkConnectivityStatusIndicator /v UseGlobalDNS /t REG_DWORD /d 1
```

After a restart the check on the Wi-Fi adapter should ask Masir's resolver too, so the exception
answers it. Its request still leaves on the Wi-Fi adapter: that is what finds a sign-in page at any
address, and it also happens **while the tunnel works**. The network then sees that plain request,
as on macOS and Linux. Deleting the value undoes it.

That the request stays on the Wi-Fi adapter, and that Windows reads the value when it starts or when
its policies are refreshed, is read from the check's own program (`ncsi.dll` of Windows 10 and 11),
not from documentation.

Masir doesn't set this. Whoever runs the computer can.

### Why Masir doesn't do more there

A lookup on the Wi-Fi adapter would need one of these, and each breaks a rule that the exception
has to keep:

| Way | What it breaks |
|---|---|
| Masir sets the policy above | It stays after a crash. Windows notices it only when its policies are read again. It lets a request out with a working tunnel |
| Masir's address as the DNS server of every adapter, as on macOS | It stays after a crash, and then the computer has no DNS without masir |
| A rule in the Name Resolution Policy Table | It stays after a crash, and a lookup on one interface [fails with such a rule](https://github.com/OutlineFoundation/outline-apps/pull/2988) instead of following it |
| Port 53 open on the Wi-Fi while the tunnel is silent | Every program's lookups leave, not only this name |
| A filter that reads the name in the question | It takes a driver in the Windows kernel, which stays installed |
| A connection policy of the filtering platform ([`FwpmConnectionPolicyAdd0`](https://learn.microsoft.com/en-us/windows/win32/api/fwpmu/nf-fwpmu-fwpmconnectionpolicyadd0)) | It can't name a name either, and nobody knows whether it moves a lookup that Windows bound to an interface |

## What a network can do with it

- **Learn something?** That the check runs. The check's request is plain HTTP outside the tunnel on
  macOS and Linux, so the network sees it anyway, and DHCP tells it the kind of device. On Windows
  the lookup is the only sign of it, unless the request goes to a private address.
- **Lie?** The answer is used for five seconds, for this name alone. The check then asks the wrong
  address and the system says "no internet" or shows a page. On a censored network that can
  happen while the tunnel is down, as it would without masir. It can't while the tunnel works.
- **Show a page of its own?** Yes, a network that blocks the tunnel's server can have the sign-in
  window open. It can do that to every device without masir. Don't type a password into it that
  isn't the network's.
- **Send a program's traffic astray?** A program that opens one of these names within the five
  seconds goes into the tunnel to the address that the network gave, or directly if that is a
  private one, as [local addresses](#what-is-left) do. At most names only the check lives. The
  [two websites](#names-that-are-more-than-a-check) use HTTPS, so there a wrong address is a
  certificate error, not a page that passes for theirs.

## What is left

After the detection comes the page, and its address is the network's choice:

| The page is at | macOS | Linux, and Windows where it notices |
|---|---|---|
| a private address | works | works: local addresses go directly, unless a rule says otherwise |
| a public address | works, as the window is bound to the interface | the browser's request goes into the tunnel and fails |
| a name | fails, unless the tunnel knows the name: its lookup goes into the tunnel | fails the same way |

GNOME's window also opens the check's own address first, unbound, so a network that only
intercepts requests isn't reached. **If the page stays empty, turn masir off, sign in and turn it
on again.** Afterwards Masir finds its server within seconds, as after
[any change of network](macos-tun-dns.md#changing-networks-and-sleep).

Masir's part ends here, on purpose: the system's check gets a true answer to its lookup, and the
system decides what to do with it. Masir doesn't look for such networks itself and doesn't change
what the tunnel does on one.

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

On a Mac, use a router or a phone that shows a sign-in page, and try one page with an address and
one with a name.

### On Windows

CI's Windows machine runs the packages' tests, which read its adapters and ask a server on a bound
socket. The rest needs a computer that nobody depends on, with Wi-Fi, and a second one or a router
for the network. Try Windows 11, and Windows 10 if there is one.

1. Make a network that answers every name with its own private address, and has a web server that
   redirects every request to a page there. It blocks everything else. On a Linux machine that
   shares a hotspot, `dnsmasq --address=/#/10.77.0.1`, a small web server and no forwarding do.
2. Capture port 53 and port 80 on the Wi-Fi adapter (Wireshark), and open Event Viewer >
   Applications and Services Logs > Microsoft > Windows > NCSI > Operational.
3. On an ordinary network, turn the tunnel on and use the computer for a few minutes. Windows has to
   say "Internet access", and the capture must not have a lookup, except of the proxy server's own
   name and the DoH server's if they have one. Masir always looks those up directly.
4. Move to the network from step 1. Within half a minute:
   - the capture shows lookups of `www.msftconnecttest.com` and, apart from step 3's, **of no other
     name**;
   - masir's log says `system DNS: the tunnel is silent; the network's own DNS answered`;
   - `Resolve-DnsName` fails for a name that wasn't looked up in the last day;
   - `http://www.msftconnecttest.com/redirect` in a browser shows the page;
   - write down which interface the NCSI log names, whether it has
     `ActiveHttpProbeFailedHotspotDetected`, what the Wi-Fi's icon says and whether a browser opens.
5. Let the network reach the internet again. The tunnel works within seconds, Windows says "Internet
   access", and `www.msftconnecttest.com` doesn't show up in the capture after that.
6. Repeat 4 with a network that answers names truthfully and only redirects port 80. By the above,
   Windows doesn't notice it.
7. Set [the policy](#the-rest-of-it-by-a-policy), restart Windows and repeat 3 to 6. Now Windows
   should notice both networks on the Wi-Fi adapter. In step 3 the capture may have the request on
   port 80, and still no lookup.
8. Without the policy, repeat step 4, run `sc.exe config masir start= disabled` as administrator and
   end `masir.exe` in Task Manager. `Get-DnsClientServerAddress` shows the same servers for the Wi-Fi
   as before masir, and after joining the network again Windows opens the page as it does without
   masir. `sc.exe config masir start= auto` brings the service back at the next start.

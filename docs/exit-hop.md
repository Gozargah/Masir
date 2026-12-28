# Exit hop: WARP after the server

With the exit hop on, proxied traffic doesn't go to the internet from your server. It goes
on to Cloudflare WARP and leaves from there:

```
your device → selected server → Cloudflare WARP → internet
```

Sites see Cloudflare's address. Cloudflare sees your server's address and not yours. Your
server's operator sees a connection to Cloudflare and not the sites. Your network sees what it
saw before: a connection to your server.

It is off by default. Turn it on in the app under Settings, Proxy Path, or with:

```sh
masir settings set exitHop warp        # none turns it off
masir status                           # the path, and whether it works
masir settings new-warp-device         # replace the device
```

## What it needs

- **A server that allows UDP.** WARP is WireGuard, which is UDP. Many servers drop UDP by their
  own settings. Such a server still passes Masir's latency test, so Masir checks the whole path
  and says when WARP doesn't answer behind a server that does. An HTTP proxy can never carry
  UDP and is refused when you select it.
- **A connection, the first time.** The WARP device is registered through your server, so Masir
  has to be on when you turn the exit hop on without a saved device.
- **Nothing else.** The WireGuard client is the one inside Xray, in user space. There is no other
  app, no driver, no password prompt and no new privilege for the service.

## Which traffic uses it

| Traffic | Leaves from |
|---|---|
| No rule matches, in `proxy` mode | WARP |
| A rule sends it to `proxy` | WARP |
| A rule names the server that is selected | WARP |
| A rule names another server, or a custom outbound | That server |
| A rule sends it `direct`, or no rule matches in `direct` mode | Your own network |
| Names looked up for proxied traffic (`dohDns`) | WARP |
| Masir's analytics and site icons | WARP |

A rule that names another server keeps doing what it says. `masir status` and the app say how
many rules do that, because their traffic doesn't look like the rest.

Subscription and update downloads work as before: directly first, then through the proxy, which
now ends at WARP. The latency shown next to a server is the server's alone.

There is one exit hop for everything. An exit per rule, Psiphon, Tor and other exits are not
part of this.

## When it doesn't work, nothing leaves

Someone who turned this on doesn't want to be seen at the server's address. So there is no
fallback, in any state: if WARP doesn't answer, the server drops UDP, or the device is missing
or damaged, proxied traffic is blocked until WARP works or you turn the exit hop off. Changing
servers refuses connections for a moment and never sends them out from the server.

Turning the exit hop on ends connections that already leave from the server. Changing server or
device ends those that go through WARP.

While the exit hop is on, Masir requests `https://www.cloudflare.com/cdn-cgi/trace` through the
whole path: every 2 minutes while it works and every 15 seconds while it doesn't. The answer
says whether the request came from WARP and which address sites see. If there is no answer, Masir
makes a new connection to WARP, tries again, and then asks the server alone. That is how it
knows whether WARP or the server is at fault. These addresses are not written to the log.

## The device and its keys

The first time, Masir makes a WireGuard key pair on your machine and registers its public key
with Cloudflare's WARP service, as the 1.1.1.1 app does. By doing this you accept [Cloudflare's
terms](https://www.cloudflare.com/application/terms/). The request goes through your
selected server and by no other way, so Cloudflare doesn't see your own address next to the
device. If the request fails, the exit hop stays as it was and Masir says why.

The device is saved as `warp.json` in Masir's configuration directory (`~/.config/masir`),
readable by your user only. It is not part of the settings, and `masir get-config` and the app
show the configuration with the private key removed. Turning the exit hop off keeps the device,
so turning it on again asks Cloudflare for nothing.

Masir never replaces the device by itself. If the file is missing or damaged, traffic stays
blocked and Masir asks you to get a new one. A new device is registered first, and the old one is
then removed from Cloudflare if it answers.

Cloudflare doesn't document this registration service, and may change, limit or block it. A
device that is already registered keeps working independently of it.

## How it is built

This part is for people who work on Masir.

- The daemon adds one Xray outbound, `masir-exit`: `wireguard` to Cloudflare, with
  `streamSettings.sockopt.dialerProxy` naming the server. `dialerProxy` names what an outbound
  dials *through*, so it belongs on WARP and not on the server. The other way round builds
  device → WARP → server, which hides nothing from sites.
- `dialerProxy` has to name a real outbound. A plain server is one. A balanced profile picks a
  server per connection, so the hop dials a loopback that enters the profile's router. The
  provider's balancers and health checks still choose the server. The provider's own `direct`
  rules don't apply to the hop. See [subscription-balancers.md](subscription-balancers.md).
- The endpoint is an IP address, so it needs no DNS lookup outside the tunnel. `noKernelTun` is
  set, or Xray on Linux would try to make an interface and need more privileges.
- Without a usable device, `masir-exit` is a `blackhole`. The rules are the same in both cases, so
  a missing device can't open another way out.
- The hop's handler is closed before the rest of Xray. Xray's outbound manager holds its lock
  while it closes handlers, and WireGuard needs that lock to find its server while it dials.
- `Status.exit_hop` carries the state. A daemon from before the exit hop leaves the setting
  unspecified, and the app and the command line then don't offer it.

`TestLiveWarp` registers a real device through a loopback server, checks the path and deletes
the device. It needs the internet and is skipped unless asked for:

```sh
cd libs/masir-daemon
MASIR_WARP_LIVE=1 go test ./internal/xray -run TestLiveWarp -v
```

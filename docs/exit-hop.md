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

- **A selected server.** Any kind works, also one that drops UDP and also an HTTP proxy. Only a
  config with no proxy server in it is refused.
- **A connection, the first time.** The WARP device is registered through your server, so Masir
  has to be on when you turn the exit hop on without a saved device.
- **Nothing else.** The WARP client is the one inside Xray, in user space. There is no other app,
  no driver, no password prompt and no new privilege for the service.

## HTTP/3 and HTTP/2

Masir speaks MASQUE to WARP, the protocol that Cloudflare's own app uses. It puts IP packets in an
HTTP connection, and there are two kinds:

| | Goes over | Used |
|---|---|---|
| HTTP/3 | UDP port 8443 | First, wherever the server may carry UDP |
| HTTP/2 | TCP port 443 | Where HTTP/3 gets no answer, and always behind an HTTP proxy |

HTTP/2 can be slower, mostly on a connection that loses packets: one lost packet holds up
everything behind it. `masir status` says which one is in use. The app says so only when it is
the slower one.

There is nothing to set. Whether a server carries UDP shows only in use, so Masir tries:

1. It starts with HTTP/3. Without an answer after 4 seconds, it tries HTTP/2 at the same time,
   through a second connection to WARP that carries nothing but the test.
2. It moves to HTTP/2 only if that test left through WARP and HTTP/3 still has no answer. If
   neither answers, nothing changes: the server is down, or WARP is.
3. It remembers the choice for that server until the daemon restarts. That says which one answered
   in time and not why: HTTP/3 may only have been slow, so it gets other chances.
4. After 10 minutes on HTTP/2 it tests HTTP/3 again, next to the connection in use. If it works,
   Masir moves back. If not, it waits twice as long before the next test, up to 6 hours. The
   wait also grows when HTTP/3 works and soon stops again, so the hop doesn't go back and forth.

A move ends the connections that go through WARP, as changing servers does. Between the old
connection and the new one, proxied traffic is refused and not sent out from the server.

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

A balanced subscription entry comes with settings of its provider, and those can't send anything
from your own address while the exit hop is on. Its health checks go only to its servers: one that
would go out directly counts as failed, and so does every check that fails while your network is
down, because asking an address directly whether it is would show yours. The checks leave from the
servers and not from WARP. A latency test keeps to the servers too: a config without a proxy
server in it isn't tested, and a test that is under way when you turn the exit hop on ends there.

What your network still sees is what it takes to reach servers: connections to the selected one, to
those that rules name and to all that a health check covers, and the lookup of their names. A
provider may also have Xray fetch a server's ECH key from a DNS server directly. And where a rule
names another balanced entry, that entry's own `direct` rules apply, as they do without the exit
hop: Masir only replaces what the selected server does.

There is one exit hop for everything. An exit per rule, Psiphon, Tor and other exits are not
part of this.

## When it doesn't work, nothing leaves

Someone who turned this on doesn't want to be seen at the server's address. So there is no
fallback, in any state: if WARP doesn't answer, or the device is missing or damaged, proxied
traffic is blocked until WARP works or you turn the exit hop off. Changing servers, or how WARP is
reached, refuses connections for a moment and never sends them out from the server.

That also holds when a change goes wrong: if turning the exit hop off can't be saved, and Masir can't
bring WARP back either, proxied traffic is blocked and `masir status` says so. The tunnel stays up,
and what goes out directly goes on.

Turning the exit hop on ends connections that already leave from the server. Changing server or
device, or moving between HTTP/3 and HTTP/2, ends those that go through WARP.

While the exit hop is on, Masir requests `https://www.cloudflare.com/cdn-cgi/trace` through the
whole path: every 2 minutes while it works and every 15 seconds while it doesn't. The answer
says whether the request came from WARP and which address sites see. If there is no answer, Masir
makes a new connection to WARP, tries both ways, and then asks the server alone. That is how it
knows whether WARP or the server is at fault. These addresses are not written to the log.

A version of Masir from before the exit hop doesn't know the setting and sends proxied traffic out
from your server. It can also drop the setting when it saves another one. `masir daemon rollback`
says so when it puts such a version back. After the next update, check that the exit hop is on.

## The device and its keys

The first time, Masir makes a key pair (ECDSA P-256) on your machine and registers its public key
with Cloudflare's WARP service, as the 1.1.1.1 app does. That is one request. Cloudflare answers
with the addresses of the tunnel, and with the address and public key of its own end, which Masir
checks on every connection. By doing this you accept [Cloudflare's
terms](https://www.cloudflare.com/application/terms/). The request goes through your selected
server and by no other way, so Cloudflare doesn't see your own address next to the device. While a
config without a proxy server is selected, Masir refuses to ask at all. Selecting another server
during the request doesn't move the request there. If it fails, the exit hop stays as it was and
Masir says why. If you turn the exit hop off while the first device is being registered, it stays
off. The device is kept for the next time.

The device is saved as `warp.json` in Masir's configuration directory (`~/.config/masir`),
readable by your user only. It is not part of the settings, and `masir get-config` and the app
show the configuration with the private key removed. Turning the exit hop off keeps the device,
so turning it on again asks Cloudflare for nothing.

Masir never replaces the device by itself. If the file is missing or damaged, traffic stays
blocked and Masir asks you to get a new one. A new device is registered first, and the old one is
then removed from Cloudflare if it answers. That request too goes only through a proxy server. Masir
makes it once and doesn't keep the old device's keys: if no proxy server is selected by then, or
Masir is stopped at that moment, the old device stays registered and Masir can't remove it later. All
that Masir ever told Cloudflare about it is a public key, through your server.

Cloudflare doesn't document this registration service, and may change, limit or block it. A
device that is already registered doesn't need it again. But Cloudflare's answer dates a free
account 90 days ahead. Whether a device in use stops working then is not known. If one does, Masir
says that WARP doesn't answer and suggests a new device.

A `warp.json` from a test build that used WireGuard can't be used for MASQUE. Masir treats it as a
damaged one.

## How it is built

This part is for people who work on Masir.

- The daemon adds one Xray outbound, `masir-exit`: `masque` to Cloudflare, with
  `streamSettings.sockopt.dialerProxy` naming the server. `dialerProxy` names what an outbound
  dials *through*, so it belongs on WARP and not on the server. The other way round builds
  device → WARP → server, which hides nothing from sites.
- `tlsSettings.alpn` chooses the kind: `h3` or `h2`, never both. Xray doesn't fall back by itself.
  The daemon chooses, in `internal/server/exit.go`. The test runs through a second outbound,
  `masir-exit-trial`, that no rule leads to. One device may have two tunnels at once.
- HTTP/3 uses UDP port 8443 and not 443, because VLESS with `xtls-rprx-vision` refuses UDP to port
  443. HTTP/2 uses `162.159.198.2`: its neighbour `162.159.198.1` answers over HTTP/3 only.
- `dialerProxy` has to name a real outbound. A plain server is one. A balanced profile picks a
  server per connection, so the hop dials a loopback that enters the profile's router. The
  provider's balancers and health checks still choose the server. The provider's own `direct`
  rules don't apply to the hop. See [subscription-balancers.md](subscription-balancers.md).
- The server's outbound has another tag while the hop is on (`masir-exit-proxy`, or `active-exit-`
  in a profile's tags). Xray chooses a tag for a connection and looks the outbound up a moment
  later, so a connection that was on its way when the hop came on finds nothing under the old tag.
- The endpoint is an IP address, so finding it needs no DNS lookup. Names that reach the hop are
  looked up inside the tunnel.
- Without a usable device, `masir-exit` is a `blackhole`. The rules are the same in both cases, so
  a missing device can't open another way out.
- After sleep or a change of network the hop gets a new connection to WARP, as every outbound does.
  For a moment the device has two, which WARP allows. What still works on the old one goes on, until
  the server, the device or the transport changes. HTTP/3 or HTTP/2 stays as it was chosen.
- The hop's handler is closed before the rest of Xray. Xray's outbound manager holds its lock
  while it closes handlers, and a hop that is still sending may need that lock to find its server.
- `patches/xray-dialer-restart-race.patch` lets a hop that is closing dial while the next Xray
  starts. Without it the two race for the same global variables.
- `Status.exit_hop` carries the state, and `transport` in it HTTP/3 or HTTP/2. A daemon from
  before the exit hop leaves the setting unspecified, and the app and the command line then don't
  offer it.

`TestLiveWarp` registers a real device through a loopback server and deletes it at the end. It
checks the path over HTTP/3 and HTTP/2, through a server without UDP and through an HTTP proxy.
`TestLiveExitHop` does it with a whole daemon, which has to find HTTP/2 by itself. Both need the
internet and are skipped unless asked for:

```sh
cd libs/masir-daemon
MASIR_WARP_LIVE=1 go test -count=1 ./internal/xray -run TestLiveWarp -v
MASIR_WARP_LIVE=1 go test -count=1 ./internal/server -run TestLiveExitHop -v
```

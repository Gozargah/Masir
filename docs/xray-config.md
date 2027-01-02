# The config `masir get-config` prints

`masir get-config` (or `masir config`), and **Open JSON** in the app's settings, give what
masir runs right now as a config for the Xray everybody can download, v26.12.22 or later:

```sh
masir get-config > config.json
masir disconnect
sudo xray run -c config.json     # sudo only for the tunnel
```

With Always-on Proxy, `masir disconnect` keeps the proxy port; turn that off too, or change
the port in the file. The file holds your servers' credentials.

What the config can't do is said on stderr, so a redirect or a pipe gets JSON alone.
`masir get-config --raw` prints the config of masir's own Xray, for a bug report. Other
Xray builds ignore or refuse parts of it.

## How it is made

The daemon answers `GetXrayConfig` with its own config, as it always did, and
`libs/masir-core/stockxray` translates it in the command line and the app. Everything the
translation needs is in that JSON, so it also works with an older service. A daemon that is
newer, with a part this version doesn't know (a top-level `masir…` key), is refused rather
than translated wrongly: a change to the composed config needs its counterpart there.

| In masir | In the exported config |
|---|---|
| `masirProfileRoutes`: a provider's own routes, asked after the person's rules | A `loopback` outbound for each, `routes/…`, and ordinary rules for its inbound tag |
| A provider's `loopback` outbounds, resolved inside its routes | The same, one for each way through them. A circle, which masir ends, ends in `block` |
| A provider's `domainStrategy`; Xray has one for all | `IPIfNonMatch` for all if one needs addresses. The others get a last rule that leaves nothing to look up, and `IPOnDemand` waits for the address by its conditions |
| masir's DNS requests never take a provider's direct outbound | Their own entry, `routes/…/dns`, with the provider's first server in place of direct |
| `masir-fallback`, the balancer that the routing mode turns | The outbound it points to |
| `masir-selected`, the rule for the daemon's own connections | Left out |
| `masirObservers`: one observatory for each provider | One for all servers, the burst one if there is any. Said on stderr if they differ |
| A fallback in a balancer without an observatory | Left out: Xray refuses it, and it is never used |
| HTTP or SOCKS login without a user name | A header for HTTP. Xray can't send it for SOCKS, which is said |
| The log file | Xray's own output |
| Names that start with `masir-`, and ids in names | Plain names |

## The tunnel

masir's tunnel is an Xray inbound of the protocol `tun`. The daemon's config has it only
while the tunnel is on, so the export does too. With only the proxy on there is the `mixed`
inbound, and with masir off there is none.

| In masir | In the exported config |
|---|---|
| Linux: the daemon owns the routes, in a table of their own | `autoSystemRoutingTable`, in the main table |
| Linux and FreeBSD: answers to those who connect from other networks stay outside | Not possible. SSH from another network stops working |
| macOS: the daemon sets the system's DNS | Not possible. Set a public DNS server by hand |
| Linux: the same, with a firewall rule for lookups that go elsewhere | `autoSystemDnsToGateway` with systemd-resolved, without the firewall rule. Elsewhere by hand |
| `dns`: masir's resolver on loopback | The address after the gateway, which Xray answers |
| The interface's name | Left out. Xray picks a free one |
| IPv6 is refused (`MASIR_TUN_BLOCK_IPV6`) | A rule that blocks it. An app sees a connection that closes, not one that is refused |

## What only the patches do

These come from [masir's patches](xray-patches.md) or the daemon and leave no trace in a config:

- Lookups of other types than addresses (TXT, MX, SRV) get an empty answer.
- A lookup is asked once, and a connection that died with the network is noticed late.
- Changing anything takes a restart, which ends open connections.
- On FreeBSD rules for apps don't match.
- On Windows, Tailscale's DNS is blocked while the tunnel runs.
- A rule that looks at HTTP headers (`attrs`) in a provider's routes sees only those Xray
  reads from the connection itself, not the ones an HTTP proxy client sent with its request.

## Tests

`libs/masir-daemon/internal/compose/stock_test.go` exports composed configs and has the
**published** Xray read them, whatever the tests themselves are built with: it builds
`xray` from the module in `go.mod` with `GOWORK=off`, outside the workspace in which
`scripts/with-xray.sh` replaces it. It then compares where destinations go before and after,
and runs the published Xray with real connections.

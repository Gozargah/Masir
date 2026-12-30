# A setup in one file

`masir export` writes everything you set up in masir as one JSON file. `masir apply` makes a
machine's setup match such a file. Use them to provision a server, to keep a setup in version
control, or to move to another machine.

```sh
masir export -o setup.json
masir apply setup.json --dry-run
masir apply setup.json
masir connect
```

Both work as your normal user, ask no questions, and print plain text when the output is piped.

## The file

```json
{
  "version": 1,
  "settings": { "mixedPort": 7891, "routingMode": "proxy" },
  "subscriptions": [
    { "name": "Work", "url": "https://provider.example/sub/key", "interval": 360 }
  ],
  "servers": [
    { "name": "Home", "link": "trojan://password@home.example:443?security=tls" }
  ],
  "outbounds": [
    { "tag": "office", "config": { "protocol": "freedom", "sendThrough": "10.0.0.2" } }
  ],
  "inbounds": [],
  "rules": [
    { "name": "ads", "match": { "domain": ["geosite:category-ads-all"] }, "target": "block" },
    {
      "name": "video",
      "match": { "domain": ["geosite:youtube"] },
      "via": { "subscription": "Work", "server": "Berlin" },
      "ifMissing": "proxy"
    },
    { "name": "lan", "match": { "ip": ["geoip:private"] }, "target": "direct", "disabled": true }
  ],
  "active": { "subscription": "Work", "server": "Berlin" }
}
```

| Section | What it holds |
|---|---|
| `version` | The format, `1`. Required. An older masir refuses a newer format instead of guessing |
| `settings` | The keys of `masir settings`. Export writes only those that aren't at their default; `--all-settings` writes all of them |
| `subscriptions` | `name`, `url`, and `interval`: minutes between refreshes, when it isn't the `subInterval` setting |
| `servers` | Your own servers: a `name`, and either a share `link` or its Xray JSON as `config`. Export writes `config` |
| `outbounds`, `inbounds` | Custom ones, by `tag`, with their Xray JSON as `config` |
| `rules` | In the order they are checked. `match` is Xray's rule JSON without a target |
| `active` | The active server |

A rule needs one of these:

- `target`: `proxy`, `direct`, `block`, or `outbound:<tag>`.
- `via`: one server. `ifMissing` says what happens to the rule's traffic if that server
  disappears: `block` (the default) or `proxy`, the active server.

`disabled` keeps a rule without using it, and `disabledReason` is a note for it.

`via` and `active` name a server by its `subscription` and `server` names, because ids differ
between machines. Without a `subscription` it is one of your own `servers`. When several
servers there have the same name, `number` picks one: `1` is the first.

A field masir doesn't know is an error, so a typing mistake can't leave something out.

### What isn't in it

- Whether masir is on, and whether it uses TUN. That is the state of a machine and not part of
  its setup, and TUN needs the system service. `masir connect` turns masir on, after a file is
  applied.
- What masir fetches or measures: the servers of a subscription, latencies, traffic.
- An active server that its subscription no longer has. Export says so.

## Applying it

`masir apply` first checks the whole file, with the same checks the daemon makes. If anything in
it is wrong, it lists every problem and changes nothing. Then it changes only what differs, so
applying the same file twice does nothing the second time.

It adds subscriptions and servers first, then outbounds, inbounds and settings, then rules, then
the active server. The `routingMode` and `alwaysOnProxy` settings come last.

- **What the file doesn't have** is left alone and listed. `--prune` removes it. This goes
  section by section: a file without `rules` says nothing about rules, while `"rules": []`
  says there are none. A pruned setting goes back to its default, except `analytics`, which
  is never turned back on for you.
- **Rules** in the file come first, in the file's order. Other rules stay after them.
- **A subscription** is recognized by its address, or else by its name, so a new address under
  the same name replaces the old one.
- **A server that isn't there.** A rule or `active` that names a server its subscription
  doesn't have is skipped and reported, and the rest is applied. A subscription that is already
  here isn't refreshed for this; run `masir sub update` first if the server is new.
- **If a step fails**, apply stops there, and lists what was applied and what wasn't. Apply the
  file again once the cause is gone, and it does the rest.

`--dry-run` shows the changes and makes none:

```
+ subscription "Work": provider.example, refreshed every 6h
~ setting mixedPort: 7890 → 7891
+ rule "ads": goes to block
```

`--json` prints one object with `changed`, `dryRun`, `changes`, `notApplied`, `notInFile` and
`unresolved`.

| Exit code | Meaning |
|---|---|
| `0` | The setup is in place, whether or not anything had to change |
| `1` | Something else failed, such as an unreachable daemon or provider. Nothing was changed |
| `30` | The file can't be applied. Nothing was changed |
| `31` | A part of the file is applied and a part isn't, or the daemon stopped answering and it isn't known |
| `32` | With `--exit-code` only: something changed, or would with `--dry-run` |
| `130` | You stopped it |

## Secrets

The file holds the addresses of your subscriptions and the credentials of your servers. Anyone
who has it can use them. `masir export -o` makes the file readable only by you.

`masir export --redact` replaces every address, server, custom inbound and outbound, and a
custom `dohDns` with `REDACTED`. Names, matches and other settings stay, so read the result
before you post it. A redacted file can't be applied until you put the values back.

In version control, encrypt the file, or keep the redacted one and fill the values in when you
deploy.

## Provisioning a server

This script installs masir on a Linux server with systemd, applies a setup and connects. Run it
as root, for example as the user data of a new server or from a configuration tool. It needs
`setup.json` beside it, and an account that masir works for.

```sh
#!/bin/sh
set -eu
user=ubuntu        # the account that uses masir
version=1.2.3      # a release, without the v
arch=amd64         # or arm64
here=$(cd "$(dirname "$0")" && pwd)

curl -fsSL -o /tmp/masir.tar.gz \
  "https://github.com/Gozargah/Masir/releases/download/v$version/masir-cli-linux-$version-$arch.tar.gz"
mkdir -p /opt/masir-cli
tar -xzf /tmp/masir.tar.gz -C /opt/masir-cli
ln -sf /opt/masir-cli/masir /usr/local/bin/masir

# The service runs as root, for TUN. Everything else runs as the account it serves.
masir daemon enable --user "$(id -u "$user")"
sudo -Hu "$user" /usr/local/bin/masir apply - < "$here/setup.json"
sudo -Hu "$user" /usr/local/bin/masir connect
```

Check the archive against the release's `checksums.txt` if you don't pin its hash yourself.

`masir connect` sends the whole machine's traffic through the server. Use
`masir connect --proxy` to only open the local proxy port, which also keeps an SSH session out
of the tunnel.

User data can often be read by every program on the server, from the cloud's metadata address.
Fetch `setup.json` from a secret store instead of writing it there.

To keep a server in line with a file, run `masir apply` again whenever the file changes. With
`--exit-code`, `32` says it changed something.

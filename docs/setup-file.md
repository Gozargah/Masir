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

Both work as the account that masir serves, ask no questions, and print plain text when the
output is piped. That is your normal user, without `sudo`, or root on a server where root is the
only account.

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
servers there have the same name, `number` picks one: `1` is the first in
the provider's own order.

A field masir doesn't know is an error, so a typing mistake can't leave something out. The
one exception is the setting `tunDns`, which older versions exported: it did nothing, and is ignored.

### What isn't in it

- Whether masir is on, and whether it uses TUN. That is the state of a machine and not part of
  its setup, and TUN needs the system service. `masir connect` turns masir on, after a file is
  applied.
- What masir fetches or measures: the servers of a subscription, latencies, traffic.
- The order you gave the servers of a subscription. Your subscriptions and your own servers are
  in the file in your order, and a new machine lists them so. Applying a file never reorders
  those that are there already.
- Your edited versions of a subscription's servers. Another machine gets the servers from the
  provider, as they are there, so `via` and `active` name the provider's version where you use
  your own. Export says so. Applying a file leaves your edited servers alone, and one that is
  in use stays in use when the file names the server it was made from. To take an edited server
  along, copy it to My Servers.
- An active server that its subscription no longer has. Export says so.

## Applying it

`masir apply` is one change: all of the file is applied, or nothing is. It hands the file to the
daemon, which works in this order:

1. It checks everything in the file. If anything is wrong, it lists every problem and stops.
2. It downloads the subscriptions that are new or have a new address.
3. It builds the whole setup, and changes Xray once.
4. It saves everything together, once Xray runs it.

Whatever fails, and however late, the saved files and the running Xray are as they were before.
A port that is taken, a server Xray refuses and a full disk are such failures. If the machine
loses power while saving, the daemon undoes the unfinished part when it starts.

Only what differs is changed, so applying the same file twice does nothing the second time, and
needs no network.

- **What the file doesn't have** is left alone and listed. `--prune` removes it, in the same
  change. This goes section by section: a file without `rules` says nothing about rules, while
  `"rules": []` says there are none. A pruned setting goes back to its default, except
  `analytics`, which is never turned back on for you.
- **Rules** in the file come first, in the file's order. Other rules stay after them.
- **A subscription** is recognized by its address, or else by its name, so a new address under
  the same name replaces the old one.
- **A subscription that can't be downloaded** stops the whole file with exit code `43`, and
  nothing is changed: a setup without some of its servers is half a setup. The file may be
  fine, so try again later.
- **A server that isn't there.** When a rule or `active` names a server that its subscription
  doesn't have, masir refreshes that subscription once, since the provider may have added it.
  If the server still isn't there, the file can't be applied, and nothing is changed.
- **A new name goes everywhere.** When you rename a subscription or a server in the file, or
  take one out and use `--prune`, change the rules and `active` that name it too. A file that
  still uses the old name can't be applied, here or on another machine.

While a tunnel that was turned on from a remote session [waits to be confirmed](../README.md#on-a-server),
masir doesn't apply a file: another server or other rules would change what the person is
finding out. Nothing is changed then, and the exit code is `1`. Apply the file again once the
tunnel is confirmed, or off again. A setup that was in place before stays, whatever becomes of the tunnel.

`--dry-run` shows the changes and makes none. The daemon does the same work, downloads
included, and stops before the change, so it finds the same problems:

```
+ subscription "Work": provider.example, refreshed every 6h
~ setting mixedPort: 7890 → 7891
+ rule "ads": goes to block
```

`--json` prints one object with `changed`, `dryRun`, `changes` and `notInFile`.

The daemon has to be as new as the `masir` you run. An older one can't apply a setup, and masir
says how to update it.

The [exit status](../README.md#exit-status) says how it went. `40` means that the file has to be
corrected, `43` that the same file may work later, and `1` that something else is in the way,
such as a port that is taken; nothing was changed then. With `--exit-code`, `42` says that
something was changed, or would be with `--dry-run`.

If the daemon doesn't answer in time, or you stop masir while it applies, the setup may be in
place or not, but never half of it. Apply the file again to be sure.

## Secrets

The file holds the addresses of your subscriptions and the credentials of your servers. Anyone
who has it can use them. `masir export -o` makes the file readable only by you.

`masir export --redact` replaces every address, server, custom inbound and outbound, and a
custom `dohDns` with `REDACTED`. Names, matches and other settings stay, so read the result
before you post it. A redacted file can't be applied until you put the values back.

`masir apply` prints only the host of a subscription's address and of a custom `dohDns`, as the
rest of it can name your account.

In version control, encrypt the file, or keep the redacted one and fill the values in when you
deploy.

## Provisioning a server

This script installs masir on a Linux server with systemd or OpenRC, applies a setup and
connects. Run it as root, for example as the user data of a new server or from a configuration
tool. It needs `setup.json` beside it, and an account that masir works for. If that is root, leave
out `--user` and each `sudo -Hu "$user"`.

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

# A new machine may not reach the subscription yet, which is exit code 43. Nothing is changed
# then, so the same command can run again. Any other failure ends the script.
tries=0
until sudo -Hu "$user" /usr/local/bin/masir apply - < "$here/setup.json"; do
  code=$?
  tries=$((tries + 1))
  if [ "$code" -ne 43 ] || [ "$tries" -ge 10 ]; then exit "$code"; fi
  sleep 30
done
sudo -Hu "$user" /usr/local/bin/masir connect
```

Check the archive against the release's `checksums.txt` if you don't pin its hash yourself.

`masir connect` sends the whole machine's traffic through the server. Use
`masir connect --proxy` to only open the local proxy port, which also keeps an SSH session out
of the tunnel.

User data can often be read by every program on the server, from the cloud's metadata address.
Fetch `setup.json` from a secret store instead of writing it there.

To keep a server in line with a file, run `masir apply` again whenever the file changes. With
`--exit-code`, `42` says it changed something.

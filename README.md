<div align="center">

<h1>
  <img src="apps/masir-gui/resources/icon.png" width="50px" alt="Masir logo">
  <br>
  Masir
</h1>

<p>
  <a href="https://github.com/Gozargah/Masir/releases/latest"><img src="https://img.shields.io/github/v/release/Gozargah/Masir?style=flat&amp;color=00b884" alt="Latest release"></a>
  <a href="https://github.com/Gozargah/Masir/actions/workflows/ci.yml"><img src="https://github.com/Gozargah/Masir/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="#building-from-source"><img src="https://img.shields.io/badge/Go-1.27%2B-00ADD8?style=flat&amp;logo=go&amp;logoColor=white" alt="Go 1.27 or newer"></a>
  <a href="#platform-support"><img src="https://img.shields.io/badge/macOS_%C2%B7_Linux_%C2%B7_Windows_%C2%B7_FreeBSD-30363d?style=flat" alt="macOS, Linux, Windows and FreeBSD"></a>
</p>

<p><strong>The Xray client that routes the way you want.</strong></p>

<p>
  A native desktop app and CLI for managing Xray connections and routing.<br>
  Route by app or site. Switch servers and change rules without restarting the core.
</p>

<p>
  <a href="https://github.com/Gozargah/Masir/releases/latest"><strong>Download Masir</strong></a>
  &nbsp;·&nbsp; <a href="#quick-start">Quick start</a>
  &nbsp;·&nbsp; <a href="#routing-rules">Routing rules</a>
  &nbsp;·&nbsp; <a href="#building-from-source">Build from source</a>
</p>

<p>
  <img src="docs/assets/banner.png" width="100%" alt="Masir's native desktop app with its server picker open, alongside demo CLI status output">
</p>

</div>

## Why Masir

- **Route by app.** One rule sends a whole app through the proxy or keeps it direct, helper processes included. Pick it from a list of your installed apps — including Flatpak and Snap entries whose executable Masir can identify. Use Manual for apps launched through scripts.

- **Full Xray routing.** Every rule is a real Xray routing rule: domains (+geosite), IPs (+geoip), ports, protocols, processes, or raw JSON. Xray checks each rule before it's saved.

- **Live changes, no restarts.** Rules, server switches and pins are applied to the running core through Xray's own gRPC API. Xray keeps running while you tweak, so nothing else drops.

- **Pin rules to any server.** Send one service through one server, from any subscription, whatever the active server is. If that server disappears from its subscription, the rule blocks its traffic or uses your active server, as you choose.

- **Subscriptions on autopilot.** JSON configs and share links (`vless://`, `vmess://`, `trojan://`, `ss://`, `hysteria2://`, ...), refreshed on schedule, with traffic and expiry shown, fetched through the proxy when the provider is blocked. Servers masir can't use are listed with the reason instead of silently dropped.

- **Live latency.** The server picker tests what's on screen once you stop scrolling. `l` retests one, `a` retests all, or let `masir use --fastest` pick.

- **TUN or proxy, your choice.** TUN routes the whole system and answers its DNS through the proxy, restoring your DNS settings when it stops (app-based routings work in TUN mode only); proxy mode gives you Mixed protocol (SOCKS5 + HTTP) on a port, which you can share over your LAN if you choose to.

- **Keeps itself current.** Install Masir and its bundled geo data together with `masir update`; use `masir update geo` to refresh only the geo data from upstream.

- **Scriptable, and built to be built on.** Plain output when piped, `--json` where it matters, smart shell completions, and a gRPC API for your own tools or a GUI.

## Philosophy

V2Ray/Xray routing is a powerful feature that can send each connection exactly where it should go: this app through the proxy, that site direct, ads nowhere, one service through the one server that works for it. Most Xray clients barely expose any of that. They start Xray system-wide, push all traffic through the tunnel, and hide routing behind a screen that's hard to find and harder to configure. Doing anything beyond the defaults means hand-editing JSON, and switching servers often restarts the core and drops every connection.

Masir started from the opposite end. Routing comes first: rules are easy to write and easy to read, and nothing about them is watered down, so anything Xray can match, Masir can route. The core stays up while you change things, because Xray's own API can apply changes live. Servers from several subscriptions sit side by side, and any rule can point at any of them. And the tool should feel good to use every day: fast to pick a server, clear about what's running, quiet when everything works.

It's the client I wanted for myself, for living with Xray configs and moving between many servers. If you've felt the same friction, it's probably the client you wanted too.

## Install

### 1. GUI App (Recommended)

The easiest way to use Masir is the desktop app. It lives in your menu bar / system tray, sets up the environment automatically, and installs the `masir` CLI tool into your `PATH` on first launch (`~/.local/bin/masir` on macOS/Linux, or user `PATH` on Windows).

Download the desktop installer for your system from the **[latest release](https://github.com/Gozargah/Masir/releases/latest)**:


---

### 2. Standalone CLI (Without GUI)

If you are on a headless server or prefer using the command line only, one line installs it:

```sh
# macOS, Linux and FreeBSD
curl -fsSL https://raw.githubusercontent.com/Gozargah/Masir/master/install.sh | bash
```

```powershell
# Windows
powershell -c "irm https://raw.githubusercontent.com/Gozargah/Masir/master/install.ps1 | iex"
```

It installs the latest release for your account only, with no `sudo` and no admin prompt, and running it again updates it. `masir` and its geo data go to `~/.local/masir`, with a link in `~/.local/bin` that is added to your `PATH` if needed; on Windows they go to `%LOCALAPPDATA%\masir`, which is added to your user `PATH`. The download's SHA-256 checksum is always checked, and the release's signature too when [minisign](https://jedisct1.github.io/minisign/) is installed. The system service stays your choice (`masir daemon enable`), and where the desktop app already provides `masir`, nothing is changed.

- **A particular version:** end the line with `bash -s -- v0.1.15` instead of `bash`. On Windows, type `iex "& {$(irm <the address above>)} -Version 0.1.15"` in PowerShell.
- **Another folder:** set `MASIR_INSTALL` for the script, as in `curl … | MASIR_INSTALL=~/apps/masir bash`.
- **Without bash** (Alpine, FreeBSD): install curl (`apk add curl`, `pkg install curl`) and pipe to `sh` instead.
- **FreeBSD** also needs `sudo` or `doas` (`pkg install doas`) for the tunnel and the service, unless you log in as root.

#### By hand

1. Download the CLI archive for your system from the **[latest release](https://github.com/Gozargah/Masir/releases/latest)** (`masir-cli-<os>-<version>-<arch>.tar.gz` or `.zip`). Each archive contains the `masir` executable along with `geosite.dat` and `geoip.dat`.

2. Extract the archive and place `masir` on your `PATH`:

   ```sh
   mkdir -p ~/.local/masir ~/.local/bin
   tar -xzf masir-cli-darwin-<version>-arm64.tar.gz -C ~/.local/masir
   ln -s ~/.local/masir/masir ~/.local/bin/masir
   ```

   Make sure `~/.local/bin` is in your `PATH` (e.g. `export PATH="$HOME/.local/bin:$PATH"` in your `~/.zshrc` or `~/.bashrc`).

   On FreeBSD, take `masir-cli-freebsd-<version>-<arch>.tar.gz` and install `sudo` or `doas` first (`pkg install doas`): Masir uses it for the tunnel and the service, unless you log in as root.

   On Windows, extract the zip into a folder such as `%LOCALAPPDATA%\masir` and add that folder to your `PATH`.

The same archive runs on Alpine and in containers; [Containers and Linux without systemd](docs/containers.md) has what differs there, and a tested Dockerfile.

---

### macOS Quarantine

Because release builds are not yet notarized with an Apple Developer ID, macOS Gatekeeper may flag them on first run. Clear the quarantine attribute once:

```sh
xattr -rd com.apple.quarantine ~/.local/bin/masir
xattr -rd com.apple.quarantine /Applications/Masir.app
```

What the one-line installer downloads isn't quarantined.

---

### Shell Completions (Optional)

Enable command-line auto-completion for your shell:

```sh
# zsh
echo 'source <(masir completion zsh)' >> ~/.zshrc
source ~/.zshrc

# bash
echo 'source <(masir completion bash)' >> ~/.bashrc
source ~/.bashrc

# fish
mkdir -p ~/.config/fish/completions
masir completion fish > ~/.config/fish/completions/masir.fish
```

PowerShell:

```powershell
if (!(Test-Path -Path $PROFILE)) { New-Item -ItemType File -Path $PROFILE -Force }
Add-Content $PROFILE 'masir completion powershell | Out-String | Invoke-Expression'
```

## Quick start

```sh
masir sub add https://example.com/your-subscription    # add a subscription
masir use                                              # pick a server, with live latency
masir connect                                          # turn masir on (TUN mode)
masir status                                           # see what's running
```

`masir connect` uses TUN mode, which needs root (Administrator rights on Windows). If its daemon isn't running with those rights, Masir starts it that way for the session: sudo asks for your password on macOS, Linux and FreeBSD (unless it remembers you), and Windows shows its permission prompt. Where sudo isn't installed or doesn't allow your account, Masir uses `doas`. To never be asked again, run `masir daemon enable` once: it installs the daemon as a system service that starts at boot. Prefer not to? `masir connect --proxy` runs proxy mode only, as your normal user.

On macOS, Linux and FreeBSD, run commands as the account that uses Masir, without `sudo` or `doas`;
Masir asks for permission when needed. On a server where you log in as root, run the same
commands as root: Masir then serves root and needs neither. One machine's service
serves one account, and any other account, root included, is told which one that is. If a service is installed but stopped, start it with
`masir daemon start`. The CLI reuses the service rather than starting a separate daemon.

Then make it yours:

```sh
masir rules add        # the guided rule wizard
masir mode direct      # (optional) send unmatched traffic direct
```

Run `masir` with no arguments for the full command list, or `masir menu` for an interactive menu of everything.

### On a server

A tunnel takes over the system's traffic, and over SSH that can include your own session. On
Linux Masir keeps connections that others open to the machine
[out of the tunnel](docs/linux-tun-routing.md), but another VPN's rules or a firewall can get in the way. So
in a remote session (SSH, or Remote Desktop on Windows) `masir connect` only tries the tunnel
at first. Once it is up, you type the short code on the screen to keep it. If you can't within
20 seconds, the daemon turns the tunnel off again by itself. So if the session freezes, wait
that long, then log in again. Nothing is saved before you confirm: a restart in the meantime
goes back too.

`masir daemon start`, `restart` and `enable` do the same when they bring up a tunnel that you
had turned on before. A boot of the machine doesn't: it has nobody to ask, so a tunnel you
confirmed comes back by itself. One that nobody confirmed is saved as off and stays off, also
after a reboot, until you run `masir connect` again; Masir stays on in proxy mode meanwhile.
Restarting a tunnel that is up already asks nothing, because your session lives with it.

```sh
masir connect --confirm-within 60    # more time to confirm (5 to 600 seconds)
masir connect --yes                  # don't ask, keep the tunnel whatever happens
masir connect --proxy                # no tunnel, so nothing to lose and nothing to confirm
```

Without a terminal (`ssh host masir connect`, a provisioning tool) nobody can be asked. Masir
then keeps the tunnel only if it sees for itself that replies still reach the SSH client and
that the connection works, and turns it off again otherwise. On Linux it checks that the client
received what the command printed; if its output goes somewhere else, and on macOS and Windows,
that the way back to the client hasn't moved into the tunnel. Where it can't tell at all, it
refuses before changing anything; use `--yes` or `--proxy` there. It also refuses, or asks
in a terminal, when the installed service is an older version that can't try the tunnel first.
In tmux or screen, what counts is where the session was started. Becoming root or another user
with `su`, `sudo`, `sudo su -` or `doas su -` doesn't make a session local.

`masir connect` also tests the connection, and fails when it doesn't work.

### Exit status

A number means the same whichever command returns it. 10 to 20 come only from `masir desktop …`,
which the desktop app runs to update a packaged Linux app.

| Exit status | Meaning |
|---|---|
| 0 | It worked. For `masir connect`, the connection does too (unless `--no-check` skipped the test) |
| 1 | It failed. The message says why, and what is left running, if anything |
| 10 | The package isn't the signed release |
| 11 | Another installer holds the package manager's lock, or another Masir update is installing |
| 12 | The package manager refused the package |
| 13 | The app is installed, and the service didn't take the new version |
| 14 | The package isn't newer than what is installed |
| 15 | The administrator dismissed the password dialog |
| 16 | The app is installed, and the service's definition still has to be brought up to date |
| 20 | The release host couldn't be reached |
| 30 | Connected, but the server doesn't respond, names don't resolve, or nothing answers. Masir stays on |
| 31 | The tunnel was turned off again: nobody confirmed it, it cut the session off, or the connection didn't work |
| 40 | `masir apply`: the file can't be applied here. Nothing was changed; correct the file |
| 42 | `masir apply --exit-code`: something changed, or would with `--dry-run` |
| 43 | `masir apply`: a subscription couldn't be downloaded. Nothing was changed; try again later |
| 130 | You quit |

`masir doctor` answers with its worst finding instead: 0 for none, 1 for a warning, 2 for a problem.

## Routing rules

Rules are checked top to bottom; the first match wins. Traffic no rule matches goes to the **routing mode**: `proxy` (the default) or `direct`, switched with `masir mode`. With no server selected yet, Masir has to send it direct until you pick one. Local network traffic and DNS are handled by built-in rules, so you never lock yourself out.

Each rule sends its traffic to one of:

- `proxy`: the active server
- `direct`: straight out, skipping the proxy
- `block`: dropped
- a specific server, from any subscription (`--via <server id or name>`). If the server later leaves its subscription, the rule blocks its traffic; `--if-missing proxy` uses the active server instead. Rules pinned before this choice existed keep using the active server
- a custom Xray outbound (`outbound:<tag>`)

```sh
# open a wizard to define a rule step by step (Recommended)
masir rules add

# Iranian websites and addresses go direct
masir rules add --domain geosite:category-ir --ip geoip:ir -o direct

# Telegram, with all its helper processes, through the proxy
masir rules add --app /Applications/Telegram.app/ -o proxy

# Google always through one specific server, whatever the active one is
masir rules add --domain geosite:google --via <server-id>

# Block ads and trackers
masir rules add --domain geosite:category-ads-all -o block

# SSH always direct
masir rules add --port 22 -o direct

# Anything Xray understands, as raw rule JSON
masir rules add --name lab --json '{"source":["192.168.1.0/24"],"network":"udp"}' -o direct
```

Matchers combine within a rule (all must match), and each accepts a comma-separated list:

| Flag | Matches | Examples |
|---|---|---|
| `--domain` | websites | `example.com`, `geosite:google`, `domain:x.com`, `keyword:cdn`, `regexp:...` |
| `--ip` | destination addresses | `1.2.3.4`, `10.0.0.0/8`, `geoip:ir`, `geoip:private` |
| `--port` | destination ports | `443`, `1000-2000` |
| `--network` | transport | `tcp`, `udp` |
| `--protocol` | sniffed protocol | `http`, `tls`, `quic`, `bittorrent` |
| `--process`, `--app` | the app sending the traffic | `Telegram`, `/Applications/Spotify.app/` (a path ending in `/` matches everything inside) |
| `--source` | the sending device, when sharing over LAN | `192.168.1.20` |
| `--source-port` | the sending port | `5000-6000` |

Manage rules with `masir rules` (list), `masir rules edit <name>` (an interactive editor, or flags such as `--rename`, `--append`, `--unset`), `masir rules rm`, and `masir rules test <domain|ip>` to see exactly where a destination would go right now and which rule decides (`--json` for scripts). `masir rules disable <name>` and `masir rules enable <name>` turn a rule off and on without removing it.

The order of the rules decides which one wins. `masir rules move <name>` takes `first`, `last`, `up`, `down`, `before <other>` or a number; in the app, drag a rule up or down in its list. A rule that is off keeps its place.

Geo data comes from [Loyalsoldier/v2ray-rules-dat](https://github.com/Loyalsoldier/v2ray-rules-dat), refreshed daily upstream: `geosite:` is the v2fly domain list with hundreds of thousands of extra domains (a far larger ad and tracker list, for one), and `geoip:` covers every country by its two-letter code (`ir`, `de`, `us`, ...) plus lists such as `private`, `google`, `telegram`, `netflix`, `twitter` and `cloudflare`.

The rule wizard's website and address pickers include a country shortlist (Iran, Russia, China, Turkmenistan, Pakistan, and other restricted networks) and search every country in the installed data. Type a country name, adjective or code — `russia`, `russian`, `ru`, `turkmenistan`, `uae` — and the flags follow.

## Settings

```sh
masir settings                       # interactive
masir settings set mixedPort 7891
masir settings reset mixedPort
```

| Key | Default | What it does |
|---|---|---|
| `routingMode` | `proxy` | Where traffic no rule matches goes: `proxy` or `direct` |
| `mixedPort` | `7890` | The local proxy port, SOCKS5 and HTTP on one port |
| `allowLan` | `off` | Let other devices on your network use the proxy |
| `alwaysOnProxy` | `off` | Keep the proxy port up even while masir is off |
| `dohDns` | `https://1.1.1.1/dns-query` | DNS over HTTPS, reached through the proxy |
| `dnsServers` | `1.1.1.1, 8.8.8.8` | Plain DNS. Only used to resolve the names of proxy servers, directly; every other lookup goes to `dohDns` |
| `gateway` | `198.18.0.1/30` | IPv4 range for the TUN interface |
| `subInterval` | `720` | Minutes between background subscription refreshes (5 to 43200) |
| `logLevel` | `warning` | Xray's own log level: `debug`, `info`, `warning`, `error`, or `none`; `masir logs` shows these |
| `analytics` | `on` | Send anonymous usage and error events to PostHog, through your selected server only, once the first-run notice has been shown |

**The proxy has no authentication.** The mixed inbound (SOCKS5 + HTTP) on `mixedPort` is `noauth`: anyone who can reach the port can use your proxy. By default it listens on `127.0.0.1` only. With `allowLan on` it listens on every interface, so every device on your network can use it; keep it off on networks you don't trust.


## Commands

| Command | What it does |
|---|---|
| `masir connect [--proxy] [--no-check] [--yes]` | Turn masir on: TUN mode, or proxy mode only with `--proxy`. Over SSH it [asks you to confirm](#on-a-server) |
| `masir disconnect` | Turn masir off; the daemon keeps running |
| `masir status [--no-check] [--json]` | Daemon, Xray and live connectivity |
| `masir doctor [--json] [--all]` | Read-only health checks that name the cause and the fix |
| `masir use [id\|name] [--fastest]` | Switch the active server |
| `masir mode [proxy\|direct]` | Where traffic no rule matches goes |
| `masir sub` | List subscriptions with traffic and expiry; `add`, `edit`, `move`, `reset-order`, `update`, `rm`, `test` |
| `masir server` | Your own servers: `add` them from share links, a file (`--file`) or stdin (`-`), `share`, `copy`, `rename`, `edit`, `rm`, `list`. `move` puts any server above or below the others of its subscription |
| `masir rules` | List rules; `add`, `edit`, `move`, `rm`, `test`, `check`, `enable`, `disable` (`--all` for every rule) |
| `masir settings` | An interactive settings menu; `list`, `get`, `set`, `reset` |
| `masir export [-o <file>] [--redact]` | Write the whole setup as one file |
| `masir apply <file> [--dry-run] [--prune]` | Make this machine's setup match such a file |
| `masir update [--check [--json]]` | Install the latest masir release |
| `masir update geo [--disable-broken-rules]` | Refresh geosite.dat and geoip.dat, unless that would break a rule |
| `masir update pause\|resume\|stop\|status` | Control an update in progress |
| `masir traffic [--json]` | Download and upload through masir, live |
| `masir logs [--no-follow] [--level debug\|info\|warn\|error]` | Show recent daemon and Xray activity, then follow it |
| `masir get-config` | Print the exact Xray config masir runs |
| `masir daemon start\|stop\|restart\|enable\|disable` | Manage the daemon and the system service. Over SSH they [ask you to confirm](#on-a-server) a tunnel that comes up |
| `masir daemon rollback` | Put the service's previous version back after an update that didn't start |
| `masir menu` | Every command, one pick away |

Every command has `--help` with examples.

## One file for the whole setup

`masir export` writes your subscriptions, servers, rules, settings and active server as one JSON file, and `masir apply` makes a machine match it: to set up a server without the interactive steps, keep the setup in version control, or take it to another machine.

```sh
masir export -o setup.json             # readable only by you
masir apply setup.json --dry-run       # show what would change
masir apply setup.json && masir connect
masir export | ssh server masir apply -
```

Applying the same file again changes nothing. All of the file is applied or, if anything goes wrong, nothing is. What the file doesn't have is left alone unless you pass `--prune`, and masir isn't turned on or off. **The file holds your subscription addresses and servers**, so treat it like a password; `--redact` leaves them out. The format, the exit codes and an example for provisioning a server are in [docs/setup-file.md](docs/setup-file.md).

## Right-to-left text

Masir automatically shapes and reorders Persian/Arabic text on terminals that don’t
do bidi themselves. On Windows it leaves the text to the terminal by default, because
the current Windows terminal handles the shaping and ordering itself.

Override the guess with `MASIR_BIDI`:

```powershell
# powershell
$env:MASIR_BIDI = "on"    # force masir's shaping/reordering
$env:MASIR_BIDI = "off"   # leave the text to the terminal
```

```sh
# unix
MASIR_BIDI=on masir use
MASIR_BIDI=off masir use
```

Use `on` if your Windows terminal shows reversed or disconnected Persian text. Use
`off` if your terminal already renders RTL correctly and Masir’s extra shaping is
reversing it.

## Privacy

Masir collects anonymous usage statistics and error reports to help improve it, sent only through your selected server. Nothing is collected before a one-time notice on your first run. To turn it off, use the switch in the walkthrough or in Settings, or run `masir settings set analytics off` (or set `DO_NOT_TRACK=1`). The details are in [docs/telemetry.md](docs/telemetry.md).

Website rules show the site's icon. Masir asks Google for it, only through your selected server and only while it is connected, and sends just the site's name (`example.com`). Until then the rule shows a letter.

## Scripting and the API

Output is plain text whenever it isn't going to a terminal, and the commands that report something speak JSON:

```sh
masir status --json | jq '.connectivity.proxy'
masir rules --json
masir settings list --json
masir traffic --json
masir use --fastest && masir connect --proxy
masir apply setup.json --json | jq '.changes'
```

The daemon's gRPC API (`masir.daemon.v1.DaemonService`, defined in [`libs/masir-proto`](libs/masir-proto/proto/masir/daemon/v1/daemon.proto)) listens on a Unix socket (a named pipe on Windows), with server reflection enabled, so tools like [grpcurl](https://github.com/fullstorydev/grpcurl) work out of the box. Where the socket is depends on how the daemon runs, and neither needs root to connect:

- A daemon running as you (proxy mode, or before you've asked for TUN) listens on `daemon.sock` in the config folder.
- The root daemon (the system service, or a TUN session) listens on `/var/run/masir/<your uid>.sock`.

Only you and root may connect; the kernel checks who is on the other end.

```sh
SOCK="unix:///var/run/masir/$(id -u).sock"                              # root daemon
SOCK="unix://$HOME/Library/Application Support/masir/daemon.sock"      # daemon running as you (macOS)
grpcurl -plaintext "$SOCK" list
grpcurl -plaintext "$SOCK" masir.daemon.v1.DaemonService/GetStatus
```

The API covers everything the CLI does and more: custom inbounds and outbounds, live
status streaming, log streaming, per-server latency tests, cumulative per-server traffic
totals retained across Xray restarts within a daemon session,
and update jobs with progress, pause, resume and stop. Status includes a revision counter
for caching state; see the protobuf comments for its contract and the traffic counters
that can change independently.

## Security

Masir's daemon can run as root (for TUN), so it is built not to be a way for other software on your machine to become root. [SECURITY.md](SECURITY.md) explains what it protects, what it doesn't, and how to report a problem.

## Platform support

| | macOS | Linux | Windows | FreeBSD |
|---|---|---|---|---|
| Desktop app | yes | yes | yes | no |
| Proxy mode | yes | yes | yes | yes |
| TUN mode | yes | yes | yes | yes |
| System service | launchd | systemd, OpenRC | Windows service | rc.d |
| Updates | yes | yes | yes | yes |

On Windows, TUN runs on the [Wintun](https://www.wintun.net) driver, built into `masir.exe` and written beside the service's copy when it starts, and Masir keeps DNS queries inside the tunnel with Xray's Windows Filtering Platform rules, so lookups can't leak through other network adapters. Windows TUN support is new: if something doesn't work on your setup, please open an issue with the output of `masir logs`.

FreeBSD has the command line only, on amd64 and arm64. It is tested on FreeBSD 15.1; [docs/freebsd.md](docs/freebsd.md) covers the service, the tunnel and what differs from Linux.

## Building from source

You need Go 1.27 or newer.

```sh
git clone https://github.com/Gozargah/Masir.git
cd Masir
make build                  # dist/masir
```

For geo rules, put `geosite.dat` and `geoip.dat` next to the binary, or let `masir update geo` fetch them.

## License

Masir's source code is licensed under the [GNU Affero General Public License v3.0](LICENSE)
(SPDX: `AGPL-3.0-only`).

Third-party components and assets retain their respective licenses, including the
[flag icons](apps/masir-gui/resources/flags.LICENSE.txt) and
[Wintun](libs/masir-daemon/internal/wintun/LICENSE.txt). Every download includes
[their notices](apps/masir/THIRD_PARTY_NOTICES.txt); `masir licenses` prints them.

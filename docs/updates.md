# Updates

Two signed channels update masir: the daemon and command line from the release's minisign
`checksums.txt`, and the desktop app from MyGo's ed25519 manifest. This is how they run,
what they download, and how a change stays compatible with copies already installed.

## What asks, and when

| Who | When | Costs |
|---|---|---|
| the daemon | a minute after it starts, then hourly while its cache is a day old | one GitHub request, none while the cache is fresh |
| the app | on a status, when the daemon's cache is a day old | one request, from the daemon's cache |
| the app | when the person opens the panel (macOS) or focuses the window, at most every 10 minutes | a conditional request: a 304 when nothing changed |
| the app | the signed app feed, once per release it hasn't answered for, and every 6 hours | the feed resolution |

`CheckUpdate.max_age_ms` is how a UI says how old an answer it will accept. The daemon
answers from its cache when it is younger, asks GitHub otherwise, and never trusts a
release more than a day old: a longer ask is capped. GitHub's `ETag` is kept with the
cached release, so a check that finds nothing new is a `304` with no body. That saves the
download, not the quota: an unauthenticated request counts even when it answers `304`
(measured, not assumed). Six an hour is a tenth of GitHub's 60-an-hour limit for an IP,
and the app feed is read from `github.com`, which is not the API and has no such limit.

A whole check has 30 seconds in the daemon (`limits.Action`), both paths and every page of
it, and the path asked first gets at most half of what is left, so one that holds the
request leaves the other some time. Who asks while a check of the same channel runs gets its
answer instead of starting a second one, and may leave at any moment; a check that nobody
waits for any more is cancelled. The app and the command line wait 5 seconds longer
(`limits.Grace`), the app for the daemon and the app feed together. Then they say "Couldn't
check for updates. Try again later.", and the app shows its version again. A check nobody
asked for fails in silence, and is tried again as the table says.

A hidden prompt (`IgnoreUpdate`) is for one version. It stays hidden across checks — a UI
that asks every ten minutes must not bring it back — and clears when a newer release is
published, or when the daemon restarts.

## The path the app's requests take

MyGo's updater asks for the app feed, the deltas and the archives through the client in
`apps/masir-gui/update_proxy.go`. In proxy-only mode nothing else would carry them, since
Masir never changes the system's proxy settings.

- **While the daemon reports its proxy running**, requests go through it: HTTP `CONNECT` to
  `127.0.0.1` and the port that runs, also when Allow LAN listens on every interface.
- **Otherwise** they go as MyGo sends them by itself: through the proxy of the environment
  or the system, or directly. The app never starts the proxy or connects for an update.
- **When the path in use brings no response, the request is tried once on the other.** This
  covers a proxy that stopped or started a moment before its status arrived, and an active
  server that is dead. While the proxy runs, the first path has 15 seconds to bring a
  response's headers. If the proxy doesn't and the other path answers, requests start there
  for 30 seconds, or until the proxy restarts, so the redirects of one check don't each
  wait. A `403` or `429` through the proxy is asked for once more on the other path, because
  GitHub limits its API by address and many people share a server's.
- **A download that breaks halfway fails** and offers **Retry**, which starts it over by the
  same rules, so through the proxy while it runs. A break after the headers doesn't move
  requests to the other path: it is often a moment's loss, and the direct path may be
  blocked or throttled. If downloads keep breaking, connect to another server. A delta that
  breaks falls back to the full archive. The shared update restarts the service only after
  its download is complete and verified.

The path changes nothing about trust. Requests for a release are HTTPS end to end on both,
MyGo refuses a redirect to anything else, and an archive or delta that isn't signed with
the app's key is never installed. No timer drives any of this: the daemon's status stream
sets the proxy's address, and each request reads it.

A packaged Linux app downloads through the bundled CLI instead (see
[Linux packages](#linux-packages-debrpm)).

## The path the daemon's requests take

The daemon asks GitHub for the release of Masir and of the geo data, and downloads the
checksum list, its signature and the archives (`update.Clients`). It follows the same
order as the app:

- **While its proxy runs**, a request goes through it, and directly when that fails. A
  status that isn't success counts as a failure, so a `403` or `429` through the proxy is
  asked for once more directly.
- **Without a running proxy** it goes directly. The daemon never starts the proxy or
  connects for an update.
- **When the proxy fails and the direct path answers**, requests start directly for 30
  seconds, with the proxy as the backup, so the requests of one update don't each wait for
  a dead server. Selecting another server, a change of the selected one's settings, or Xray
  starting again ends that at once: the proxy is another one then. On either path, connecting has 15 seconds, the TLS handshake 15
  and a response's headers 30.
- **A download that breaks** is continued on the other path with a `Range` request, from
  the bytes already on disk.
- **A download that stops** counts as broken after 60 seconds without a byte
  (`limits.Stall`): a server or a filter can keep a connection open and send nothing for
  ever. A slow download that moves has no limit. When the other path brings nothing either,
  the job fails with "The download stopped. Try again." and lets go of the update lock. What
  arrived stays on disk; a retry of the same release goes on from it, and the whole file is
  verified as always.
- **A geo refresh the daemon starts itself** has 15 minutes for its requests and downloads
  together, because nobody watches it and it keeps every other update out. Then it fails the
  same way, and the next hourly check goes on from what arrived. `masir update geo` has only
  the limit on silence. Neither limit applies once the new files are being installed.

The Linux package download of the bundled CLI (`desktop fetch-package --proxy`) uses the
same clients and so the same order and limits.

## Update channels (Stable / Beta)

Masir supports `stable` (default) and `beta` update channels for application, daemon,
and CLI releases (`geo` data updates remain unaffected):

- **Release selection**: on `stable`, the daemon queries GitHub's `/releases/latest`
  endpoint. On `beta`, it reads all pages of `/repos/<repo>/releases?per_page=100`,
  skips drafts and
  non-SemVer tags, and selects the highest valid SemVer tag (so a final `v0.1.15` still
  ranks higher than `v0.1.15-beta.2`, and `v0.2.0-beta.1` beats `v0.1.15`). The desktop
  updater mirrors this setting via `mygo.Updater.SetPrereleases(bool)`.
- **Per-channel cache**: the daemon stores cached release metadata, `ETag`, and
  `IgnoredVersion` separately per channel. `Status.LatestRelease` always reflects the
  currently saved channel, so a one-shot beta lookup neither leaks into `Status` while on
  `stable` nor overwrites `stable`'s `ETag`. Switching channels swaps `Status.LatestRelease`
  and causes the GUI to clear stale offers, discard in-flight old-channel checks, sync
  `SetPrereleases`, and trigger a fresh check.
- **Persistent vs one-shot**: save the channel with `masir settings set updateChannel
  <stable|beta>` or in GUI **Settings → System → Beta Updates** (which stays disabled
  during an active update, and is left untouched by **Restore Defaults**). For a single
  CLI check or install without changing saved settings, pass `masir update --channel
  <stable|beta>`. Older daemons ignore unknown channel fields and answer from their
  default channel; the CLI warns when the response channel differs from the flag.
- **Returning to Stable**: switching from a running pre-release build back to `stable`
  never downgrades; Masir stays on that build until a higher `stable` release is
  published.
- **Beta release tags & Linux packages**: tag releases with a SemVer pre-release suffix
  such as `v0.1.15-beta.1` without build metadata (`+build.1` and similar suffixes
  are unsupported by RPM and Arch packaging). GoReleaser sets
  `prerelease: auto`, and `.github/workflows/release.yml` publishes hyphenated tags with
  `--prerelease --latest=false` so GitHub's Latest badge stays on Stable. `.deb` and
  `.rpm` package metadata map `-` to `~` (and Arch `pkgver` removes the `-`), while
  release asset names retain the SemVer tag (`masir-desktop-linux-<v>-<arch>.*`); the
  packaged Linux updater normalizes `~` back before comparing versions. Missing or
  inapplicable desktop `.delta` patches fall back to full archives.

## What an update downloads

Every download is `<app>-<role>-<os>-<version>-<arch>`.

| Download | Holds |
|---|---|
| `masir-cli-<os>-<v>-<arch>.tar.gz` | masir and both geo files: offline installation and combined updates |
| `masir-desktop-portable-<os>-<v>-<arch>.tar.gz` | the app, on macOS and Linux; also the archive its updater reads |
| `masir-desktop-update-windows-<v>-<arch>.tar.gz` | the app on Windows, where the portable download is a `.zip` |
| `masir-desktop-linux-<v>-<arch>.deb` | the Linux app for apt; also what a packaged app updates itself with |
| `masir-desktop-linux-<v>-<arch>.rpm` | the Linux app for dnf; also what a packaged app updates itself with |
| `masir-desktop-<from>-to-<v>-<os>-<arch>.delta` | the change from the previous app release |

The CLI updater downloads the full archive and installs its executable and both geo files
as one release. Windows CLI archives use `.zip`; other systems use `.tar.gz`. Thin
`masir-cli-update-…` archives are no longer published. Desktop deltas remain optional:
a missing or inapplicable delta falls back to the full desktop payload.

### Transition from binary-only updates

The previous updater already falls back to the full archive when the thin archive is
absent. Keep the full asset names, `checksums.txt`, its minisign signature and the signing
key unchanged. Existing clients can install this release without a reinstall, but their
old updater extracts only the executable: existing geo files stay unchanged during that
first update. Once the new daemon is running, later updates install the bundled geo pair
as well. There is no extra first-launch download. Very old clients must be checked against
their shipped naming convention before claiming compatibility.

## What an update installs

On macOS, Windows and writable Linux installs, **New Update** downloads and verifies
the desktop payload. **Install Update** then commits it and restarts the app as needed.
The GUI waits for the desktop feed before choosing an update path. A failed feed
check leaves a retry action and does not start installing the daemon alone.

When both sides have the same newer release and a privileged service is running,
the patched GUI downloads only the desktop delta or full archive. MyGo verifies and
reconstructs the complete app, then invokes a preparation hook before app replacement.
The GUI streams the bundled executable and geo pair, plus `service-update.json` and its
minisign signature, to the daemon. These two small metadata files live inside the existing
desktop payload; they are not additional release assets.

Desktop bundles store geo data as `geoip.dat.gz` and `geosite.dat.gz`, with expanded
sizes and SHA-256 hashes in `geo.json`. The component signer hashes the verified
expanded bytes, and the GUI expands them while streaming to the service. The signed
descriptor and import protocol still name the original `.dat` files; existing
import-capable services need no protocol upgrade. Both gzip integrity and expanded
size/hash limits are checked before an import can complete. The service independently
checks its signed descriptor and every received byte as before.

The initial v0.1.0 release establishes shared desktop import. Keep compressed resources and their GUI decoding support
in the same release: an intermediate GUI with raw-only shared import cannot prepare
a later compressed desktop payload. This compatibility check matters when splitting
or backporting these changes.

Initial service installation expands and verifies both resources in private staging
before replacing the service executable. Installed services and standalone CLI archives
continue to use raw `.dat` files. Without a service, the bundled daemon materializes a
verified pair outside the application: in the user's config cache, a root-owned Unix
run directory, or a protected Administrators-owned Windows cache. A content-addressed
directory is published only when the entire pair is complete. Its original hashes
are retained to distinguish managed data from later manual replacements. The selected
cache is remembered across bundle versions: if either file differs, the pair remains
selected and is never regenerated over the changes. Unchanged data can advance to a
new bundled pair. As with the previous immutable bundle data, direct geo updates for this cache
ask the person to update the app. Service geo updates remain independent. No first-run
download is needed, and extraction never changes the signed app bundle.

The daemon verifies that descriptor with its own embedded minisign keys (never with the
development unsigned override). The signed role, version, OS, architecture, exact component
names, sizes and SHA-256 hashes authorize the transfer. A bounded local stream writes only
those three files into private staging (root-controlled on Unix; Administrators-owned
with protected System/Administrators-only ACLs under Program Files on Windows), and every
byte is checked before preflight or execution. The existing combined installer installs the executable and geo pair without
restarting. MyGo then commits the app; the GUI asks the service manager/daemon to restart,
checks the expected version and tunnel, reconciles the service definition and relaunches.
A failed service import prevents app commit; a failed app commit leaves the old daemon
process running and the prepared service version on disk. Retrying an identical service
payload preserves its earlier rollback backups. The copies remain protocol-compatible
through this interval; this is not a crash-atomic multi-file transaction.

Older installed services do not advertise import. The patched GUI still prepares the
complete signed desktop payload and waits for **Install Update**, then runs its bundled
CLI's offline service installer with administrator permission. That installer independently
verifies the components in private staging and restarts the service. The GUI commits the
app, follows the service restart without requesting a second restart, and relaunches.
No separate CLI archive is needed for this transition. Stock/unpatched source builds and releases
whose desktop/daemon versions differ retain the independent CLI archive followed by the desktop update. Standalone CLI updates still
use the signed full CLI archive. With no service and a bundled daemon, the desktop update
continues to replace the bundle and restart its daemon as before.

Deltas remain useful: they reconstruct the same complete app with less network traffic.
A failed or unavailable delta falls back to the full desktop archive, so "one part" means
one shared desktop update, not a guarantee of exactly one HTTP request.

The app bundle has one writer (MyGo's updater). A daemon or CLI inside `*.app` refuses to
replace itself and says to update the app.

### Traffic while the service restarts

The restart takes the tunnel down for a moment. So that nothing leaves around it, a second
process runs meanwhile: `masir daemon hold`. It opens a TUN of its own before the old one
goes away, with more specific routes, and drops what arrives there. Programs send it again
a moment later. The daemon starts it when it restarts itself into a new version; an
elevated `import-desktop`, `sync-unit`, `install-package` or `rollback` starts it before it
restarts the service.

- A connection that a program opens meanwhile goes on afterwards on Linux. On Windows,
  macOS and FreeBSD its address goes away with the hold, so it fails at once and the program
  can try again; on macOS and FreeBSD the hold refuses it for that (the first 4,096).
- It ends as soon as the new daemon reports a running tunnel, or that masir or TUN mode is
  off.
- After 30 seconds (`hold.Limit`) it ends anyway. A machine on which the hold itself needs
  more than ten seconds to start gets three times what it needed, at most 90 seconds,
  because the new daemon is as slow there. **A failed update then has network, but
  without the tunnel**, and the system's DNS is restored. The same happens at once when
  the hold's process dies: the system removes its TUN and routes. If it is killed on
  macOS, Linux or FreeBSD and no new daemon starts either, the DNS stays with masir until one does,
  as after a crash (`masir daemon start`). On Linux systemd ends it
  when the new version crashes, so the network is back sooner there. OpenRC's supervisor
  starts the new version again instead, and the hold waits for that until its limit.
- A tunnel on trial (`masir connect` in a remote session) isn't held: the next daemon comes up
  without it.
- An update never depends on it. If it can't start within 30 seconds, the daemon logs why
  and restarts as it did before.
- On macOS and Linux the old daemon leaves the system's DNS pointing at itself and the new
  one adopts it (`systemdns.Leave`, `Adopt`), because the local network's resolver has a
  more specific route than the hold. The hold's lock, `/var/run/masir/hold.lock`, tells
  them. Whoever changes the system's DNS has a second lock, a daemon for as long as its
  tunnel runs, so the end of a hold can't undo what a daemon that is just starting has set
  up. FreeBSD does the same with an entry of its own in `resolvconf`, since Xray removes the
  tunnel's. On Windows a WFP filter keeps lookups in, only when the service's own binary runs the
  hold: during an offline desktop import or a rollback they can still reach the local
  resolver. Those run from a directory that the driver can't be loaded from, so a copy of
  `wintun.dll` stays in `%ProgramFiles%\masir-hold` until the service is removed.
- A version from before the hold restores the system's DNS when it starts. After a
  rollback to one, lookups can reach the local resolver until its tunnel runs; other
  traffic is still held.
- What the tunnel doesn't carry anyway isn't held either: the local network and other VPNs.
- `masir daemon restart`, `enable` and a crash are not updates and hold nothing.
- The version that is being replaced has to know the hold. The first update to a version
  with it restarts as before, unless a command in the list above does it.

### Replacing the desktop app manually

Launching a newer signed desktop app compares its release with the installed daemon
and offers **Finish Update** in the footer and Settings update control. Opening the app
never installs or elevates. The installed service is identified from its reported
status, even when the app selects a bundled CLI because the legacy service path moved.

Clicking the action requests OS administrator permission and runs the bundled CLI's
`daemon import-desktop` helper directly. While the password dialog is open the control
shows **Enter Password…**; cancelling the dialog returns to **Finish Update** without an
error. The helper independently verifies the signed local
components, preflights the rules, preserves custom geo files and rollback backups, and
restarts the service through the supervisor. The GUI confirms the running version and
tunnel before reporting success. Other failures display **Retry** with the error in the
tooltip; status events do not retry them or fall back to GitHub.

Equal versions, newer services, development versions and bundled fallback daemons are
left alone. Missing local components produce a visible error on click, before any
administrator prompt. Unsigned or altered components fail verification in the helper;
there is no release-download fallback for this action.

The bundled helper works offline and with private repositories: it never asks GitHub for assets. The helper uses
its own embedded signing keys, checks the installed service version, independently
verifies the manifest and all component bytes in protected staging, and uses the existing
geo-preserving installer and rule preflight. It stops the old service through the OS
supervisor only after verification/preflight, rechecks saved rules after stopping, and
restarts the installed service on both success and failure. A process lock serializes
helpers; a crash releases it. A rejected signature, declined permission, or failed
preflight stays visible for explicit retry and does not trigger a download.
The elevated compatibility helper uses the new installer’s custom geo preservation policy
even when the installed service predates it.
On Windows, user-owned service directories are migrated into a fresh
Administrators-owned directory. Pre-0.1.0 unauthenticated user-owned executables are refused
and require reinstalling the service (`masir daemon enable`). Fixed-name geo files are preserved
through no-follow, single-link snapshots; old DLLs are not copied. The old tree is retained under
a random `.geo-*.legacy` sibling for administrator recovery, never recursively deleted by the
helper. An unsafe recovery target is refused rather than restarted.

On macOS the service installs under `/Library/PrivilegedHelperTools/masir`, whose parent is
root-controlled. Legacy `/usr/local/lib/masir` services outside root control are refused and
require reinstalling the service (`masir daemon enable`). The helper pins the service directory,
rejects links and non-regular/oversized resources, preserves custom geo data and service icons,
and publishes into the protected location after signature and rule checks. An app-managed CLI link
to the old service is repointed to the current bundled CLI.

The app-managed CLI is a link into the app on macOS/Linux and the app's bin directory on
the Windows user PATH, so replacing the app at the same location updates that command too.
Unrelated standalone or package-manager CLI installations are not overwritten. This
repository has no ownership record that would safely identify those as app-managed.

For a standalone CLI left behind by a desktop update, run `masir update`. When the
daemon is current, it verifies a private snapshot of the service binary with `--version`
and repairs the CLI from that same snapshot only for a matching, newer release.
Manual recovery keeps the snapshot until replacement succeeds, then removes it.
`--check` only reports the skew. If no service copy can be confirmed,
`masir update --force` downloads the release again.

The bundled geo pair replaces the active pair only when the installed provenance still
matches. Custom or legacy data without provenance is preserved.
It is the release's tested baseline, not a promise of newer upstream data; `masir update
geo` still fetches the latest upstream pair separately. If the baseline cannot build an
enabled rule, the combined update fails before changing any active file. The previous
pair is retained as `.previous` alongside the active data, and a binary installation
failure restores it. Service rollback restores the saved binary and saved geo pair when
both data backups exist. CLI and geo jobs are serialized, including background refreshes.

## Linux packages (.deb/.rpm)

The `.deb` and `.rpm` install the app in `/opt/masir-desktop`, which root owns. MyGo's
updater turns itself off when it can't write the app's folder, so a packaged app never
reads the signed app feed. `/opt/masir-desktop` has one writer: the package manager.
The app updates it through the bundled CLI, and the daemon and CLI treat
`/opt/masir-desktop/bin/masir` as the app's own copy. They don't replace it themselves:
`masir update` there says to update the app.

At launch the app looks once for the package that owns its executable (`dpkg-query -S`,
then `rpm -qf`). A development build, or one whose version isn't a release, never enters
this flow. The version to install is the daemon's latest release, since the app feed
can't be asked.

**New Update** downloads and verifies the package. **Install Update** begins installation and requests administrator permission.

1. **Download, as the person.** The bundled CLI's `desktop fetch-package` downloads the
   package, `checksums-desktop.txt` and its `.minisig` into the app's cache
   (`~/.cache/<App>/updates/<version>`). It goes through Masir's local proxy first,
   but only when the proxy is already running: the update never starts it. It tries
   directly when the proxy fails, and when no proxy runs.
   A paused download resumes, and downloads of other versions are deleted. The CLI
   verifies the signed list and the package before it reports success, and refuses a
   signed package of another version or format than the one asked for.
2. **Install, as root.** On the second click, the app checks that the bundled CLI and every directory above
   it are owned by root and not writable by anyone else. It then runs that exact file
   through `pkexec masir desktop install-package`. No custom polkit policy is involved,
   so the person types their password every time. The root command trusts nothing the
   person can still write, and works in this order:
   - take `/var/lib/masir-desktop.update.lock` (`flock`), so a second install fails
     as a busy installer instead of deleting the first one's staging. apt, dpkg and
     the service import inherit the lock, so it holds until they end too;
   - copy the three files, as regular files opened with `O_NOFOLLOW` and capped in
     size, into a fresh 0700 directory under `/var/lib/masir-desktop.update-*`
     (left-over ones from a killed run are removed first);
   - verify that copy against the signed list, with the minisign keys built into the
     CLI. The version comes from the signed line, never from the file name;
   - read the package's own metadata (`dpkg-deb`/`rpm`): it must be `masir-desktop`
     at the signed version, and newer than the installed package. A package dpkg
     holds unpacked or half-configured may be finished at its own version, but never
     replaced by an older one;
   - install the copy with `apt-get install -y` (dpkg lock timeout 0, so a busy
     installer fails at once) or `dnf install -y`;
   - with a service installed and older than the package, run the *new* bundle's
     `daemon import-desktop` and `daemon sync-unit`. The service and its unit are
     updated with the same password. When the service binary is already current,
     synchronize its unit under the same authorization. If the process still needs
     a restart and synchronizing the unit did not restart it, use
     `systemctl try-restart`. A stopped service stays stopped.

Then the app deletes its download, follows the service restart and relaunches. Without a
service, the app restarts its bundled daemon as an app update does.

The app reads the exit status of `masir desktop …`; the README has [every one](../README.md#exit-status).

What the control shows:

| Case | Control | Tooltip |
|---|---|---|
| password dialog cancelled | **Install Update** again | — |
| account not allowed to elevate | Update failed | Your account isn't allowed to install software. |
| no polkit agent (or its text fallback can't start) | Update failed | Download the new version from the release page and verify its signed checksum before installing. |
| 10 | Update failed (the download is deleted) | The download didn't match the signed release; nothing was installed. |
| 11 | Update failed | Another installer is running. Try again in a minute. |
| 14 | Update failed | This version is already installed. Restart Masir. |
| 20 | Update failed | GitHub isn't reachable. Connect Masir and try again. |
| 21 | Update failed (the download is kept) | The download stopped. Try again. |
| 12, other | Update failed | the last line of the package manager's error |
| 13 | the app relaunches | the new app offers **Finish Update** for an outdated daemon |
| 16 | the app relaunches | **Finish Update** retries the service unit even when the daemon is already current |

The new app stays installed if the service step fails.

A portable copy unpacked into a folder the person can't write is not a package. Its daemon
still updates, and the app tooltip says to download the new version from the release page.

Installs of 0.1.6 and older predate this flow and need one manual install of a newer
package:

```sh
sudo apt install ./masir-desktop-linux-<v>-<arch>.deb
sudo dnf install ./masir-desktop-linux-<v>-<arch>.rpm
```

The `.rpm` path is untested. dnf5 may refuse an unsigned local package without
`--nogpgcheck`, which the minisign check would make safe, and dnf4 may wait on its lock
instead of failing with code 11.

### Testing package updates locally

`MASIR_DESKTOP_RELEASE_BASE` points the CLI at another release host, and only a loopback
address is accepted. In the app, `MASIR_DESKTOP_RELEASE_VERSION` stands in for the daemon's
latest release, and only together with a loopback base.
`scripts/build-test-packages.sh <out> <version>…` builds `.deb` packages signed with a
throwaway key (in `<out>/test-key.env`), laid out like a release. It calls
`scripts/build-gui.sh` rather than `make gui-local`, because the Makefile includes `.env`,
whose release keys would replace the test key. Serve `<out>` with
`python3 -m http.server 8799 --bind 127.0.0.1`, install the lower version with apt, and
launch it with both variables. Restore a real release afterwards: the test packages trust
only the throwaway key.

## Compatibility rules

A release must work with the copies already installed, in both directions:

- **Protocol**: additive fields only, never reuse a field number, and a new enum value
  only reachable when a client asks for it. `buf breaking` in `make proto-lint` enforces
  the field rules.
- **Hints, not requirements**: `max_age_ms` is a hint. A daemon that predates it ignores
  the field and answers from its daily cache, which is what the app did before the hint
  existed. `defer_restart` is only ever set by a GUI that handles a daemon which restarts
  anyway (an older daemon ignores the field and restarts at the end of the job).
- **Asset names have fallbacks**: a client asks for the exact name, then for the older
  name it knows. Keep the full CLI names and desktop manifest URLs stable. Thin CLI assets may be
  retired because the previous updater falls back to the full archive.
- **Every asset is signed**: new downloads join `checksums.txt` (minisign) or
  `checksums-desktop.txt` (minisign). Deltas are covered by both the signed manifest and
  the desktop list (they are named `masir-desktop-…`). The app's manifest is signed with
  the MyGo ed25519 key. A build without its key refuses updates rather than installing an
  unverified one.
- **One version number**: `mygo.json` and the release tag are the same number, so the app
  can key its feed check on the release the daemon reports. The 6-hour fallback keeps that
  from being load-bearing if the two ever diverge.

## Verifying a release by hand

```sh
minisign -V -P <MASIR_UPDATE_PUBKEY> -m checksums.txt -x checksums.txt.minisig
shasum -a 256 -c checksums.txt

minisign -V -P <MASIR_UPDATE_PUBKEY> -m checksums-desktop.txt -x checksums-desktop.txt.minisig
shasum -a 256 -c checksums-desktop.txt
```

## Changing this

- A new artifact: add it to the release, to a signed checksum list, and to the name table
  above; give it a role (`portable`, `update`, …) rather than a bare name.
- A new behaviour the GUI asks for: a new field, plus the behaviour without it. Test the
  old-daemon path with the fakes in `apps/masir-gui/updates_test.go`.
- A new signing key: `publicKeys` in the daemon accepts a comma-separated list, so add the
  new key beside the old one for a release before removing the old one.

## Preserving manually replaced geo data

`installed-geo.json` records SHA-256 hashes and sizes of the last complete pair Masir
installed. Service installs, verified geo refreshes and CLI release archives establish
this baseline. App/service updates compare the active pair with that prior baseline,
not with incoming release hashes. If either file differs, both files are preserved.
Existing files without provenance are conservatively preserved; missing or invalid
custom data causes validation to fail rather than being silently repaired.

The updater snapshots preserved data into private staging and preflights the new
executable against that snapshot. It rechecks that the active pair did not change
during validation before replacing the executable. Current files stay untouched;
rollback backups include the preserved pair and its prior provenance. Metadata advances
only when Masir actually installs a managed pair. Background geo refreshes skip custom
or untracked data. An explicit geo-refresh command remains a deliberate replacement
and establishes a fresh managed baseline after success.

Bundled fallback caches likewise retain manual changes on restart and across app
updates. Legacy caches are detected conservatively if no active-cache pointer exists;
ambiguous modified caches fail rather than guessing. No custom-folder setting or
protocol migration is introduced.

This policy requires the updater executing the installation to contain this change.
Already-shipped older updaters cannot retroactively apply it on their first upgrade;
keep an independent backup of manual geo replacements for that transition. Their
existing `.previous` geo backups may also allow recovery, but are not a substitute for
an independent backup.

### Update writer coordination

Daemon/CLI jobs, geo refreshes, streamed desktop imports and the offline installer
share the service's process lock. The daemon also retains its local mutex. Both
locks cover the whole operation and are released on failure; a conflicting writer
is refused before it can replace files. The GUI does not replace an active job's
phase when a pending desktop feed answers.

The offline compatibility installer checks both job types before stopping a
pre-lock service. An active or paused job prevents installation; finish or cancel
that job and retry. An unrecognized or failed job-state query fails closed.
Already-shipped services cannot acquire the new lock: their check and supervisor
stop cannot be made atomic through the old RPC protocol. A new external update
started in that interval remains a first-transition limitation. After this upgrade,
all service writers participate in the shared lock. A fully atomic first transition
requires an intermediate daemon with coordination support; it cannot be guaranteed
by changing only the incoming GUI/helper.

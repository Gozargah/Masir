# Working in this repository

Masir is a Go workspace (`go.work`, Go 1.27.5). The desktop app is native MyGo, not a web
page. macOS arm64 is the primary development machine; Windows and Linux have their own
window implementation.

## Map

- `apps/masir` — the command-line app; `masir daemon run` is the daemon.
- `apps/masir-gui` — the tray app and its MyGo UI. This is where most UI work happens.
- `libs/masir-daemon` — daemon, routing, subscriptions, updates.
- `libs/masir-core` — client and shared core.
- `libs/masir-proto` — protobuf definitions; `make proto` regenerates.
- `patches/` — MyGo patches the GUI build applies.
- `scripts/build-gui.sh` — the desktop build for every OS and architecture.

## Fast loop

Use the smallest loop that proves the change; save the full matrix for before a commit or
a release.

```sh
cd apps/masir-gui && go test ./...                 # the module, cached
cd apps/masir-gui && go test -run TestName -v ./... # one test
make gui-local                                     # one app for this machine
make screenshots                                   # PNGs of each page in dist/snapshots
make test                                          # vet + tests for every module
make test-race                                     # the same with -race
make lima-test                                     # Linux service checks in Lima VMs
make lima-cli-test                                 # the CLI in a real terminal, in a Lima VM
```

- `make gui-local` builds only `go env GOOS`/`GOARCH`. Use it constantly.
- `make lima-test` boots Ubuntu, Arch, Fedora (SELinux) and Alpine (OpenRC) guests with Lima
  (`scripts/lima-test.sh`, `docs/lima.md`). It needs `limactl` and, for the Arch guest on
  Apple Silicon, QEMU; it is not part of `make test`. What to run it for, by its scripts in
  `scripts/lima`:
  - `guest-test.sh`, or `openrc-test.sh` on Alpine: the Linux services, the daemon's
    privileges, TUN, routes, DNS, updates, SELinux.
  - `root-test.sh`: `rootRefusal`, `servedUser`, or whom a daemon serves.
  - `setup-test.sh`: `masir export` and `apply` against the service.
  - `leftover-test.sh`: `libs/masir-core/leftover`, `service.Ended`, or what stays after a crash.
  - `trial-test.sh`: `masir connect`, `daemonStarter`, `remote.go` or the trial, over a real
    SSH connection.
  - `doas-test.sh`, on Ubuntu and Alpine: `elevator.go`, `asRootDo`, `elevatedFrom`, or what
    masir says about root.
  - `container-test.sh`, with `--containers`: masir in Docker.
- FreeBSD (`apps/masir`, `libs/masir-core`, `libs/masir-daemon`; no desktop app) has no `make`
  target: vet with `GOOS=freebsd go vet ./...` in those modules, and try service, tunnel and DNS
  changes in a VM (`docs/freebsd.md`, `scripts/freebsd-guest-test.sh`).
- Tests with a build tag for Linux or FreeBSD don't run on a Mac, and vet doesn't run them
  either: cross-compile the package's tests (`GOOS=linux go test -c`) and run them in a guest.
- **A script for a guest refuses any other machine first**, before it changes anything, and the
  host copies the file there and runs that: guest code passed through a shell on the host runs
  on the host after one wrong quote. `scripts/test-guest-guards.sh`, part of `make test`,
  checks the first line of each. Nothing in it waits without a limit: `typed.py` is the one
  helper that types in a terminal, and a command that outlives its limit is a failure with its
  last screen, never a retry.
- `make lima-cli-test` types commands in a real terminal in an Ubuntu guest and checks the
  screen (`docs/cli-e2e.md`). Run the groups a change touches (`LIMA_FLAGS="--only service"`)
  when it changes prompts, menus, spinners, sudo steps or CLI wording.
- `make gui` builds all six targets and is slow; use it when touching build scripts,
  patches, platform code, or before a release.
- `make screenshots` is one headless test on this machine. `make snapshot` (singular) is
  the GoReleaser all-platform archive build and is slow; do not reach for it to check UI
  layout.
- `make gui-dev` runs from source with the same patches as `make gui`/`gui-local`
  (`scripts/dev-gui.sh`), so the hot-reload loop sees patched behavior. The headless
  tests and `go vet` still use stock MyGo: keep anything patched-only behind the
  `mygo_patched` tag.
- Cross-compile cheaply inside the module:
  `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...`.
- Changing a dependency: `make notices` refreshes `apps/masir/THIRD_PARTY_NOTICES.txt`, which
  every package ships; CI fails when it is stale.
- Changing protobufs: `make proto`, then `make proto-lint` before committing.

## Looking at the UI without clicking

```sh
make screenshots
# or
cd apps/masir-gui
MASIR_SNAPSHOTS=/tmp/masir-snaps go test -count=1 -run TestSnapshots -v
```

This runs the headless UI test on the host only; there is no cross-platform build. Do not
confuse it with `make snapshot`, which runs GoReleaser for every release target.

For the first-run walkthrough against an empty daemon, `make preview-onboarding` opens the
real panel with no service and no subscriptions; its Install button is simulated. It uses
the test fakes and its own app name, so it never changes the installed app.

`TestSnapshots` only writes images; it asserts nothing. Read the PNGs to check spacing,
centering, opacity, and theme colors. Snapshot images are also the fastest way to review a
layout change without launching the app.

For real frames and animations:

```sh
MYGO_FRAME_STATS=1   # log frames over 8 ms
MYGO_FRAME_STATS=all # log every frame
MASIR_DEMO=rules     # open the rules panel after launch
MASIR_DEMO=settings  # open settings
MASIR_DEMO=cycle     # alternate main and settings
```

Launch a built app with `MASIR_APP_NAME=MasirSmoke` so its single-instance lock, tray, and
cache do not collide with a running Masir. On macOS the executable is
`apps/masir-gui/dist/darwin-arm64/Masir.app/Contents/MacOS/Masir`. Run it for a few seconds,
capture stderr, and stop it. Demos only open pages; do not toggle daemon settings or change
subscriptions while smoke-testing unless that is the change under test.

## GUI invariants and sharp edges

- **Never do heavy work in a frame.** Parse rule JSON once (`ruleMeta`), cache searchable
  text, prefetch app icons one at a time, and keep RPC/CLI/OS checks asynchronous on
  `a.async` + `a.post`. Lists must virtualize with `ui.List`; do not build thousands of
  rows to show twenty.
- **The app bundle has one writer.** Updates of `Masir.app` belong to the MyGo updater.
  The daemon and CLI refuse a target inside `*.app` (`insideAppBundle`); a CLI inside the
  bundle tells the person to update the app. The root service's own copy is updated by the
  daemon from verified release data. Desktop imports must independently verify the
  signed component descriptor and all received bytes in private staging before execution.
- **A packaged Linux app is updated by its package manager, through the bundled CLI.**
  `/opt/masir-desktop` has one writer, apt or dnf: `/opt/masir-desktop/bin/masir` counts as
  the app's own copy, as `*.app` does. The app downloads as the person, then `pkexec` runs
  only the root-owned bundled CLI (`platformHelperTrusted`); its `desktop install-package`
  copies the files into root-only staging and verifies, parses and installs that copy,
  never the person's file. One password covers the package, the service import and the
  unit. Never start the proxy for the download. See `docs/updates.md`.
- **An idle daemon reports off but saves nothing.** `--idle` keeps Xray down for the
  process; it must not write `Power=false`. The app starts the daemon in normal mode so a
  restart doesn't silently turn masir (or the tunnel) off.
- **A tunnel on trial is not saved until it is confirmed.** `StartTunTrial` (what `masir
  connect` uses in a remote session) turns the tunnel on, and the daemon turns it off again
  unless `EndTunTrial` keeps it in time: a client whose session the tunnel cut off can't undo
  anything. Meanwhile `s.state` is what runs, and every save goes through `trial.saved`, so a
  restart, a crash or `BeginShutdown` goes back by itself. An explicit `SetPower` or
  `SetTunEnabled` ends the trial and is saved. When a trial ends the tunnel must be down
  whatever else fails, and saved as off (`goBackTo`): the next start has nobody to ask. The CLI
  asks for a code from the screen, not a keypress: when only replies are cut, keys pressed at
  a frozen terminal still arrive. With nobody to ask, `sshReplies` judges the session itself,
  or else `wayBack`: the way its replies take, which on Linux and FreeBSD isn't the way of a
  new connection to the client. Whether a session is remote can't be read from the
  environment alone: sudo, doas and `su -` clear it, so `sshAbove`, the one place that decides it, asks
  the processes above. Keep both RPCs separate from `SetPower`: an older daemon must refuse a
  trial, not ignore a field and keep the tunnel.
- **A person's command is on trial, a boot is not.** `masir daemon start`, `restart` and
  `enable` go through `daemonStarter`, which keeps a start request
  (`libs/masir-core/startrequest`) locked while it runs; `Boot` begins the trial only while
  that lock is held. Never decide by the file, its age or an argument in a service
  definition: those outlive the command, and a boot would then lose its tunnel. It works the
  same under every service manager, so keep it out of their code. The request goes to the
  directory of whom the daemon serves (`servedDir`), so `definedUser` must be able to read the
  uid from every kind of service definition. What a command refuses, it refuses before it
  announces a trial.
- **Quitting disconnects; hiding does not.** The tray's Quit, Cmd+Q and Settings' Quit
  Masir send `SetPower(false)` as `masir disconnect` does (Always-on Proxy keeps its port
  up). Closing the window into the tray only hides it, and an update's relaunch keeps
  masir on (`upd.relaunching`).
- **Never start a daemon during an update or restart, and never beside a service.** The
  watch waits while `upd.busyUpdate()`/`restarting`, and when a service is installed it
  asks the service manager instead of spawning an unsupervised daemon.
- **A handover waits for the ports, not for the job.** `launchctl bootout` and systemd's
  stop answer once the job is gone, while the daemon they stopped still holds the proxy
  port and the TUN; the app starts the bundle daemon the moment a removal returns. So
  `masir daemon disable` stops the daemon over the socket *before* unloading it and then
  waits for the ports, the app waits again (an older CLI may not), and a daemon at boot
  treats a busy port as the daemon it replaced only while `heldPorts` says it holds the
  proxy — set at boot, cleared when boot's own apply finishes, in `BeginShutdown`, and
  after the one wait, so a port conflict from a later settings change is still reported at
  once. A pending apply must not restart Xray after `BeginShutdown` closed it (`shuttingDown`),
  or it would bind the proxy port the shutdown had just released.
  `libs/masir-daemon/ports` is the one place that knows which ports Xray binds. The
  removal must name the uid the service serves (`servedUser`: `--user`, else the uid in the
  installed definition, else the account behind sudo or doas, else root when root is the person): sudo
  sets the real uid to 0, so `os.Getuid()` names root, and the stop and the port wait would
  look at a daemon that isn't there. `sync-unit` keeps the definition's uid whoever runs it.
- **A network change makes shared connections untrustworthy.** After sleep or a move to
  another network, the DoH connection and an outbound's shared ones die silently, and Xray
  takes a minute to notice. `internal/xray/reconnect.go` renews them on a lost address,
  after sleep, and when DNS goes silent. It must drain old outbounds, not close them, and
  never answer a lookup outside the DoH path. See `docs/macos-tun-dns.md`.
- **An update's restart holds traffic, and lets go.** `masir daemon hold` opens a second TUN
  before the old daemon's goes away, so nothing leaves around the tunnel until the new one
  runs. Work that restarts the service for an update goes through `holdTrafficFn`
  (`whileHeld`, `applyHeld`, `heldRestart`). It must never cost somebody their network: it
  ends after `hold.Limit` whatever the new version does, a tunnel on trial isn't held, a
  failed hold never stops an update, and it is its own process with nothing left behind when
  it dies. Don't replace it with firewall rules, which outlive a crash. While it runs the stopping daemon leaves the
  system's DNS for the next one (`CloseHeld`, `EnableSystemDNS(adopt)`). See
  `docs/updates.md`.
- **On Unix the CLI is a client of the person's own daemon, and `sudo masir` or `doas masir` is
  not the person.** Sockets and config are keyed by uid. Three cases:
  - *A regular account's command through sudo or doas* (euid 0, `elevatedFrom` is regular) is
    refused (`rootRefusal`), except the daemon, its update helpers and service management
    (`mayRunAsRoot`): the client would be root, with root's socket and settings, while the
    person's daemon serves that account. Don't add a command to `mayRunAsRoot` to make one
    case work: either it is an elevated helper, or it should run as the person.
  - *Root that is the person* (euid 0, no account behind it: a server's root login) is an
    ordinary client (`rootIsPerson`, `paths.RootIsPerson`). Its daemon serves uid 0 on
    `/var/run/masir/0.sock`, its config directory comes from the passwd entry and not
    `$HOME`, and it never calls `sudo` or `doas`, which such a server may not have.
  - *An account that masir on this machine doesn't serve* is refused by name
    (`otherUserRefusal`): the service's definition, or a root daemon that answers, belongs to
    somebody else. A `sudo su -` or `doas su -` shell keeps no trace of its account and counts as root, so
    this is what stops it from starting a second root daemon beside a desktop's service.
    `enableRefusal` keeps an install from taking the service over between root and a user.

  A root daemon still needs to be told whom it serves: `daemon run` with neither `--user`
  nor an account behind it fails rather than serve root. Windows is exempt from all of it: UAC keeps
  the same account and there is one pipe.
- **doas is not sudo with another name.** masir uses sudo where it is installed and doas
  otherwise (`elevator`; a `sudo` that is a script loses to doas). With both, it also uses doas
  when sudo refuses the account or the command, and only then: a wrong password or a missing
  terminal is no refusal. `sudoRefuses` asks without a password (`sudo -n -v`, `sudo -n -l -- …`),
  `sudoRefused` reads what sudo said when that couldn't tell, and `sudoAnswer` keeps the choice
  until masir ends. Pass the command to `elevationAsk` before it runs, so the right tool is
  named; don't ask sudo for help texts, as it reports unknown accounts to the administrator. `DOAS_USER` is a name, may
  name nobody here, and an old doas may not set it: `elevatedFrom` then asks the process above,
  and what stays unknown is refused, never taken for root's own session. doas has no `-b`, `-S`
  or `-v`, so the session daemon detaches itself, nothing is asked ahead of time, and without
  a terminal it gets `-n`. Where it asks through PAM, as on FreeBSD, the command's stdout is
  its stderr: never count on stdout reaching what masir gave doas (`daemon run --detach LOG`).
  `persist` belongs to the process that ran doas, so each masir command can ask: keep an
  operation to one elevated call (`daemon sync-self --service-user`). It clears the environment
  and keeps the person's `PATH`, as a sudo without a `secure_path` does (Alpine, macOS): pass
  everything as arguments, and leave `keepTrustedPath` first in `main`. Its own words on stderr, after its prompt if that is there too, are the only
  way to tell its refusal from the command's failure (`toolWords`). sudo without a terminal gets
  the same treatment as doas (`sudoAsksInVain`): masir says what to do and hides sudo's lines, but
  only for wordings it knows, and it is no reason to use doas. sudo may lecture an account first,
  in any words, so without a terminal nothing on stderr is passed on before the command ended.
- **One list of exit codes.** `exit_code.go` has them all and README's table says what they
  mean: a number means the same whichever command returns it. Add new ones to both.
- **A failed start says where it looked.** `client.Start` reports the daemon's exit, the
  socket a daemon actually answers on, and the tail of the daemon's log; the daemon
  logs a timestamped `starting:` line before it resolves its user. Keep both: ten
  seconds of silence that blames an untouched log made a working daemon look broken.
- **The Linux service goes through `service.Manager`.** systemd and OpenRC implement it
  (`libs/masir-core/service`), and `Current()` picks the one that runs; nothing else names an
  init system's commands. The OpenRC script keeps the unit's five capabilities. In a container without an
  init system (`service.Contained`) the CLI never updates masir, and never replaces or takes
  over from a daemon that is what the container runs (`FirstProcess`). Everything here holds
  for a service that serves root too, the usual case on Alpine and in a container. See `docs/containers.md`.
- **Two supervisors restart a clean exit too**, where systemd and launchd leave it alone:
  OpenRC's `supervise-daemon` and FreeBSD's `daemon -r`. An exit that was asked for has to tell
  them, or the daemon comes back: `service.StopSelf` before the exit on OpenRC,
  `service.EndSupervision` after it on FreeBSD. A new way to stop the daemon needs both. Don't
  have it run the service manager's stop instead, which races a restart and can leave a
  supervisor that nothing can stop.
- **The Linux unit is sandboxed.** `ProtectSystem=full` makes `/usr` read-only, so the unit
  lists the service's install directory in `ReadWritePaths`: an update replaces the service
  binary and the geo data there. `CapabilityBoundingSet` is exactly `CAP_CHOWN
  CAP_DAC_OVERRIDE CAP_NET_ADMIN CAP_NET_BIND_SERVICE CAP_SYS_PTRACE` — verified on a
  systemd service (no NET_ADMIN and Xray can't create the tunnel; no CHOWN/DAC_OVERRIDE and
  a fresh `~/.config/masir` can't be created; no NET_BIND_SERVICE and the local DNS
  resolver can't bind port 53, so the tunnel doesn't start; no SYS_PTRACE and Xray can't
  see which program owns a connection, so app rules never match). Root in the unit has only
  these: code that needs another privilege works from a shell with sudo and fails in the
  service. Do not grow it without a boot test; the daemon refuses a takeover from an
  unsupervised daemon (`service.Supervised`), because a clean exit is not restarted. An
  update reconciles the definition: `masir daemon sync-unit` rewrites it from the service's
  own binary and restarts the service only when the file changed (the CLI and the app call
  it after a daemon update). A change to the unit must keep that path working, or existing
  installs never see it.
- **What others open to this machine stays outside the tunnel**, or its SSH server is lost to
  everybody the moment it connects. macOS and Windows get by with Xray's routes; the other two
  need code of ours, and never rules in the administrator's firewall.
  - *Linux:* the daemon owns the tunnel's routes, not Xray. Default routes live in table 7353,
    behind policy rules right before main's (`internal/linuxroutes`,
    `docs/linux-tun-routing.md`); never put one in the main table, where it takes the replies
    of SSH and published ports with it. `inet masir_tun` marks replies with one bit
    (`0x2000`), and a marked packet must meet none of Masir's rules. Add the marks before the
    routes and remove them after: Xray resets a connection it doesn't know. That is also why
    a running `nft -i` owns the table: a firewall reload can't remove it. The mark `0x353`
    stays exact, because `masir_dns` compares all of it, and it is what keeps latency
    measurements out of the tunnel. Both tables fall back to `ip` and `ip6` on a kernel without
    `inet` (`firewallForms`, `markForms`): a form covers every family the system has or isn't
    used, and what looks for or removes a table asks for all three families. A machine can have
    IPv6 off, and then refuses every IPv6 address and route: ask `compose.NoIPv6` before adding
    one. `make lima-test` holds an SSH session across every change.
  - *FreeBSD:* the TUN's reader recognizes replies and sends them out through FIB 1
    (`EscapeFIB`, `patches/xray-tun-freebsd-replies.patch`). The tunnel's own sockets use that
    table as well, and so must any socket the daemon opens outside Xray while the tunnel runs, as
    the latency probes do. See `docs/freebsd.md`.
- **A process that outlives an update asks `paths.Executable`**, not `os.Executable`: FreeBSD
  can't answer that once the file was replaced.
- **What a killed daemon left is removed only when nobody uses it.** After a `kill -9`,
  Linux's `masir_dns` table, or FreeBSD's entry in resolvconf, keeps lookups from leaking, and
  breaks them until a privileged daemon starts. `masir disconnect` removes it, through
  `masir daemon cleanup`, and `masir connect` says so before a tunnel comes up over it. A new
  state that outlives the daemon belongs in `libs/masir-core/leftover`, a new process that uses
  the tunnel's state in its `InUse`, and a new service manager needs an `Ended` that says no
  while it is about to start the daemon again. See `docs/linux-tun-dns.md`.
- **Signature checks fail closed.** A build without an update key refuses every release;
  `MASIR_UPDATE_ALLOW_UNSIGNED=1` is a development-only escape hatch. Updates need HTTPS
  (loopback excepted).
- **The macOS service carries its own name and icon.** It is installed as
  `/Library/PrivilegedHelperTools/masir/Masir` (Login Items uses the executable name).
  `AppIcon.rsrc`/`FinderInfo.bin` become its resource fork and FinderInfo for the Masir
  icon. Updates re-apply them after replacing the binary; never `xattr -c` the service
  binary. Legacy `/usr/local/lib/masir` services migrate through the signed offline
  helper: authenticate the legacy executable and preserve custom geo data; keep
  Homebrew parent ownership unchanged. Native tests must cover a user-owned
  `/usr/local/lib`, rather than changing it to root ownership.
  Do not remove a lowercase `masir` after copying `Masir`: the default APFS is
  case-insensitive and they are the same file.
- **The panel sizes itself from what it drew.** The main page's height depends on what it
  shows, which changes while the panel is closed or on another page, so `heightForOpen`
  uses the closed height remembered for the page's look now (`mainLook`: servers or a
  notice, an error, warnings, the update control), and an estimate in `theme.go` for a look
  never drawn. App data keeps only the plain page's. `start()` resets to the main page
  *before* it asks for the height. `settleHeight` resizes at rest when data (a status, a
  banner, the update control) changes the drawn height. A measurement is recorded when a
  size changes, so what is kept beside it (`measuredOpen`, `measuredStar`) can be stale
  when the state changed and the size didn't: `confirmRest` takes the heights of a frame
  laid out at rest as the truth, one frame later, and the frame loop runs that one frame
  more. Don't decide a height from those marks alone, and add what changes the closed
  page's height to `mainLook`. `panel_reopen_test.go` closes and opens the panel as both
  shells do and compares the window with the layout. Do not call `ui.NewTester` in
  production to measure: it shapes text for another engine.
- **A list is open only in its card.** The servers and the rules unfold in one card, which the
  main page has only while it has servers to show (`serversState`); a notice takes its place
  when the last subscription goes, the first list can't be loaded, or a daemon answers with
  none. `keepOpenListInItsCard` runs after every change (`refreshUI`) and before a frame aims
  the springs: without the card `a.open` is none and the lists' springs are at rest, or the
  window grows for rows nobody sees. A list that was open is closed for good, with its
  search and the choices under the rules; one asked for while there is no card (`a.open` set
  on the way back from adding a first subscription) waits in `openAsked` and opens with the
  card. Set `a.open` and let that function decide; don't read it to size anything before a
  `refreshUI`. `open_list_test.go` takes the card away in each of those ways.
- **A toast is the last resort.** The panel is small, so a result that already shows (a row,
  a badge, a spinner that stops, the footer) gets no toast, and a refused field says why
  under itself. What is left: a confirmation nothing else gives (a pill, 2 s, or
  1.2 s with `notifyBriefly`) and a problem (4 s or 6 s). Toasts stay above the page's footer (`toastInset`). `a.notices` outlives the
  window, so `shell.stop` drops what was seen; a problem raised while the panel is closed
  waits for the next open. A change of page takes its toasts down (`leaveNotices`): raise one
  for the page that opens after `goBack` or `openPage`, not before.
- **Inputs belong inside their box.** Build a container, then create its input inside
  `box.Children(func() { ... })`. An input created just before `box.Children` is a sibling
  of the box, so its text is positioned somewhere else. This has bitten the port field and
  the add-subscription form.
- **Pinned list headers need an opaque background.** `p.subdued` is translucent; rows
  scrolling under a header use `p.listHeader`. The same applies to server group headers.
- **Warm a page in its own engine.** Do not call `ui.NewTester` in production to prewarm:
  it shapes text for another engine. A new page is built once in an unseen frame
  (`warmPage`), before the slide starts. Tests with `motion.instant = true` skip that hold
  frame.
- **Animate from the frame clock.** Springs step in `aimMotion` from `c.Now()`; use
  `c.AnimationFrame`, not timers. Height resizes are coalesced by the shell; do not resize
  from inside a frame.
- **Height follows the springs on every platform.** macOS needs
  `patches/mygo-darwin-popover-resize.patch` to stop AppKit animating its own resize. The
  Windows resize fixes are upstream since MyGo 0.7.3/0.7.4 (`#855`, `#893`, `#895`), so Windows
  carries no patch: a window's swap chain no longer stretches a stale frame, and the
  window's background shows where it grows or shrinks. If MyGo is updated, verify the macOS
  patch still applies and run `make gui-local`.
- **The panel places its own page transition.** `patches/mygo-router-page-transition.patch`
  adds `Router.PageTransition`; only builds with the `mygo_patched` tag (set by
  `scripts/build-gui.sh` and `scripts/dev-gui.sh`) compile
  `apps/masir-gui/router_transition_patched.go`, so the normal test loop uses the stock
  router and `router_transition_stock.go`. Edit the transition in `app.pageTransition`.
- **Rows are reordered by dragging, up and down alone.** Give `listState` a `Reorder` and a
  `Lifted` look (`reorder.go`, `list_state.go`); no menu or button moves a row, the command
  line has those. `patches/mygo-list-reorder-room.patch` keeps the row dragged in its
  column and inside its list, and has the other rows slide out of its way, so the gap is
  where a drop puts it. The slide only paints: a row keeps its place in the layout and shows
  beside it, as a `Draggable` does. The patch changes nothing in MyGo's API, so there is no
  `mygo_patched` code for it, and the stock MyGo of the headless tests draws a line and lets
  the row follow the pointer sideways: its own tests are in the patch
  (`ui/masir_reorder_lock_test.go`, run with `GOWORK=off go test ./ui` in a patched copy of
  MyGo), and by hand a drag in a `make gui-dev` window shows it. A row's child must not take
  `OnPointer`, which stops a drag that starts there; its context menu goes in
  `listState.Menu`. A list under a search offers no drag: what is between two rows isn't shown.
  A list with other rows in it, as headers, sets
  `listState.Group`, so a row is dropped only in its own group;
  `patches/mygo-list-reorder-within.patch` (`ListElement.ReorderWithin`, called from
  `list_group_patched.go`) also has only that group make room, which stock MyGo doesn't.
- **"Everything else" is the last rule, and no rule.** It shows the daemon's fallback under the
  rules (`everything_else.go`), outside the list, so it can't be dragged or removed and stays in
  view. The rules list is shorter by its height (`maxRuleListHeight`), so the panel is as tall
  with either list open. The header mentions it only when it goes direct;
  otherwise it shows what the rules are about (`rule_icons.go`).
- **A provider's list keeps the provider's order.** The order a person gives the servers of
  a subscription is saved beside it (`order.json`) and laid over what the daemon lists
  (`subs/order.go`). Finding a pinned server by name and matching namesakes at a refresh go
  by the provider's list, so a move of a row can't change what runs. Don't look servers up
  in the arranged list. My Servers has no provider: its own list is reordered.
- **Flags are 1:1** in tiles (`Fit(ui.Cover)`, rounded corners). Use `iconTile` for flags
  and app icons so both stay centered; `TestIconTileCentersWhatItHolds` guards it.
- **Service first.** When a service is installed, use its binary and geo data; the
  bundled daemon is the no-service fallback. Matching desktop updates prepare the app,
  import independently verified daemon/geo components into private service staging,
  commit the app, then verify the service restart and relaunch. Older daemons use the
  separate CLI archive path. Never start a second bundled root daemon. Release GUI
  builds set `MASIR_SIGN_COMPONENTS=1`; ordinary source builds need no minisign secret.
- **The CLI installs itself on first launch.** macOS and Linux get a `~/.local/bin/masir`
  link; if the login shell does not already read that directory, the app appends a marked
  block (`# >>> masir command line >>>`) to `.zshrc`, the bash login file, or a fish
  `conf.d` file. Windows puts the app's `bin` directory on the user PATH. It is all
  user-level, with no admin prompt. An existing `masir` is left alone, a broken link to a
  moved Masir.app is repaired, and "Remove" records `cli-install=off` in app data so the
  next launch does not reinstall it. `MASIR_CLI_INSTALL=1` forces the install from a
  development build; `MASIR_NO_CLI_INSTALL=1` disables it.
- **What a person sets up belongs in `masir export`.** A new setting needs a line in
  `setupfile.SettingsOf` and in the `settings` table of `internal/setup`; anything else needs
  a field in `setupfile.File`, a step in `internal/setup`, and a line in `docs/setup-file.md`.
  A change that older files can't mean needs a new format version.
- **A setup is applied whole or not at all.** `ApplySetup` plans on a `subs.Draft` and a copy
  of the state, downloads before the change, applies Xray once through `changeWith`, and saves
  every file with `userfs.WriteTogether`; `Boot` undoes one that was cut short. Don't apply a
  part of a setup through another request, and don't let the CLI fall back to single requests
  when the daemon is older. During a tunnel's trial it is refused (`setupMustWaitLocked`), before
  a download and again under the lock. Every save of the state goes through `saveDiff` or a hook
  that gets `trial.saved`; `saveDiff` finishes an undo first, or the next start would put older
  files over what it saved, a tunnel among them.
- **Geo files are verified, not just downloaded.** `scripts/fetch-geo.sh` checks an
  existing `build/geo` file against the source sum and downloads to a temporary file; a
  killed download must never leave a truncated `.dat` that later builds reuse. Use
  `MASIR_GEO_SKIP=1` only for an offline build with known-good files.
- **Updates are checked with the person's attention, not on a timer.** Opening the panel
  (macOS) or focusing the window asks the daemon for a release at most every 10 minutes;
  the daemon answers from its daily cache when it can, and a check that finds nothing new
  is a conditional request (a 304), not a download. An ignored prompt survives checks and
  clears only when a newer release is published or the daemon restarts. Do not add a
  polling timer.
- **CLI updates include geo data.** Publish one full `masir-cli-…` archive per target,
  with the executable and both geo files. Verify the archive, preflight with staged data,
  and preserve the previous geo pair for rollback. Older binary-only updaters fall back
  to the full archive but install only its executable on the first transition. Desktop
  updates still prefer a matching delta and fall back to their full archive. See
  `docs/updates.md`.
- **Desktop updates are signed.** The public key is in `apps/masir-gui/mygo.json`; the
  matching private key is `MYGO_UPDATER_PRIVATE_KEY`, kept in `.env` or the GitHub secret.
  Generate it with `cd apps/masir-gui && go tool mygo keygen`; never commit the private
  key, keep a copy offline, and keep `.env` at mode 600: a machine that can read the key
  can sign an update for every user. The same holds for `MINISIGN_SECRET_KEY`, which
  signs the command-line and desktop checksums. `make gui`/`gui-local` produce
  `update-*.json` and the signed `masir-desktop-<os>-<version>-<arch>.tar.gz`; the release
  workflow needs both.
- **Strict list keys.** MyGo panics in tests when two rows under one parent share a key.
  When adding fixtures to the existing `c1`/`c2` configs, use distinct IDs such as `x%d`.

## Tests

- CI runs `go vet ./...` and `go test ./...` per module; the race detector runs everywhere
  except Windows. `make test` and `make test-race` mirror that locally.
- The GUI race suite takes about 15 seconds. Run it before committing GUI changes.
- The first headless frame includes engine and font initialization; do not benchmark from
  frame 1. Compare later frames, or run a second measurement after warmup.
- Use `newTestApp`, `tester`, `ukServers`, `manyRules`, and `manyConfigs`. `tester` is the
  headless `ui.NewTester`; `a.motion.instant = true` skips animation and is the default in
  those helpers.
- To test animation or height, set `a.motion.instant = false`, `tt.Frame()` to start, then
  `tt.Advance(...)`. Account for the unseen page-building frame before a page slide.
- Snapshots do not assert. If a visual rule matters, add a layout test (as with tiles) or
  state the snapshot expectation in the commit; do not rely on a golden pixel test.

## Commits

Before committing:

```sh
cd apps/masir-gui && gofmt -w . && go vet ./... && go test ./...
make test-race          # or at least the GUI module with -race
make gui-local          # when patches, platform code, or packaging changed
```

Keep `dist/`, `.mygo-patched`, generated binaries, and `.env` out of commits. Use an
imperative subject; explain the user-visible reason and any platform/patch consequence in
the body. Mention when `make gui` (all six targets) was checked for cross-platform changes.

# Xray and MyGo upgrade — 2026-11-29

## Versions and order

Upgrade and validate Xray first, then MyGo. Preserve unrelated working-tree changes.

- Xray: `676eaf66f8f0` → `ded8443fee25bcaf5ae30f49d661199aef625cb8`, pinned as `v1.260327.1-0.20261127182534-ded8443fee25` in the daemon and CLI modules. `go list -m @latest` selects the older March tag, so use the latest `main` commit rather than downgrade the existing November source pin. [Upstream changes](https://github.com/XTLS/Xray-core/compare/676eaf66f8f0...ded8443fee25).
- MyGo: v0.8.3 → [v0.10.0](https://github.com/egoist/mygo/releases/tag/v0.10.0), the latest published release at the time of checking. [Upstream changes](https://github.com/egoist/mygo/compare/v0.8.3...v0.10.0).

Only transitive changes required by the new dependency graph accompany these pins.

## Patch audit against unmodified new sources

All seven patches remain necessary; no patch was removed simply because it applied cleanly.

| Patch | Evidence and decision |
| --- | --- |
| Xray XICMP outbound interface | `transport/internet/finalmask/xicmp/client.go` still lacks the outbound socket controllers and peer socket lifecycle. `proxy/tun` lacks `InterfaceUpdater.BindSocket` and family/scoped route binding. Keep the patch; rebase its `config.go` hunks around upstream's new `ParseGUID` import/function. Behavior and regression tests remain unchanged. |
| Xray balancer observation races | `app/observatory/observer.go` still returns its mutable status directly, sorts the shared selector slice, and uses uncancellable sleeps. `app/proxyman/outbound/outbound.go` still reads the replaceable selector cache outside the manager's lock. Keep unchanged. |
| Xray profile traffic | Upstream dispatcher still has no Masir profile-boundary counters or active-flow tracking. Keep unchanged; upstream's new native-reader accounting does not provide these counters. |
| MyGo Darwin popover resize | `internal/darwin/popover.go` still lets AppKit animate `setContentSize:`. `surface.go` still defers transaction resize frames without the popover exception. Upstream's popover reuse and frame-pacing work do not replace these behaviors. Keep unchanged, including its frame regression test. |
| MyGo router page transition | `ui/router.go` has no `PageTransition` callback. New mobile stack/swipe branches do not supply Masir's desktop page placement and height coordination. Rebase the field around `SystemStack`, and the custom branch after the no-leaving-page branches and before `TransitionMatch`. |
| MyGo prepared update | `updater.go` still lacks a hook after verified full/delta reconstruction and before replacement/staging. Keep the implementation; rebase the existing test around the expanded upstream test file. New retries/relaunch behavior is preserved. |
| MyGo prepared build resources | `cmd/mygo/build.go` and `bundle.go` still lack the resource finalizer. Keep it after nested code signing and before bundle sealing; on Windows/Linux it remains before installed-file enumeration and packaging. Rebase around the new native-entitlements/signing implementation. |

## Xray compatibility changes

Upstream removed the `vnext`/`servers` outbound JSON forms for VLESS, VMess, Trojan, Shadowsocks, SOCKS and HTTP. Existing saved profiles, provider JSON, and libXray share-link conversion can still contain those forms. Masir now translates single endpoints/users into flat settings when composing configs and at the Xray build boundary, covering validation, startup, live handlers, observers and probes. Multiple endpoints/users remain errors; explicit flat addresses keep their prior precedence. Stored source JSON is retained.

Regression tests compare the built protobuf handlers from legacy and flat forms, including credentials, user levels, HTTP headers, anonymous SOCKS, startup/probe loading, and live-handler construction. Existing integration tests exercise share links, provider profiles, DNS, live routing, traffic counters, and TCP/UDP flow retention.

Upstream also implements the `blackhole` protocol as a freedom handler with a blocking firewall. The live replacement test now compares the built handler config rather than assuming its protobuf type contains the old protocol name.

## MyGo compatibility changes

MyGo now enforces one control per handle in a frame. Two editor routes can coexist during a transition, so rule-editor layout handles, scroll state and list state now belong to the route via `ui.Local`. Subscription-editor measurement handles are local too. The existing delete/cancel/reopen regression exposed this problem in patched builds.

The destination accordion now uses `ScrollIntoView` after layout. The previous manual scroll-to-end was clamped against the previous frame's scroll range and stopped too soon when reduced motion opened the accordion immediately. Tests still require the full destination body to be visible, opening to follow immediately, and later manual scrolling to remain free; they no longer require an exact offset into unused bottom padding.

The shared test-app helper disables install confirmation, just as it disables native dialogs and asynchronous work. Tests of confirmation explicitly enable it. This lets the same mocked-update suite run against stock and patched builds without waiting forever on a user confirmation that no running native app can provide.

MyGo's new default RPM generation is disabled with `linux.formats = ["deb", "pkgbuild"]`. Masir continues to produce its release RPM through `scripts/build-rpm.sh` and its own packaging definition.

## Validation

### After Xray, before changing MyGo

- `make test` and `make test-race`: passed across all five workspace modules, including the patched XICMP/TUN packages.
- CLI builds: passed for macOS, Linux and Windows, each amd64 and arm64, after the compatibility changes.
- `make lima-test`: passed on Ubuntu, Arch and Fedora. Checks covered service install/reconciliation, sandbox and capabilities, service takeover protection, TUN startup and status. Fedora logged no SELinux denial; the fcontext check skipped because `semanage` is absent. Optional geo-update tests were not requested.
- Patched XICMP/TUN tests with `XRAY_REQUIRE_ICMP=1`: passed without skips on the macOS host. This is socket/binding coverage, not a live macOS tunnel/probe session.
- Additional race runs: observatory, dispatcher, XICMP and TUN passed; the outbound package hit the upstream test-local race described below.

### After MyGo

- Stock workspace `make test` and `make test-race`: passed, with the upgraded Xray and MyGo sources. Private workspaces pinned stock/patched dependency copies so the packaging script's temporary `go.mod` replacement could not change which source a concurrent check tested.
- Full patched GUI suite (`-tags=mygo_patched`): passed, including update import/commit ordering and confirmation tests.
- Focused patched MyGo tests: router and Darwin popover resize passed; the prepared hook passed for full and delta payloads, including signature rejection and preserving the running app when the hook fails. Resource resolution, exclusions, nested signing, codesign arguments and production tags passed.
- `make gui-local MYGO_UPDATER_PRIVATE_KEY= MINISIGN_SECRET_KEY= MASIR_SIGN_COMPONENTS=0`: passed. New release signing was deliberately disabled; configured verification keys were preserved.
- 109 before/after headless snapshots: all dimensions unchanged, 103 pixel-identical. Six differed only in loading/refresh spinner pixels or timestamp digits. All contact sheets were inspected; no new spacing, centering, opacity, clipping or theme regression was found. Snapshots are diagnostic, not golden assertions.
- Native macOS arm64 smoke: `MASIR_APP_NAME=MasirSmoke MASIR_NO_CLI_INSTALL=1 MASIR_DEMO=cycle MYGO_FRAME_STATS=1`, eight seconds, main/settings cycling. The process stayed alive and exited cleanly (0). Only the cold first frame was logged over 8 ms. The quit-time daemon RPC timed out, so this run does not verify a live macOS proxy connection.

- Full patched GUI race suite and patched `go vet`: passed.
- `make gui MYGO_UPDATER_PRIVATE_KEY= MINISIGN_SECRET_KEY= MASIR_SIGN_COMPONENTS=0`: all six desktop targets passed (macOS/Linux/Windows × amd64/arm64), including Windows installers and Linux Debian/PKGBUILD packaging. Linux installed-file inventories include the bundled CLI/geo resource directory. Temporary module replacements/config backups were restored and removed.
- Added a regression test to the prepared-resource patch: remove the helper's signature, assert it has been signed when the finalizer runs, write a finalized descriptor, verify the completed app seal, then change the descriptor and require seal verification to fail. Passed with real macOS ad-hoc codesigning.
- Patched MyGo's complete root-package suite passes without `-race`; its root/UI race limitations are detailed below.

### Known upstream limitation

The standalone Xray outbound-package race run fails in `TestTagsCache`: unsynchronized reads/writes of test-local stop flags at `handler_test.go:114/171` and `:155/173`. The same race was reproduced on the unmodified new upstream module. It is separate from the selector-cache production locking supplied by Masir's patch. Do not claim that the entire upstream suite passes.


### Other upstream test limitations

MyGo's full root-package race run fails in `TestEvalLateReply`, where the global test backend is changed while a previous asynchronous evaluation is still reading it. Reproduced on unmodified v0.10.0. The full UI race suite also failed allocation assertions (`TestDiffFrameAllocs`, `TestPathContains`, `TestOutlineRowAllocs`) and exhausted its ten-minute package timeout. These broad upstream runs are not reported as passing.

Some MyGo CLI tests (`TestWindowsResources`, `TestBuildResources`, `TestUpdateEndToEnd`) spawn Go commands in temporary modules; the private workspace makes those child commands reject the temporary module. Focused tests without that workspace assumption passed, and the actual all-platform builds exercise packaging directly.

Native Windows/Linux desktop interaction, a real macOS TUN probe, and installation/relaunch of signed release full/delta archives are not validated by cross-builds or this brief UI smoke. Release artifacts require matching signing credentials; development builds do not establish release-signing success. Existing signed-component verification remains in place.

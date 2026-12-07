# MyGo 1 upgrade — 2026-12-07

Masir's desktop app builds on [MyGo](https://mygo.run). The GUI now pins
`v1.0.0-beta.4` (commit `12323e4`), which replaces the per-frame UI builder
with MyGo 1's retained views and signals. `v0.11.1` is what Go's `@latest`
selects, but beta.4 is the newest published build and the target of this
upgrade.

## What changed

- The view builds once; `ui.Dynamic`, `ui.DynamicOn` and signals
  (`uiRevision`, `uiFrame`) drive updates from daemon replies and UI actions.
  Text inputs own a signal, and `refreshUI` pushes external `*string` fields
  into it so a daemon update still reaches an idle field.
- `listState` wraps a MyGo 1 scroll state and `ui.List`, keeping row keys by
  domain identity and the existing "scroll to a server after import" behavior.
  `indexedList` owns the wheel handler so nested lists still contain edge
  gestures.
- Rule accordions share one `ui.Animated` progress for height, chevron and the
  reveal scroll. The reveal settles on its own animation; the panel progress
  only keeps the scroll locked to a panel that is opening, so switching from
  Block to Proxy with the panel already open still scrolls the card into view.
- The panel keeps stepping its own springs from the frame clock
  (`Context.Now`); panel heights still follow them frame by frame.
- Toasts are created once per notice and removed by their close callback; the
  empty toast viewport no longer covers the controls beneath it.
- List key and label helpers bounds-check their row index, since MyGo can lay
  out the previous list once after its rows shrink.

## Patches

`patches/` was rebased on beta.4 and regenerated from the applied tree:

- `mygo-darwin-popover-resize.patch`: content-size changes on
  `fitPopoverContent` still disable AppKit's own animation.
- `mygo-router-page-transition.patch`: `Router.PageTransition` is back for the
  retained router, and the app poses both pages with its own page and detail
  springs.
- `mygo-update-prepared.patch`: `InstallWithPrepared` runs the verified
  reconstruction hook after signature checks and before replacement.
- `mygo-build-prepared-resources.patch`: finalizes signed components after
  nested signing and before the bundle seal, including the external
  `macos.signCommand` guard.
- `mygo-flyout-dev-state.patch` was removed; upstream no longer restores
  development state.

## Validation

- `make test` (vet and tests for every module, plus the Xray checks).
- GUI race suite.
- `make gui` for darwin, Linux and Windows on amd64 and arm64. The patched
  MyGo tests (`TestPreparedResourcesAreFinalizedAfterNestedSigningAndSealed`,
  `TestPreparedHookRunsOnlyAfterVerificationAndBeforeReplacement`) pass.
- `make screenshots`, reviewed for the main page, settings, rule editor,
  destination, app and geo pickers, and connection states.
- Native macOS smoke with `MASIR_APP_NAME=MasirSmoke` and `MASIR_DEMO=cycle`:
  frames under 2 ms and no error output. The Windows and Linux packages were
  built but not run on this machine.

Linux needs GTK 4.14 or newer at run time; MyGo's packages declare it. Vulkan
is optional and falls back to CPU drawing.

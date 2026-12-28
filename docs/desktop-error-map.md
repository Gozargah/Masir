# Desktop failures and local diagnostics

Baseline review before the implementation. The first three sections describe current behavior. The remaining sections propose the next change. Scope covers desktop actions and the daemon paths that supply their errors. CLI output and analytics are separate interfaces.

## What is recorded today

| Destination | Contents | Coverage gap |
| --- | --- | --- |
| [Desktop file](../apps/masir-gui/desktop_errors.go), `masir-gui.log` under the user's Masir config directory | Time, action, sanitized error. Rotates at 1 MiB with one previous file. Settings points to the terminal command. | [Analytics sanitization](../libs/masir-core/analytics/sanitize.go) cuts the message at roughly 200 bytes. A joined cause can disappear. The 64-entry queue silently drops overflow and has no shutdown drain. A daemon failure can be missed when the GUI is closed. |
| [Daemon stream](../libs/masir-daemon/internal/server/logs.go), `masir logs` | Last 1,000 entries in memory and live events, including forwarded Xray output. The app shows them redacted on the Recent Logs page. | Lost on daemon restart. Publishing to this stream alone does not write a file. |
| [Xray file](../libs/masir-daemon/internal/xray/log.go), `xray-error.log` | Main Xray instance's own messages at its configured level, also forwarded to the stream. At 5 MB it becomes `xray-error.log.1`, replacing the older one. [Directory selection](../libs/masir-daemon/internal/server/state.go) depends on privileges, with stdout fallback. | Failures before the logger starts, including port checks and configuration composition, may never appear. Probe instances have logging disabled. |
| [Process output](../apps/masir/cmd_misc.go), `masird.log` or service manager output | Startup and process diagnostics, never connections. Destination depends on supervisor and OS. On macOS and Linux a starting daemon makes its log file private to the person and empties one over 1 MiB. | Separate from the stream. No guarantee that an RPC failure reaches it. |
| [Analytics](../libs/masir-daemon/internal/server/analytics.go) | Selected sanitized events when enabled. | Optional telemetry cannot serve as local incident history. |

## Verified paths and loss points

### Refreshing a subscription

1. [Manual refresh](../apps/masir-gui/servers.go) calls [UpdateSubscription](../libs/masir-daemon/internal/server/subscriptions.go). [Manager.download](../libs/masir-daemon/internal/subs/manager.go) fetches and parses directly, then may retry through the running proxy. Both failures become one formatted string. A successful fallback hides the first failure. An unavailable proxy returns just the direct failure.
2. The manager reloads the subscription, sets the check time and keeps the previous configs on fetch or parse failure. It saves the raw error in LastError. A simultaneous save failure is masked by the fetch error. A reload failure can mask the original fetch error. No durable operation record is guaranteed. [toStatus](../libs/masir-daemon/internal/server/state.go) maps ErrFetch to Unavailable, which can also describe transport failure.
3. The GUI refreshes lists even on failure. It can show both a toast and a [details alert](../apps/masir-gui/subscription_details_view.go). The [list observer](../apps/masir-gui/app.go) may log the same error a second time. That observer compares text, so a later identical failure can also go unnoticed. List badges only need a failure flag. An old page error takes precedence over a newer persisted result.
4. Scheduled refresh calls the same manager but publishes failures to the in-memory stream. Successful downloads can trigger a separate [reconcile](../libs/masir-daemon/internal/server/state.go) failure. A successful fetch and a failed connection apply must remain distinct.
5. Editing the URL downloads the replacement before saving. A bad replacement leaves the original subscription intact. Adding a subscription has no existing LastError to rely on.

### Connecting and starting Xray

1. [power](../apps/masir-gui/daemon.go) may start the daemon or service, then requests tunnel enablement before power on. Any of these failures currently shares the connection toast. A failure here does not establish that Xray ran.
2. [SetPower](../libs/masir-daemon/internal/server/settings.go) calls [change and applyLockedWithCollection](../libs/masir-daemon/internal/server/state.go). Possible stages include reading selection, checking rules, composing and validating the profile, probing ports, applying Xray, then saving state. An attended failure returns to the caller. It does not automatically populate Status.LastError or emit a durable daemon error.
3. [Core.Apply](../libs/masir-daemon/internal/xray/core.go) can join live apply, restart, DNS, shutdown and recovery failures. A successful restart can recover a failed live change. If saving state fails, change attempts to restore the previous state and discards the restoration error. Never promise that a previous connection survived without checking.
4. Boot, retry and subscription changes use reconcileLocked. It publishes changed failures to the stream and sets Status.LastError. The [main banner](../apps/masir-gui/main_view.go) treats all such failures as connection failures, even when an older profile is still running. A successful apply clears the status. The desktop records changed status text only while observing it.
5. [Health checks](../apps/masir-gui/connection.go) test internet and proxy reachability separately. A failed probe alone does not prove that Xray failed to start.

## The Troubleshooting page

[Troubleshooting](../apps/masir-gui/troubleshoot_view.go) answers "why isn't traffic flowing" inside the app. It runs the same checks as `masir doctor`, from the shared [doctor package](../libs/masir-core/doctor/doctor.go), and writes its advice for someone who has the app rather than a terminal.

- **Where it opens from.** Settings, Troubleshooting, "Check for Problems". The main page's connection error banner has a link with the same name. The checks start as the page opens.
- **What it shows.** A verdict, a card for each problem and then each warning with what is wrong and what to do, and a list of every check. Rows fill in as results arrive. The cards wait for the end of the run, so nothing moves while it is being read. "Check Again" starts over.
- **What it never does.** The checks only read. They don't start a daemon, change power or save a setting. They run off the UI frame in the app's own process and only ask the daemon for its status and recent log, so the page works when the daemon doesn't answer. Leaving the page cancels the run, and late results are dropped.
- **What advice offers.** An app control first ("Open Settings", or the name of the control to use). A command appears only where the app has no equivalent, with a copy button.
- **Raw errors stay off the page.** A check keeps what the system or the daemon said in `Result.Cause`. The page shows plain words from the [failure hints](../libs/masir-core/failure) instead. The command line still prints the raw text.
- **"Copy Report"** puts the whole run on the clipboard as text: versions, OS, each check's result, its cause and its advice. What the checks, the daemon or the system said goes through [diagnostics redaction](../libs/masir-core/diagnostics), which removes links, addresses, credentials, paths, quoted names, and the server names an error holds without quotes. Only what the checks wrote themselves is kept: the commands in the advice, and the few names in `doctor.OwnNames`, such as `routing.json`. Nothing is sent anywhere.

The page reads the current state and the last error. It keeps no history: a failure that has cleared is only in the logs, which open from the end of the page.

## The Recent Logs page

[Recent Logs](../apps/masir-gui/logs_view.go) answers "what happened" inside the app. It shows the daemon's log, which carries Xray's own messages too, and follows it.

- **Where it opens from.** Troubleshooting, "Show Logs". Going back shows the same check results instead of running the checks again.
- **What it shows.** Time, level and text of each entry, newest at the bottom, with warnings and errors tinted. "Warnings & Errors" hides the rest, as `--level warn` does. The list follows new lines until someone scrolls up, and "Newest" goes back to them.
- **How much.** The last 500 lines, and besides them the last 200 warnings and errors, so a burst of debug lines doesn't push an error out. One entry is cut at about 2,000 bytes. New lines reach the page at most ten times a second, together.
- **When it reads.** [The reader](../apps/masir-gui/logs.go) has a stream open only while the page is. Leaving the page or closing the panel ends it. When the daemon goes away its last lines stay, and the reader asks again until the daemon answers; it never starts one. A replay adds only entries the page doesn't have, with or without `Status.log_replay_marker`, as in `masir logs`.
- **What it leaves out.** Every entry is cleaned of control sequences and redacted by [daemonlog.Redact](../libs/masir-core/daemonlog/daemonlog.go) as it is read, before any other part of the app sees it. That is diagnostics redaction (links, addresses, domains, credentials, paths and quoted text) plus the server, outbound and subscription names that the daemon and Xray log without quotes. The page and the clipboard have the same text, and the raw text is not kept. A new daemon message that holds a name must quote it, or be added there with a test. The names are taken out here and not quoted by the daemon, so that a daemon older than the app is covered too, and `masir logs` stays as it is.
- **How Xray's lines are covered.** Xray names an outbound by its tag, which is a person's or a provider's name for a server. [share.go](../libs/masir-core/diagnostics/share.go) has a pattern for each of its messages that prints one, and keeps Masir's own tags (`proxy`, `direct`, `block` and the like). Two rules catch a message nobody has seen: what follows `tag:` or `tags [`, and any tag of a provider's profile, which Masir puts behind `masir-profile/`. Hiding what follows any mention of an outbound was not an option: "failed to process outbound traffic > …" is how most faults begin. `TestNoXrayMessageShowsATag` in the daemon reads the source of the Xray in the build and fails for a message that prints a tag no pattern covers, so an Xray update can't add one unseen.
- **What is still not hidden.** The tag of a rule. The tag of an inbound in the daemon's own "inbound added" messages. A host name without a dot, and a domain in a non-Latin script. The name of a network interface. A name in a message of the daemon's that has no pattern: the test reads Xray's source, not the daemon's. A tag that Xray's code keeps under a name the test doesn't know for a tag, in a message that announces none, when the person gave it and not a provider.
- **"Copy Log"** puts the lines shown on the clipboard, after the filter, under the app's and the daemon's version. Times are UTC there. Nothing is sent anywhere.

The app's own failures, in `masir-gui.log`, are not on the page. `masir logs` merges them.

## Proposed presentation and diagnostic map

Each row describes one outcome. Use one primary surface per action. A list badge can persist alongside it. Keep technical details, URLs, internal process names, stack traces, command output and RPC text out of normal UI. Show a specific cause only when a reliable reason or verified state supports it. Otherwise use the action fallback. Suggestions below are copy and behavior, not implemented controls.

| Trigger and outcome | Primary surface and suggested copy | Recovery | Diagnostic owner and additional data |
| --- | --- | --- | --- |
| Manual refresh, unknown fetch failure | Details alert if visible, otherwise toast. “Couldn't refresh this subscription. Your saved servers are still available.” Only include the second sentence when confirmed. | Retry | Daemon. Fetch attempts, route, elapsed time, parse result, retained count, reload and save outcomes |
| Provider rejects access, 401 or 403 | Same surface. “The provider denied access. Check your subscription with your provider.” | Edit link | Daemon. HTTP status and attempt, no response body |
| Provider returns 404 or 410 | Same surface. “The provider couldn't find this subscription. Check the link.” | Edit link | Daemon. Status and redirect count |
| Rate limit, 429 | Same surface. “Too many requests. Try again later.” | Respect provider retry time | Daemon. Status and retry delay |
| Provider 5xx | Same surface. “The provider couldn't refresh your subscription. Try again later.” | Retry later | Daemon. HTTP status |
| DNS, timeout, TLS or mixed direct and proxy failures | Same surface. “Couldn't reach the subscription provider.” Avoid blaming the user's internet without evidence. | Retry | Daemon. Separate DNS, connect, TLS, read and deadline causes for every attempted route |
| Empty, malformed, oversized or unsupported subscription | Inline. “Masir couldn't read this subscription. Check the link with your provider.” State the size limit only when exceeded. | Edit link | Daemon. Parser stage, format, byte count and applicable limit |
| Fetch succeeded, save failed | Inline or toast. “Couldn't save the refreshed servers.” | Retry | Daemon. Write stage and filesystem error |
| Scheduled refresh failed | Badge and details only. “Last refresh failed.” Show last attempt and last successful refresh separately when known. | Refresh | Daemon. Background trigger, same diagnostics as manual refresh, repeated count |
| Refresh succeeded, applying changes failed | Connection banner. “Servers refreshed, but Masir couldn't apply the changes.” | Reconnect | Daemon. Link successful refresh and failed apply |
| Add, edit or remove subscription | Form or confirmation. “Couldn't add this subscription.” / “Couldn't save your changes.” / “Couldn't remove this subscription.” Retain draft. | Correct input or retry | Daemon for operation, GUI for transport. Distinguish duplicates, invalid input, fetch and storage |
| Daemon unavailable or unexpectedly disconnected | One shared notice across pending actions. “Masir lost contact with the background service.” | Reconnect when available | GUI. Startup, service status, dial, exit, timeout and sanitized process tail |
| Tunnel permission required | Connection banner. “Tunnel mode needs the background service.” | Open service settings | Daemon or GUI helper. Privilege reason and service state |
| Verified port conflict | Connection banner. “The proxy port is already in use.” Only name the proxy when identified. | Open port settings | Daemon. Listener kind, port, bind error and handover outcome |
| Blocking rules or invalid server profile | Connection banner. “Some rules need attention.” or “Masir couldn't use this server.” | Review rules or choose server | Daemon. Rule IDs, validation stage and profile error without raw config |
| Other interactive start failure | Toast for transient failure. “Couldn't connect. Try again.” Persistent banner if still blocked. | Retry | Daemon. Start stage, mode, previous and resulting runtime state, full cause chain |
| Boot or background apply failed | Banner, with a "Check for Problems" link to Troubleshooting (implemented). “Masir couldn't connect.” If previous profile verified active, “Couldn't apply changes. Your previous connection is still active.” | Retry or review settings | Daemon. Trigger, failed stage, rollback, retry count and recovery |
| Disconnect or save failed | Toast. “Couldn't disconnect.” or “Couldn't save this change.” Show actual state after reconciliation. | Retry | Daemon. Stop, persistence and restoration outcomes. GUI logs failures during quit silently |
| Server selection, routing mode or setting change | Revert pending control. “Couldn't switch servers.” / “Couldn't change mode.” / “Couldn't save this setting.” | Retry | [GUI mutation](../apps/masir-gui/optimistic.go) and daemon. Setting key, apply outcome, no private values |
| Latency probe or batch failure | Row unavailable for a single failure. Toast only for failed batch. “Couldn't finish testing servers.” | Test again | [Probe owner](../apps/masir-gui/servers.go). Aggregate counts and failed phase, no toast per server |
| Rule save, delete, app selection or geo list | Editor inline. “Couldn't save this rule.” / “Couldn't delete this rule.” / “Couldn't open the picker.” / “Couldn't load categories.” | Keep draft, retry or enter path | [Editor](../apps/masir-gui/rule_editor.go), picker or daemon. Operation, validation category and underlying cause |
| Invalid DNS, port, interval, URL or rule entry | Field-specific guidance before submission. | Correct field | No operational error log for expected typing mistakes. Never log entered values |
| Manual update check | One toast. “Couldn't check for updates. Try again later.” Preserve successful partial results. | Retry | [Update coordinator](../apps/masir-gui/updates.go). Separate desktop feed and daemon outcomes, attempts and duration |
| Automatic update check | Silent unless an explicit install is waiting. | Existing check cadence | GUI and daemon. Feed, outcome, last success and next eligible attempt |
| Download, verification, package or service import | Update control with inline reason. “Couldn't download the update.” / “Masir couldn't verify the update.” / “Couldn't install the update.” | Retry only when safe. Preserve existing package-specific guidance | [Installer](../apps/masir-gui/update_package.go) and daemon. Stage, component, version, verification result, helper exit and cleanup |
| Update blocked by rules, restart mismatch or tunnel missing | Persistent update status. “Review your rules before updating.” / “The new version hasn't started.” / “Masir restarted without the tunnel.” | Review rules, restart or reconnect | Daemon and GUI. Expected and observed versions, tunnel requirement and recovery status |
| Service install, removal, login, CLI, file, browser or terminal launch | Toast naming the failed action. Offer permission settings only when relevant. | Retry or open settings | [Desktop integration](../apps/masir-gui/install.go). Helper operation, exit status and redacted output |
| User cancels a picker, authorization or update | Restore the previous control state quietly. | None | Optional cancellation outcome, never count as a failure |

## Proposed logging contract

- Record the full causal chain locally at the source before conversion to RPC text, including joined errors, intermediate failed attempts, fallback and rollback outcomes. Replace the desktop analytics formatter for local diagnostics. Keep analytics independently sanitized and opt-in according to the existing settings.
- Use a timestamp with timezone, severity, component, operation ID, trigger, stage, attempt, duration, result, stable reason, and ordered causes. Attach an opaque resource ID when useful. Give a new request a new ID even when the error text repeats. Link related GUI, daemon and Xray events. Avoid logging the same incident again on every render, list reload or status replay.
- Preserve diagnostic depth without retaining secrets. Remove credentials, authorization headers, subscription URLs and tokens, private keys, raw profiles, request and response bodies, and private names. Redact each cause before writing. Escape embedded newlines and control characters. Do not truncate the causal chain to the analytics limit.
- Keep separate, permission-restricted writers for desktop and daemon. A privileged service must never append to a user-controlled file. Expose authorized daemon history through the existing service boundary. Keep Xray's configured level independent of operation failures.
- Bound disk use through rotation and retention. Drain queued writes on normal exit. Make queue overflow and disk failures observable through a separate fallback without recursive logging. Keep disk I/O off UI frames. Do not assume the daemon is running to open desktop history.
- The app shows recent logs redacted, and the terminal has the full log. Troubleshooting says what is wrong now, and Recent Logs what happened lately. Settings keeps offering `masir logs --follow` with Copy and Open in Terminal, for the raw text, the app's own failures and longer sessions, and its hint names Troubleshooting for the rest. Never show or copy an entry in the app that hasn't been through `daemonlog.Redact`. Use `--level error` for failures, `--no-follow` for a snapshot and `--json` for structured output.
- Prefer structured daemon reasons over matching exception strings. Older daemons receive safe action-specific fallback copy. Keep technical CLI diagnostics available. Review persisted LastError and update job fields for secrets before changing their compatibility contract.

## Verification before shipping

1. Exercise refresh with both routes failing, proxy recovery, invalid data, failed persistence, scheduled failure with the GUI closed, repeated identical attempts, and successful recovery. Verify the latest result clears stale inline errors.
2. Exercise service startup failure, tunnel refusal, busy port, rule gate, compose, Xray startup, DNS, rollback, save failure and background retry. Assert actual connection state and one primary message.
3. Exercise a joined update failure with a unique final cause beyond 200 bytes. Confirm it survives in local diagnostics, with no credentials, URLs or raw errors in UI. Check cancellation and partial success.
4. Check rotation, restart history, queue saturation, normal shutdown, read-only disk, privilege boundaries, analytics disabled and legacy daemon behavior. Verify log access without a running daemon.
5. Inspect light and dark native snapshots with long inputs. Assert message text, available actions, dismissal, recovery and absence of duplicate notices in headless tests.

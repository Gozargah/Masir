# Telemetry

Masir sends anonymous usage and error events to [PostHog](https://posthog.com) (EU
region), always through your selected server and never directly. This page lists
everything it can send. To turn it off, use the switch in the desktop walkthrough or in
Settings, or run:

```sh
masir settings set analytics off      # or DO_NOT_TRACK=1, or MASIR_ANALYTICS=off
```

Analytics is on by default, but Masir sends nothing until you finish the last screen of
the desktop walkthrough with the switch on, see the notice on your first interactive CLI
command, or turn analytics on yourself. Skipping the walkthrough before the last screen
sends nothing. Opting out deletes the install ID and any events waiting to be sent.

## Identity

- A random install ID, not derived from your machine, account or network. It is deleted
  when you turn analytics off.
- Person profiles are disabled (`$process_person_profile: false`) and IP geolocation is off.
- `process_run_id` is a random ID made each time the daemon starts. It ties the events of
  one run together and is never saved as an identity.

## Properties on daemon events

| Property | Meaning |
|---|---|
| `app_version`, `xray_version`, `arch` | masir and Xray versions, CPU architecture |
| `xray_running`, `tun_enabled` | what is running |
| `daemon_role`, `privileged`, `service_installed` | whether the daemon runs as root or a system service |
| `rule_count`, `inbound_count`, `outbound_count`, `subscription_count`, `total_config_count` | counts only |

Every event also carries `process_run_id`, `component` (always the daemon, which
does the sending), `source` (what caused it: the app, the command line, the daemon's own schedule) and
`schema_version`, and the PostHog library adds its own name and version. `daemon_panic`,
`update_verified` and events that waited for the daemon to start carry the masir version
but not the rest of the table.

An attempt and its result share an `operation_id`, a random ID made for that action, so
the two can be matched: `operation_started` and `operation_finished`, the events of an
update, those of a release check, and `xray_apply_failed` when the action caused it. They
also carry `operation` (its name, such as `SetPower` or `update`) and, once it ends,
`outcome`, `success` and `duration_ms`. The events that say what changed, such as
`rule_added`, carry none of these.

## Events

**The daemon and the connection**

| Event | When, and what it adds |
|---|---|
| `daemon_started` | the daemon started; `idle` says it started with masir off |
| `daemon_stopped` | it stopped; `reason` (`client`, `signal`, `update`, `error`) and `uptime_seconds` |
| `daemon_start_failed` | it couldn't start; `stage` (such as `socket` or `boot`), the part and version that saw it (`origin_component`, `origin_app_version`) and the error |
| `daemon_error`, `daemon_panic` | it failed in a way masir didn't expect; `where`, or `stack_fingerprint` (see Errors) |
| `power_changed`, `power_changed_failed` | masir was turned on or off, or couldn't be; `on`, `tun` |
| `tun_changed`, `tun_failed` | the tunnel was turned on or off, or couldn't be; `enabled` |
| `routing_mode_changed_failed` | the default route couldn't be changed |
| `proxy_selected` | a server was selected; `selection` says how (such as by hand), never which one |
| `xray_started`, `xray_stopped`, `xray_apply_failed` | Xray started, stopped or refused a configuration; `mode` (`proxy`, `tun`, `off`) or `reason` |
| `connectivity_summary` | a count of latency tests, at most every 30 seconds: `count`, `outcome` (`success` or a kind of error), `duration_total_ms`, `duration_max_ms`, `window_seconds`, `dns_strategy`. Never which servers |

**What you change**

| Event | When, and what it adds |
|---|---|
| `operation_started`, `operation_finished` | you asked for a change (a setting, a rule, a subscription, a server, an update), and what came of it |
| `rpc_failed` | the daemon refused or failed a request; `method` and the error |
| `rule_added`, `rule_altered` | `matchers` (kinds only, such as `domain` or `port`), `target_kind`, `prepend`, `renamed` |
| `rule_moved` | `index`, its new place in the list |
| `rule_removed` | you removed a rule |
| `subscription_added` | `config_count` |
| `subscription_altered` | `config_count`, and which of `name_changed`, `url_changed`, `interval_changed` apply |
| `subscription_removed` | you removed a subscription |
| `analytics_enabled` | you turned analytics on |
| `analytics_disabled` | a reserved name: masir never sends it, as turning analytics off sends nothing |

**Updates**

| Event | When, and what it adds |
|---|---|
| `release_check_started`, `release_check_finished` | masir asked GitHub for the newest release; `conditional`, `http_status`, `parent_operation_id` |
| `update_checked` | the answer; `available`, `current_version`, `latest_version`, `trigger` |
| `update_ignored` | you hid the prompt for a `version` |
| `update_started` | an update of masir or its geo data began; `target`, `force`, `trigger` |
| `update_paused`, `update_resumed`, `update_stopped` | you did that; `target`, `bytes_done`, `bytes_total` |
| `update_attempt_finished` | a paused or stopped download ended |
| `update_applied` | the new version is in place and the daemon is about to restart |
| `update_finished` | the update ended; `target`, `state`, `version`, `bytes_done`, `bytes_total`, `trigger` |
| `update_verified` | after the restart: whether the daemon runs the new version; `from_version`, `target_version`, `verification` |
| `self_update_finished` | the CLI updated its own copy; `method`, `version` |

**Crashes of the other parts:** `cli_panic` and `gui_panic`, with `message` (masked as
described below) and, for the CLI, `stack_fingerprint`.

## Errors

Failed events carry `error_kind` (a small category such as `timeout` or `dns`),
`error_fingerprint` (a hash that groups identical errors), and, where applicable,
`grpc_code`, `http_status` and `error_reason`.

Unexpected errors also carry `error_message`, so the problem can be found and fixed. Before
a message leaves your machine, masir masks anything in it that could identify you or your
setup, replacing it with a placeholder such as `<ip>`, `<domain>` or `<url>`:

- IP addresses (IPv4 and IPv6) and domain names
- URLs, including their paths and query strings
- file paths
- UUIDs, email addresses and long tokens or keys
- anything in quotes, which is where masir puts the names you choose for rules, configs and
  subscriptions

What is left is the wording of the error itself, cut to 200 characters.

Unexpected errors and crashes are also sent as a PostHog exception (`$exception`), which
repeats that masked message, names the event it belongs to (`origin_event`), and for the
daemon lists the stack frames in masir's own code: the source file inside masir's
repository, the function and the line number. It has no values, arguments or paths on your
machine. `stack_fingerprint` is a hash of such a stack that groups identical crashes.

masir's logs, and Xray's own log output, are never sent.

## Never sent

Subscription URLs or names, which server you use (its name, address, country, protocol or
transport), UUIDs and passwords, rule domains, IPs, process names and app paths, DNS and
DoH addresses, proxy and TUN ports, file paths, usernames, hostnames, your timezone, and
raw logs.

## Delivery

Events go only through your selected server, whatever the routing mode and your rules say.
While no server is connected they wait in `analytics/outbox` in masir's config folder (at
most 100 events and 256 KB, and nothing older than 7 days). PostHog sees the server's
address, not yours. Events recorded while the daemon is
unavailable wait in `analytics/spool` in masir's config folder (at most 100 events and
256 KB, and nothing older than 7 days) and are sent on the next daemon start.

# The command line, end to end

`make lima-cli-test` uses masir the way a person does. It boots an Ubuntu guest, opens real
terminals in it, types commands, presses keys at the prompts, and reads what is on the
screen. Unit tests call the same functions but never see the terminal, so they cannot notice
a spinner that paints over sudo's password prompt.

A check says what should be true. A scenario that fails therefore names a problem in masir,
and keeps failing until that is fixed.

## Running

```sh
make lima-cli-test                                  # everything
make lima-cli-test LIMA_FLAGS="--only service"      # one group
make lima-cli-test LIMA_FLAGS="--only S06,V03 --no-build --keep"
bash scripts/lima-cli-test.sh --list
```

It needs `limactl`, `python3` and Go. The first run downloads an Ubuntu image. The guest is
called `masir-cli-ubuntu`; it is stopped afterwards (`--keep` leaves it running, `--clean`
deletes it). It is separate from `make lima-test`, which checks the systemd unit, the sandbox
and SELinux ([lima.md](lima.md)).

The scenarios of a group run in order, and some start from what an earlier one left, such as an
installed service. Choosing one also runs those it needs; `--list` shows them.

Every run leaves a transcript per scenario in `dist/lima-cli/transcripts`: each command, the
keys pressed, the screens at the moments that matter, and what was left on the terminal. Read
them even when the checks pass. Awkward wording is easier to see there than to assert.

### On macOS

The same scenarios run on macOS from the *Command line on macOS* workflow: start it by hand in
GitHub's Actions tab, with ids or groups to run only some. A pull request runs it only when it
changes the scenarios, because macOS runners are scarce. The transcripts are an artifact of
the run.

`scripts/cli-test-macos.sh` is what it runs. It creates users, replaces masir's service and
turns the tunnel on, so it is only for a machine nobody uses: it refuses one that has masir,
and one that isn't a GitHub runner unless `MASIR_E2E_DISPOSABLE=1` says it is disposable.

## How it works

| File | What it does |
|---|---|
| `scripts/lima-cli-test.sh` | Boots the guest and runs the scenarios in it |
| `scripts/cli-test-macos.sh` | Runs them on a disposable Mac |
| `scripts/lima/cli/build.sh` | Builds masir and a signed release of the next version |
| `scripts/lima/cli/machine.py` | What differs between Linux and macOS: users, sudo, processes, the service |
| `scripts/lima/cli/scenarios.py` | The scenarios |
| `scripts/lima/cli/term.py` | A terminal: tmux draws it, so wrapped lines, cursor movement and resizing are real |
| `scripts/lima/cli/run.py` | Runs the groups, checks each command, writes the transcripts |
| `scripts/lima/cli/fixtures.py` | Subscriptions, working and broken proxies, and a stand-in for GitHub's release API |

The basics, terminal, subs and rules groups run at the same time, each with its own user and
daemon. The service and updates groups change the whole machine, so they run after them, one
by one. Their users have a sudo password; Lima's own user would never be asked for one.

Some things are checked after **every** command, whatever the scenario is about:

- the cursor is visible again and the terminal's settings are restored;
- no spinner frame stays behind, alone or in copies;
- the shell prompt starts on its own line;
- no internal text (`rpc error`, `context deadline`, a Go format verb) is shown.

## Scenarios

| Group | Ids | What a person does |
|---|---|---|
| basics | B01–B02 | First look: bare `masir`, help of every command, version |
| | B03 | Mistakes: unknown commands and flags, missing arguments |
| | B04–B05 | No daemon yet; start, restart and stop one without a service |
| | B06 | Settings by command: get, set, reset, wrong values |
| | B09, B11, B14, B15 | Status and doctor, logs, completion, licenses and the Xray config |
| terminal | B07–B08 | The settings menu and the main menu, wide and narrow |
| | B10 | Pipes, no stdin, `NO_COLOR`, `TERM=dumb`, `CI`, an ASCII locale |
| | B12 | The window closes, or SIGTERM arrives, while a prompt waits |
| | B13 | Ctrl-Z, Ctrl-D, Ctrl-A, Ctrl-U and Ctrl-W at a prompt |
| subs | S01–S02 | Add a subscription, by argument and by typing it |
| | S03–S04 | Providers that fail, answer slowly or hang |
| | S05–S06 | Names in Persian, emoji and CJK, with escape codes or line breaks; 300 servers, search, resize |
| | S07–S10 | Switch, find the fastest, test, refresh; expired and used-up plans |
| | S11–S13 | Connect in proxy mode, remove subscriptions, the proxy port is taken |
| | S14–S17 | Servers of your own, edit a subscription, live traffic, reorder subscriptions and servers |
| | S18 | Connect with a server that doesn't respond |
| rules | R01–R05 | Rules by flags, the wizard, the editor, reorder, turn off and on, test, remove |
| service | V01 | TUN without the service: sudo, a wrong password, giving up |
| | V02–V04 | Install, restart and start the service; follow the advice when it is stopped |
| | V05–V06 | TUN through the service; running everything with `sudo` by habit |
| | V10 | Connect from a remote session: no answer, the code, giving up, no terminal |
| | V11 | Start, restart and install the service from a remote session, with a saved tunnel |
| | V07–V09 | The service stops while masir is used; remove it; a user without sudo |
| | V12–V13 | Linux: `doas` where there is no sudo, and where sudo refuses the account |
| updates | U01 | Check for a release: declined, rate limited, GitHub down |
| | U02–U03 | Geo data: slow, paused, resumed, stopped; a damaged download |
| | U04–U05 | Update with the service, roll back; update without it |
| | U06 | Linux: update with the service through `doas`, asked once |

## Adding a scenario

```python
@scenario("S14", "subs", "What the person is doing")
def s14(r):
    r.fresh()                                       # a user who never ran masir
    r.run("masir sub add", ("wait", "Subscription URL"), ("type", "nope"), ("key", "Enter"),
          r.snap("wrong url"), ("key", "C-c"), exit=130, want="http")
```

`want` must be on the screen at the end, `never` must not, `frames` must appear at some
moment. `r.snap(title)` puts the current screen in the transcript. Wait for text rather than
sleeping, except to show that nothing happens. If the scenario starts from what another one
leaves behind, name that one: `@scenario("S14", "subs", "…", needs="S13")`.

## What it doesn't cover

Windows, screen readers, mouse input, and real providers. Alpine: the harness needs bash,
systemd and `apt`, so `doas` is tested in the Ubuntu guest with its sudo out of reach, and on
Alpine by `scripts/lima/doas-test.sh` ([lima.md](lima.md)). sudo is each system's own; Ubuntu's
default (sudo-rs) words its prompt differently from classic sudo, and `ASKS` in `machine.py`
accepts both.

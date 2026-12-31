"""What people do with the masir command line, one scenario per situation.

Ids: B basics (groups basics and terminal), S subscriptions, R rules, V the service and sudo,
U updates. A check states what should be true, so a scenario that fails names a problem in
masir until that is fixed.
"""
import json
import os
import re
import signal
import time

import machine
from machine import ASKS, MAC, PASSWORD, sh
from run import RELEASES, SUBS, scenario

HOST = SUBS.split("/")[2].split(":")[0]  # where the subscriptions and proxies are
WAIT_SUB = ("wait", r"Name \(leave empty")


def add(r, path, name=None, use=False):
    """A subscription added by a script, for scenarios about something else."""
    out = r.quiet(f"masir sub add {SUBS}/{path}" + (f" --name '{name}'" if name else ""))
    r.check(out.returncode == 0, f"setup: sub add {path}: {out.stderr or out.stdout}")
    if use:
        ids = nodes(r)
        r.quiet(f"masir use {ids[0]}")


def nodes(r):
    data = json.loads(r.quiet("masir sub list --json").stdout)
    return [c["id"] for s in data["subscriptions"] for c in s.get("configs", [])]


# --- basics ------------------------------------------------------------------------------

@scenario("B01", "basics", "First look: bare masir, help, version")
def b01(r):
    r.fresh()
    r.run("masir", want="connect")
    r.run("masir --help", want=["connect", "disconnect", "sub", "rules"])
    r.run("masir --version", want="0.99.0")
    r.run("masir version", want="masir 0.99.0")
    r.run("masir help sub", want="add")


@scenario("B02", "basics", "Help of every command, wide and narrow")
def b02(r):
    cmds = ["connect", "disconnect", "status", "doctor", "use", "mode", "sub", "sub add", "sub update", "sub list",
            "sub move", "sub reset-order", "sub remove", "sub test", "server move", "rules", "rules add", "rules edit", "rules test", "rules check", "rules disable",
            "settings", "settings set", "logs", "daemon", "daemon enable", "daemon disable", "daemon restart",
            "update", "update geo", "update pause", "get-config", "menu", "licenses", "completion"]
    r.term(width=100, height=80)
    for c in cmds:
        r.run(f"masir {c} --help", want="(?i)usage")
    r.term(width=50, height=100)
    for c in ("", "rules add", "update"):
        r.run(f"masir {c} --help", want="(?i)usage")


@scenario("B03", "basics", "Mistakes: unknown commands, flags and missing arguments")
def b03(r):
    r.run("masir conect", exit=1, want=["no command", "masir connect"])
    r.run("masir sub ad", exit=1, want="masir sub add")
    r.run("masir daemon", want="restart")
    r.run("masir daemon reboot", exit=1, want="no command")
    r.run("masir rules lst", exit=1, want="masir rules list")
    r.run("masir status --jsn", exit=1, want="jsn")
    r.run("masir settings get", exit=1, want="needs <key>")
    r.run("masir settings set mixedPort", exit=1)
    r.run("masir mode banana", exit=1, want="proxy")
    r.run("masir rules test", exit=1)
    r.run("masir update --channel nightly", exit=1, want="stable")


@scenario("B04", "basics", "No daemon yet: what each read-only command says")
def b04(r):
    r.fresh()
    r.run("masir status", want="not running")
    r.run("masir status --json", want='"running":false')
    r.run("masir logs --no-follow", want="(?i)offline|No log")
    r.run("masir daemon stop", want="isn't running")
    r.check(not os.path.exists(machine.config_dir(r.home)), "a read-only command created the configuration directory")
    r.run("masir sub", want="No subscriptions yet")
    r.run("masir rules", want=r"Rules \(0\)")
    r.run("masir get-config | head -3", exit=(0, 1))


@scenario("B05", "basics", "Daemon lifecycle without a service")
def b05(r):
    r.fresh()
    r.run("masir daemon start", want="started")
    r.run("masir daemon start", want="already running")
    r.run("masir status --no-check", want=["Active", "unprivileged"])
    r.run("masir daemon restart", want="Daemon")
    r.run("masir daemon reload", want="Daemon")
    r.run("masir daemon stop", want="stopped")
    r.run("masir status", want="not running")
    r.run("masir daemon rollback", exit=1, want="(?i)no service")
    r.run("masir daemon label", exit=1, want="(?i)no service")
    r.run("masir daemon disable", want="nothing to remove")


@scenario("B06", "basics", "Settings: list, get, set, reset and wrong values")
def b06(r):
    r.run("masir settings list", want="mixedPort")
    r.run("masir settings get mixedPort", want="7890")
    r.run("masir settings set mixedPort 7999", want="set to 7999")
    r.run("masir settings set mixedPort 99999", exit=1, want="1-65535")
    r.run("masir settings set mixedPort abc", exit=1, want="1-65535")
    r.run("masir settings set allowlan on", want="on")
    r.run("masir settings set allowLan maybe", exit=1, want="on or off")
    r.run("masir settings set dnsServers 1.1.1.1 9.9.9.9", want="1.1.1.1, 9.9.9.9")
    r.run("masir settings set dnsServers nope", exit=1, want="IP")
    r.run("masir settings set colour red", exit=1, want="(?i)unknown setting")
    r.run("masir settings get port", want="7999")
    r.run("masir settings reset mixedPort", want="7890")
    r.run("masir settings reset allowLan", want="off")
    r.run("masir settings reset dnsServers", want="set to")
    r.run("masir mode", ("wait", "Default routing mode"), ("key", "Down", "Enter"), want="mode set to direct")
    r.run("masir mode", ("wait", "Default routing mode"), ("key", "Up", "Enter"), exit=1, want=["Pick one first", "masir sub add"])
    r.run("masir mode --json", want='{"mode":"direct"}')
    r.run("masir settings list --json", want='"mixedPort": 7890', never="tunDns")
    r.run("masir version --json", want='"daemon":"0.99.0"')
    r.term(width=60, height=30)
    r.run("masir settings list", want="mixedPort")


@scenario("B07", "terminal", "The settings menu")
def b07(r):
    port = [("wait", "Which setting"), ("type", "Proxy port"), ("sleep", 0.3), ("key", "Enter"), ("wait", "Proxy port.*\n.*\n?")]
    r.run("masir settings", ("wait", "Which setting"), ("sleep", 0.2), r.snap("menu"), ("key", "Escape"))
    r.run("masir settings", *port, r.snap("port prompt"), ("type", "70000"), ("key", "Enter"), ("wait", "1-65535"),
          r.snap("after a wrong value"), ("key", "C-u"), ("type", "7891"), ("key", "Enter"), ("wait", "set to 7891"),
          ("wait", "Which setting"), r.snap("back in the menu"), ("key", "Escape"), want="7891")
    r.run("masir settings", *port, ("wait", "Reset to default"), r.snap("changed value"), ("key", "Down", "Enter"),
          ("wait", "set to 7890"), ("key", "Escape"))
    r.run("masir settings", ("wait", "Which setting"), ("key", "C-c"), exit=(0, 130))
    r.term(width=50, height=16)
    r.run("masir settings", ("wait", "Which setting"), r.snap("small terminal"), ("key", "Down", "Down", "Down", "Down"),
          r.snap("after four downs"), ("key", "Escape"))
    copies = r.t.history().count("Which setting")
    r.check(copies <= 1, f"the settings menu is drawn {copies} times in a 50-column terminal")


@scenario("B08", "terminal", "The main menu, wide and narrow")
def b08(r):
    r.run("masir menu", ("wait", "What do you want"), r.snap("menu"), ("key", "Up"), ("sleep", 0.2), ("key", "Enter"),
          want="Bye")
    r.run("masir menu", ("wait", "What do you want"), ("key", "C-c"), exit=(0, 130))
    r.term()

    def highlighted(t):
        return re.findall("● (.*)", t.screen())[-1]

    def one_key_after_escape(t):
        before = highlighted(t)
        t.key("Down", pause=0.5)
        r.check(highlighted(t) != before, "the first key after leaving a submenu with Escape is lost")

    r.run("masir menu", ("wait", "What do you want"), ("key", "Down", "Down", "Down", "Enter"), ("wait", "Add a subscription"),
          r.snap("submenu"), ("key", "Escape"), ("sleep", 0.8), one_key_after_escape, ("key", "C-c"), exit=(0, 130), timeout=5)
    for w in (60, 45):
        r.term(width=w, height=24)
        r.run("masir menu", ("wait", "What do you"), ("key", "Down", "Down", "Down"), r.snap(f"{w} columns, after three downs"),
              ("key", "Escape"))
        copies = r.t.history().count("What do you want")
        r.check(copies <= 1, f"the main menu is drawn {copies} times in a {w}-column terminal")


@scenario("B09", "basics", "Status, doctor and version with a daemon and no subscription")
def b09(r):
    r.run("masir daemon start", exit=0)
    r.run("masir status", want=["Xray Core", "none"], timeout=40)
    r.run("masir doctor", exit=(0, 1), timeout=60)
    r.run("masir doctor --all", exit=(0, 1), timeout=60)
    r.run("masir version", want=["daemon 0.99.0", "xray-core"])
    r.term(width=60, height=40)
    r.run("masir status", timeout=40)
    r.run("masir doctor", exit=(0, 1), timeout=60)


@scenario("B10", "terminal", "Pipes, NO_COLOR, dumb terminals and other locales")
def b10(r):
    r.run("masir status --no-check | cat", never="\x1b")
    r.run("masir settings list > ~/list.txt; cat -v ~/list.txt", never=r"\^\[")
    r.run("masir sub list --nodes | cat", never="[\ufe70-\ufefc]")
    r.run("NO_COLOR=1 masir status --no-check")
    r.check(not re.search(r"\x1b\[(3[0-7]|9[0-7]|2|1)m", r.t.raw()), "NO_COLOR still prints colors")
    r.run("TERM=dumb masir status --no-check")
    r.check("\x1b[?25l" not in r.t.raw(), "TERM=dumb gets cursor codes")
    r.run("TERM=dumb masir daemon restart")
    r.check("\x1b[?25l" not in r.t.raw(), "TERM=dumb gets spinner codes")
    r.run("LANG=C LC_ALL=C masir daemon restart")
    r.run("CI=true masir daemon restart")
    r.run("masir mode </dev/null", want="direct|proxy")
    r.run("masir menu </dev/null", exit=1, timeout=8, want="terminal")
    r.run("masir sub add </dev/null", exit=1, want="(?i)pass the subscription URL")
    r.run("masir rules enable </dev/null", exit=(0, 1))
    r.run("masir status --json --no-check | python3 -c 'import json,sys; json.load(sys.stdin); print(\"valid\")'", want="valid")


@scenario("B11", "basics", "Logs: recent, filtered, followed and stopped", needs="B09")
def b11(r):
    r.run("masir logs --no-follow -n 5", never="rpc error")
    r.run("masir logs --level loud", exit=1, want="debug, info, warn")
    r.run("masir logs -n x", exit=1, want="whole number")
    r.run("masir logs", ("wait", "Ctrl-C"), ("sleep", 0.5), ("key", "C-c"), exit=(0, 130), want="Following")
    r.run("masir logs --no-follow --json -n 3 | python3 -c 'import json,sys; [json.loads(l) for l in sys.stdin]; print(\"valid\")'",
          want="valid")


@scenario("B12", "terminal", "The terminal goes away while a prompt waits")
def b12(r):
    def waits(command, pattern):
        t = r.term()
        t.start(command)
        t.wait(pattern, 15)
        return t, [int(p) for p in sh(f"pgrep -P {t.pid()} -x masir").stdout.split()]

    for command, pattern in (("masir menu", "What do you want"), ("masir sub add", "Subscription URL"), ("masir use", "Choose|no subscriptions")):
        if command == "masir use":
            add(r, "good")
        t, pids = waits(command, pattern)
        os.kill(pids[0], signal.SIGTERM)
        time.sleep(1)
        ignored = machine.alive(pids[0])
        r.check(not ignored, f"`{command}` ignores SIGTERM while it waits at a prompt")
        if ignored:
            os.kill(pids[0], signal.SIGKILL)
        t, pids = waits(command, pattern)
        t.close()  # the window closes: SIGHUP, then reads fail
        time.sleep(1.5)
        if machine.alive(pids[0]):
            r.check(False, f"`{command}` outlives its closed terminal, using {machine.cpu(pids[0])}% of a CPU")
            os.kill(pids[0], signal.SIGKILL)


@scenario("B13", "terminal", "Ctrl-Z, Ctrl-D and the usual editing keys at a prompt")
def b13(r):
    r.run("masir settings", ("wait", "Which setting"), ("key", "C-z"), ("sleep", 0.3), r.snap("after Ctrl-Z"), ("key", "Escape"))
    r.run("masir sub add", ("wait", "Subscription URL"), ("key", "C-d"), r.snap("after Ctrl-D"), ("key", "C-c"), exit=130,
          never=r"\^D")
    r.run("masir sub add", ("wait", "Subscription URL"), ("type", "http://exampel.com"), ("key", "Left", "Left", "Left", "C-a"),
          r.snap("Ctrl-A in a text field"), ("key", "C-e", "C-u"), r.snap("Ctrl-U in a text field"), ("key", "C-w"), ("key", "C-c"), exit=130)
    r.check("exampel" not in r.t.history(), "Ctrl-U doesn't clear a text field")


@scenario("B14", "basics", "Shell completion")
def b14(r):
    r.run("masir completion bash | bash -n", exit=0)
    r.run("masir completion zsh | head -1", want="masir")
    r.run("masir completion fish | head -1", want="masir")
    r.run("masir __complete daemon ''", want="restart")
    r.run("masir __complete settings set ''", want="mixedPort")
    r.run("masir __complete settings set allowLan ''", want=r"^on\b")
    r.run("masir __complete settings set logLevel ''", want=r"^debug\b")


@scenario("B15", "basics", "Licenses and the Xray config")
def b15(r):
    r.run("masir licenses | head -5")
    r.run("masir get-config | head -3")


# --- subscriptions -----------------------------------------------------------------------

@scenario("S01", "subs", "Add the first subscription and pick a server")
def s01(r):
    r.fresh()
    r.run("masir use", exit=1, want="masir sub add")
    r.run(f"masir sub add {SUBS}/good", WAIT_SUB, r.snap("name prompt"), ("key", "Enter"), ("wait", "Set active outbound now"),
          r.snap("question"), ("key", "Enter"), ("wait", r"\d+ms"), ("sleep", 1.5), r.snap("picker"), ("key", "Enter"),
          want=["Good provider", "switched|configured", "Working one"])
    r.run("masir sub", want=["Good provider", "Traffic", "Expires"])


@scenario("S02", "subs", "Add by typing the URL, with a wrong one first", needs="S01")
def s02(r):
    r.run("masir sub add", ("wait", "Subscription URL or server link"), r.snap("url prompt"), ("type", "example"), ("key", "Enter"),
          ("wait", "enter an http"), r.snap("wrong url"), ("key", "C-u"), ("type", f"{SUBS}/one"), ("key", "Enter"), WAIT_SUB, ("type", "Mine"), ("key", "Enter"),
          ("wait", "Change active"), ("key", "Enter"), want="Mine")
    r.run(f"masir sub add {SUBS}/one --name mine", exit=1, want="already exists")
    r.run("masir sub add notaurl", exit=1, want="http")
    r.run(f"masir sub add {SUBS}/one --name Two --interval 1", exit=1, want="5 to 43200")
    r.run("masir sub add 'vless://b831381d-6324-4d53-ad4f-8cda48b30811@example.com:443?security=tls#x'", ("wait", "Use it now"), ("key", "Right", "Enter"),
          want="to your servers")


@scenario("S03", "subs", "Providers that fail")
def s03(r):
    for path, want in (("status/404", "."), ("status/403", "."), ("status/500", "."), ("empty", "."), ("html", "."),
                       ("garbage", "."), ("unsupported", "(?i)can't use|unsupported|no server")):
        r.run(f"masir sub add {SUBS}/{path} --name bad", exit=1, want=want, timeout=60)
    r.run("masir sub add http://nope.invalid/x --name bad", exit=1, timeout=60)
    r.run(f"masir sub add http://{HOST}:1/x --name bad", exit=1, timeout=60)
    r.check("bad" not in r.quiet("masir sub list").stdout, "a failed subscription was saved")


@scenario("S04", "subs", "A slow provider, and giving up on it", needs="S01")
def s04(r):
    r.run(f"masir sub add '{SUBS}/slow?s=3' --name Slow", ("wait", "Change active|Set active"), r.snap("done"), ("key", "Enter"), want="Slow",
          frames="Fetching")
    r.run(f"masir sub add {SUBS}/hang --name Never", ("wait", "Fetching"), ("sleep", 1), ("key", "C-c"), exit=130, want="Cancelled", timeout=5)
    r.check(r.t.history().count("Cancelled") == 1, "Cancelled is shown more than once")
    r.term(width=50, height=24)
    r.run(f"masir sub add '{SUBS}/slow?s=2' --name AnotherSlowProviderWithALongName", ("wait", "Change active|Set active", 20), ("key", "Enter"))
    r.term()
    r.run(f"masir sub add '{SUBS}/slow?s=2.5' --name OneMoreSlowProviderWithALongName", ("wait", "Fetching"), ("sleep", 0.5), lambda t: t.resize(40, 24),
          ("wait", "Change active|Set active", 20), ("key", "Enter"))  # narrower while the spinner runs


@scenario("S05", "subs", "Names in Persian, emoji, CJK, very long, and with escape codes", needs="S01")
def s05(r):
    r.run(f"masir sub add {SUBS}/names", WAIT_SUB, ("key", "Enter"), ("wait", "Change active|Set active"), ("key", "Left"), ("key", "Enter"),
          ("wait", "enter confirm"), ("sleep", 1.5), r.snap("picker"), ("key", "Down", "Down"), r.snap("two down"), ("key", "Escape"), exit=130)
    r.run("masir sub list --nodes", want="[\ufe70-\ufefc]|فارسی")
    r.check("\x1b]0;" not in r.t.raw() and "\x1b[31mred" not in r.t.raw(), "a server's name sends its escape codes to the terminal")
    r.term(width=60, height=30)
    r.run("masir sub list --nodes")
    r.run("masir use", ("wait", "navigate"), ("sleep", 1), r.snap("60 columns"), ("key", "C-c"), exit=130)


@scenario("S06", "subs", "Three hundred servers: scroll, search, resize")
def s06(r):
    r.quiet("masir sub remove " + " ".join("'%s'" % s["name"] for s in json.loads(r.quiet("masir sub list --json").stdout)["subscriptions"]))
    add(r, "big")
    add(r, "good")
    r.run("masir use", ("wait", "enter confirm"), r.snap("open"), ("key", "End"), r.snap("End"), ("key", "PageUp", "Home"),
          ("key", "/"), ("type", "node 25"), r.snap("search"), ("key", "Escape"), ("key", "/"), ("type", "working"), ("wait", "Working one"),
          ("sleep", 1.5), r.snap("search 2"), ("key", "Enter"), want="Working one")
    r.run("masir use", ("wait", "enter confirm"), lambda t: t.resize(50, 30), ("sleep", 0.6), r.snap("narrower"),
          ("key", "Escape"), exit=130)
    copies = len(re.findall("Choose active", r.t.history()))
    r.check(copies <= 1, f"a narrower terminal shows {copies} copies of the picker")
    r.term()
    r.run("masir use", ("wait", "enter confirm"), lambda t: t.resize(70, 14), ("sleep", 0.6), r.snap("resized to 70x14"),
          ("key", "Down", "Down"), r.snap("moving after the resize"), lambda t: t.resize(100, 30), ("sleep", 0.6), r.snap("back to 100x30"),
          ("key", "Escape"), exit=130)
    # Lines that scrolled off a lower terminal come back with its height; nothing can erase them.
    r.run("masir use", ("wait", "enter confirm"), ("type", "q"), ("sleep", 0.2), r.snap("typing a letter"), ("key", "Escape"), exit=130)


@scenario("S07", "subs", "Switch by id, fastest, and in JSON", needs="S06")
def s07(r):
    ids = nodes(r)
    r.run(f"masir use {ids[0]}", want="switched to")
    r.run("masir use doesnotexist", exit=1, want=["doesnotexist", "masir server list"])
    r.run("masir use 'Working one'", want="switched to")
    r.quiet("masir sub remove 'Three hundred'")
    r.run("masir use --fastest", want=["Fastest", "ms"], timeout=60)
    r.run("masir use --fastest --json", want='"reason": "fastest"', timeout=60, never="Testing")
    r.run("masir use --json", exit=1)
    r.quiet("masir sub remove 'Good provider'")
    add(r, "dead")
    r.run("masir use --fastest", exit=1, want="No proxy responded", timeout=60)
    r.quiet("masir sub remove 'All dead'")


@scenario("S08", "subs", "Test servers")
def s08(r):
    add(r, "good")
    r.run("masir sub test", want=["ms", "error|timeout|refused"], timeout=60)
    r.run("masir sub test nope", exit=1, want="nope")
    r.run("masir sub test --json | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))'", want="^3", timeout=60)
    add(r, "big")
    r.run("masir sub test 'Three hundred'", ("wait", "Node"), ("key", "C-c"), exit=130, timeout=10, want="Cancelled")
    r.quiet("masir sub remove 'Three hundred'")


@scenario("S09", "subs", "Refresh one, all, and with a provider gone", needs="S08")
def s09(r):
    r.run("masir sub update", want="updated")
    add(r, "one")
    add(r, "names")
    r.run("masir sub update", want=["Updating 3", "config"])
    r.run("masir sub update nope", exit=1, want="nope")
    r.run("masir sub update 'one server'", want="updated")
    r.term(width=45, height=24)
    r.run("masir sub update")


@scenario("S10", "subs", "Expired and used-up subscriptions, connected")
def s10(r):
    r.quiet("masir sub remove 'One server' 'نام‌های فارسی' 'Good provider'")
    add(r, "expired")
    add(r, "quota")
    r.run("masir sub", want=["expired", "Used up", "51.00 GB / 50.00 GB"])
    r.run(f"masir use {nodes(r)[0]}")
    r.run("masir status", timeout=40)


@scenario("S11", "subs", "Connect in proxy mode, look around, disconnect")
def s11(r):
    r.fresh()
    r.quiet("masir settings set mixedPort 7895")
    r.run("masir connect --proxy", want=["No proxy selected", "Connected in proxy mode"], timeout=40)
    add(r, "good", use=True)
    r.run("masir connect --proxy", want="Connected in proxy mode", timeout=40)
    r.run("masir status", want=["Mixed Proxy", "Online"], timeout=40)
    r.run("masir mode proxy", want="proxy")
    r.run("curl -s -m 10 -o /dev/null -w '%{http_code}\\n' -x http://127.0.0.1:7895 https://www.gstatic.com/generate_204", want="204")
    r.run("masir rules test example.com", want="proxy")
    r.run("masir get-config | head -5", want="{")
    r.run("masir sub rm 'Good provider'", exit=(0, 1), want=".")
    r.run("masir status --no-check")
    r.run("masir disconnect", want="Disconnected")
    r.run("masir disconnect")


@scenario("S12", "subs", "Remove subscriptions")
def s12(r):
    r.fresh()
    r.run("masir sub remove", want="No subscriptions to remove")
    add(r, "good")
    add(r, "one")
    r.run("masir sub remove", ("wait", "Select subscriptions"), ("key", "Enter"), ("sleep", 0.6), r.snap("Enter with nothing picked"),
          ("key", "Space", "Enter"), ("wait", "Remove 1"), r.snap("question"), ("key", "Enter"), never="Removed")
    r.run("masir sub remove", ("wait", "Select subscriptions"), ("key", "Space", "Enter"), ("wait", "Remove 1"), ("key", "Left", "Enter"),
          want="Removed")
    r.run("masir sub remove nope", exit=1, want="nope")
    r.run("masir sub rm 'one server' 'one server'", want="Removed")


@scenario("S13", "subs", "The proxy port is taken")
def s13(r):
    r.quiet("masir settings set mixedPort 7896")
    r.run("python3 -m http.server 7896 --bind 127.0.0.1 >/dev/null 2>&1 & sleep 0.5")
    r.run("masir connect --proxy", exit=1, want=["7896", "masir settings set mixedPort"], timeout=40)
    r.run("masir status --no-check")
    r.run("kill %1; sleep 0.3", exit=None)
    r.run("masir connect --proxy", want="Connected", timeout=40)
    r.run("masir settings set mixedPort 7897", want="7897")
    r.run("masir disconnect", want="Disconnected")


@scenario("S14", "subs", "Servers of your own: add, share, copy, rename, edit, remove")
def s14(r):
    r.fresh()
    r.run("masir server share", exit=1, want="masir server add")
    r.run(f"masir server add 'socks://ZTJlOnNlY3JldA@{HOST}:18081#Home server'", ("wait", "Use it now"), ("key", "Enter"), want=["Added", "switched to"])
    r.run("masir server add 'tuic://x@example.com:443#Nope'", exit=1, want="can't use this server")
    r.run("masir server share 'home'", want="^socks://")
    r.run("masir server share home | head -1", want="^socks://")
    add(r, "one")
    r.run("masir server rename 'Working one' Mine", exit=1, want="masir server copy")
    r.run("masir server copy 'Working one' --name 'My copy'", want="My copy")
    r.run("masir server rename 'My copy' Renamed", want="Renamed")
    r.run("EDITOR='perl -pi -e s/18081/18082/' masir server edit Renamed", want="Saved")
    r.run("masir server share renamed | masir server add - --name Piped", want='Added "Piped"')
    r.run("masir server share renamed > ~/server.txt; masir server add --file ~/server.txt --name Filed --json", want='"name": "Filed"', never="socks://")
    r.run("masir server edit Filed </dev/null", exit=1, want="--file")
    r.run("masir server edit Filed --file ~/server.txt", exit=1, want=["can't use this JSON", "as it was"])
    r.run("masir server remove Piped Filed </dev/null", want=['Removed "Piped"', 'Removed "Filed"'])
    r.run("masir server copy 'Working one' --name 'Working one'", want="Added")
    r.run("masir server rename 'Working one' Twin", want="Renamed")  # mine, not the provider's
    r.run("masir server remove Twin", want="Removed")
    r.run(f"masir sub add 'socks://ZTJlOnNlY3JldA@{HOST}:18082#x' --interval 60", exit=1, want="never refreshed")
    r.run("masir server list", want=["Renamed", "Home server", "servers you added"])
    r.run("masir server remove", ("wait", "Select servers"), r.snap("remove"), ("key", "Space", "Enter"), ("wait", "can't be undone"), ("key", "Left", "Enter"),
          want="Removed")
    r.run("masir server remove nope", exit=1, want="nope")
    r.run("masir use one", want="switched to")


@scenario("S15", "subs", "Edit a subscription, and watch the traffic", needs="S14")
def s15(r):
    r.run("masir sub edit 'one server' --rename Office --interval 360", want=["Office", "every 6h"])
    r.run("masir sub edit Office", ("wait", "What do you want to change"), r.snap("menu"), ("key", "Down", "Enter"), ("wait", "New subscription URL"),
          ("type", f"{SUBS}/good"), ("key", "Enter"), want=["Saved", "3 servers"], timeout=20)
    r.run(f"masir sub edit Office --url {SUBS}/status/404", exit=1, want="no longer works")
    r.run("masir sub edit Office --interval default", want="Saved")
    r.run("masir sub edit nope --rename x", exit=1, want="nope")
    r.run("masir traffic", exit=1, want="masir connect")
    r.quiet("masir settings set mixedPort 7898; masir connect --proxy")
    r.run("masir traffic", ("wait", "Download: .*/s"), lambda t: r.quiet("curl -s -m 8 -o /dev/null -x http://127.0.0.1:7898 https://www.gstatic.com/generate_204"),
          ("sleep", 1.5), r.snap("live"), ("key", "C-c"), exit=(0, 130), want="Upload")
    r.run("masir traffic --json | head -1", want='"downloadBytes"')
    r.quiet("masir disconnect")


@scenario("S16", "subs", "Reorder subscriptions")
def s16(r):
    r.fresh()
    add(r, "good", name="a")
    add(r, "one", name="b")
    add(r, "names", name="c")

    def order():
        return [s["name"] for s in json.loads(r.quiet("masir sub list --json").stdout)["subscriptions"]]

    r.check(order() == ["a", "b", "c"], f"new subscriptions aren't last: {order()}")
    r.run("masir sub move c first", want="#1 of 3")
    r.run("masir sub move a before b", want="#2 of 3")
    r.run("masir sub move c down", want="#2 of 3")
    r.check(order() == ["a", "c", "b"], f"the order is {order()}")
    r.run("masir sub update a", want="updated")
    r.check(order() == ["a", "c", "b"], f"a refresh changed the order to {order()}")
    r.run("masir sub move c 9", exit=1, want="first, last, up, down")
    r.run("masir sub move c before nope", exit=1, want="nope")
    r.run("masir sub move nope last", exit=1, want="nope")


@scenario("S17", "subs", "Reorder the servers of a subscription, and go back to the provider's order")
def s17(r):
    r.fresh()
    add(r, "good", name="a")
    add(r, "dead", name="b")
    first, second, third = nodes(r)[:3]
    r.run(f"masir server move {third} first", want="#1 of 3")
    r.run(f"masir server move {first} down", want="#3 of 3")
    r.check(nodes(r)[:3] == [third, second, first], f"the order is {nodes(r)[:3]}")
    r.run(f"masir server move {first} before {second}", want="#2 of 3")
    r.run("masir sub update a", want="updated")
    r.check(nodes(r)[:3] == [third, first, second], f"a refresh changed the order to {nodes(r)[:3]}")
    r.run(f"masir server move {first} 9", exit=1, want="first, last, up, down")
    r.run(f"masir server move {first} before 'Dead 1'", exit=1, want="its own subscription")
    r.run("masir server move nope last", exit=1, want="nope")
    r.run("masir sub reset-order a", want="provider's order again")
    r.check(nodes(r)[:3] == [first, second, third], f"the reset left {nodes(r)[:3]}")
    r.run("masir sub reset-order a", want="are in the provider's order")


@scenario("S18", "subs", "Connect with a server that doesn't respond")
def s18(r):
    r.fresh()
    r.quiet("masir settings set mixedPort 7899")
    add(r, "dead", use=True)
    r.run("masir connect --proxy", exit=30, want=["active proxy doesn't respond", "masir stays on", "masir use --fastest", "masir disconnect"], timeout=60)
    r.run("masir status --no-check", want="Mixed Proxy")
    r.run("masir connect --proxy --no-check", want="Connected in proxy mode", never="Connectivity", timeout=40)
    r.run("masir disconnect", want="Disconnected")


# --- rules -------------------------------------------------------------------------------

@scenario("R01", "rules", "Add rules with flags, right and wrong")
def r01(r):
    r.fresh()
    r.run("masir rules add --domain geosite:category-ir -o direct", want="added")
    r.run("masir rules add --domain netflix.com --domain hulu.com -o proxy --name streaming", want="streaming")
    r.run("masir rules add --domain netflix.com -o block --name streaming", exit=1, want="already exists")
    r.run("masir rules add --ip 1.2.3.4/33 -o direct", exit=1, want="1.2.3.4/33")
    r.run("masir rules add --port 99999 -o direct", exit=1, want="99999")
    r.run("masir rules add --domain geosite:nosuchlist -o direct", exit=1, want="nosuchlist")
    r.run("masir rules add --domain x.com -o nowhere", exit=1, want="nowhere")
    r.run("masir rules add -o direct --name empty", ("wait", "What should this rule match"), ("key", "C-c"), exit=130)
    r.run("masir rules add --json '{bad' -o direct", exit=1, want="JSON")
    r.run("masir rules add --process curl -o direct --if-missing block", exit=1, want="--via")
    r.run("masir rules", want=["streaming", "default"])
    r.term(width=60, height=30)
    r.run("masir rules")


@scenario("R02", "rules", "The rule wizard, start to end")
def r02(r):
    r.run("masir rules add", ("wait", "What should this rule match"), r.snap("kinds"), ("key", "Down", "Space", "Enter"),
          ("wait", "Which websites"), r.snap("websites"), ("type", "openai"), ("sleep", 1), r.snap("search"), ("key", "Space"),
          r.snap("picked"), ("key", "Escape"), ("key", "Enter"), ("wait", "Where should"), r.snap("target"), ("key", "Enter"),
          ("wait", "Rule name"), r.snap("name"), ("key", "Enter"), want="added", timeout=30)
    r.run("masir rules add", ("wait", "What should this rule match"), ("key", "Enter"), ("sleep", 0.6), r.snap("nothing picked"),
          ("key", "C-c"), exit=130, want="Cancelled")
    r.run("masir rules add", ("wait", "What should this rule match"), ("key", "Down", "Down", "Down", "Space", "Enter"),
          ("wait", "Ports"), ("type", "abc"), ("key", "Enter"), ("sleep", 0.6), r.snap("wrong port"), ("key", "C-u"), ("type", "8443"), ("key", "Enter"),
          ("wait", "Where should"), ("key", "Down", "Enter"), ("sleep", 1), r.snap("pin without subscriptions"), exit=1, want="masir sub add")
    r.term(width=50, height=20)
    r.run("masir rules add", ("wait", "What should this rule"), ("key", "Down", "Down", "Down"), r.snap("50 columns"), ("key", "C-c"), exit=130)
    copies = r.t.history().count("What should this rule")
    r.check(copies <= 2, f"the wizard is drawn {copies} times in a 50-column terminal")


@scenario("R03", "rules", "Edit a rule from the menu", needs="R01")
def r03(r):
    r.run("masir rules edit nosuch", exit=1, want="nosuch")
    r.run("masir rules edit streaming", ("wait", "What do you want to change"), r.snap("menu"), ("key", "Down", "Down", "Down", "Enter"),
          ("wait", "Rule name"), r.snap("name prompt"), ("type", "video"), ("key", "Enter"), ("wait", "unsaved"), r.snap("unsaved"),
          ("key", "Enter"), want=["Rule updated", "video"])
    r.run("masir rules edit video", ("wait", "What do you want"), ("key", "Down", "Down", "Enter"), ("wait", "Where should it go"),
          r.snap("position"), ("key", "Enter"), ("wait", "unsaved"), ("key", "Enter"), want="Rule updated")
    r.run("EDITOR=false masir rules edit video", ("wait", "What do you want"), ("key", "Down", "Down", "Down", "Down", "Enter"), ("sleep", 0.8),
          r.snap("editor fails"), ("key", "Escape"), exit=(0, 130))
    r.run("EDITOR=\"perl -pi -e s/hulu/disney/\" masir rules edit video", ("wait", "What do you want"),
          ("key", "Down", "Down", "Down", "Down", "Enter"), ("wait", "unsaved"), ("key", "C-c"), exit=130)
    r.run("masir rules edit video --domain hbo.com --append -o direct", want="hbo.com")
    r.run("masir rules edit video --rename iran", want="iran")
    r.run("masir rules edit iran", ("wait", "What do you want"), ("key", "Down", "Down", "Down", "Enter"), ("wait", "Rule name"), ("key", "Tab"),
          ("type", "2"), r.snap("Tab, then 2"), ("key", "Enter"), ("wait", "unsaved"), ("key", "Escape"), exit=130)


@scenario("R04", "rules", "Turn off, turn on, check, test, remove", needs="R03")
def r04(r):
    r.run("masir rules disable iran", want="Turned off 1 rule")
    r.run("masir rules", want="off")
    r.run("masir rules enable", ("wait", "turned on"), ("key", "Space", "Enter"), want="Turned on 1 rule")
    r.run("masir rules enable iran")
    r.run("masir rules disable nosuch", exit=1, want="nosuch")
    r.run("masir rules check", want="can run")
    r.run("masir rules test netflix.com", exit=1, want="masir connect")
    r.run("masir rules remove nosuch", exit=1, want="nosuch")
    r.run("masir rules remove", ("wait", "Select rules"), ("key", "Space", "Enter"), ("wait", "can't be undone"), ("key", "Left", "Enter"),
          exit=(0, 1), want="Removed")
    r.run("masir rules rm iran", exit=(0, 1), want="(?i)removed|no rule")


@scenario("R05", "rules", "Reorder rules, and turn them all off")
def r05(r):
    r.fresh()
    for name in ("a", "b", "c"):
        r.quiet(f"masir rules add --domain {name}.com -o direct --name {name}")
    r.run("masir rules move c first", want="#1 of 3")
    r.run("masir rules move c 2", want="#2 of 3")
    r.run("masir rules move c down", want="#3 of 3")
    r.run("masir rules move c up", want="#2 of 3")
    r.run("masir rules move c before a", want="#1 of 3")
    r.run("masir rules move c before b", want="#2 of 3")
    r.run("masir rules move c before nope", exit=1, want="nope")
    order = re.findall(r"^\d\. (\w+)", r.run("masir rules"), re.M)
    r.check(order == ["a", "c", "b", "default"], f"the order is {order}")
    r.run("masir rules move c 9", exit=1, want="1 to 3")
    r.run("masir rules move nope last", exit=1, want="nope")
    r.run("masir rules disable --all --reason later", exit=1, want="can't be used with --all")
    r.run("masir rules disable --all", want="All rules are off")
    r.run("masir rules", want="All rules are off")
    r.run("masir status --no-check", want="Rules: +OFF")
    r.run("masir rules enable --all", want="Rules are on")


@scenario("R06", "rules", "A rule that can't run, found while connecting")
def r06(r):
    r.fresh()
    r.quiet("masir rules add --domain geosite:category-ir -o direct --name iran; masir rules add --domain a.com -o direct --name fine; masir daemon stop")
    sh(f"perl -pi -e s/category-ir/nosuchlist/ '{machine.config_dir(r.home)}/routing.json'")
    r.run("masir connect --proxy", ("wait", "Turn these rules off"), ("sleep", 1), r.snap("question"), ("key", "Left", "Enter"), exit=(0, 1), timeout=30)
    asking = [s for at, s in r.t.frames if "◆ Turn these rules off" in s]  # answered, it is ◇, and connecting goes on
    r.check(asking and not any(re.search("[◒◐◓◑] Connecting", s) for s in asking), "a spinner draws over the question")
    r.quiet("masir disconnect")


# --- the service and sudo ----------------------------------------------------------------

def password(text=PASSWORD):
    return [("sleep", 1.2), ("type", text), ("key", "Enter")]


def prompt_visible(r, what):
    """The password prompt has to stay on the screen while sudo waits, on a line of its own."""
    def act(t):
        shots = []
        for _ in range(20):
            t.sleep(0.1)
            shots.append(t.screen())
        seen = sum(bool(re.search(ASKS, s)) for s in shots)
        r.check(seen == len(shots), f"{what}: the password prompt is hidden (visible in {seen} of {len(shots)} looks at the screen)")
        lines = [l for l in shots[-1].split("\n") if re.search(ASKS, l)]
        r.check(not lines or not re.search(r"[◒◐◓◑]|\.\.\.?\[", lines[0]), f"{what}: the prompt shares a line with the spinner: {lines[:1]}")
        r.snap(f"{what}: while sudo waits")(t)
    return act


@scenario("V01", "service", "Connect in TUN mode without the service: sudo, wrong password, giving up")
def v01(r):
    r.fresh()
    add(r, "good", use=True)
    r.run("masir connect", ("wait", ASKS), prompt_visible(r, "connect"), ("type", "wrong"), ("key", "Enter"), ("sleep", 4),
          r.snap("after a wrong password"), ("type", PASSWORD), ("key", "Enter"), want=["Elevated", "Connected in TUN mode"], timeout=60)
    r.run("masir status", want=["TUN", "privileged"], timeout=40)
    r.run("masir disconnect", want="Disconnected")
    r.run("masir daemon stop", want="stopped")
    r.term()
    r.run("masir connect", ("wait", ASKS), ("sleep", 0.5), ("key", "C-c"), exit=(1, 130), timeout=20)


@scenario("V02", "service", "Install the service, answering its question", needs="V01")
def v02(r):
    r.run("masir daemon enable", ("wait", "Stop it and install"), r.snap("question"), ("key", "Right", "Enter"), exit=1, want="Nothing was installed")
    r.run("masir daemon enable", ("wait", "Stop it and install"), ("key", "Enter"), ("wait", ASKS), prompt_visible(r, "daemon enable"),
          ("type", PASSWORD), ("key", "Enter"), want="installed as a system service", timeout=60)
    r.run("masir status --no-check", want="service")
    r.run("masir daemon enable", ("wait", "Stop it and install"), ("key", "Enter"), exit=(0, 1), timeout=60)


@scenario("V03", "service", "Restart the service: the password prompt under the spinner", needs="V02")
def v03(r):
    for word in ("reload", "start"):
        r.term()
        if word == "start":
            r.run("masir daemon stop", want="stopped")
        r.run(f"masir daemon {word}", ("wait", "ing the masir service"), prompt_visible(r, f"daemon {word}"), ("type", PASSWORD),
              ("key", "Enter"), want="(?i)service (restarted|is running)", timeout=40)
    r.term()
    r.run("masir daemon restart", ("wait", "ing the masir service"), ("sleep", 1), ("type", "wrong"), ("key", "Enter"), ("sleep", 4),
          r.snap("after a wrong password"), ("type", PASSWORD), ("key", "Enter"), timeout=40, frames="(?i)try again|incorrect")
    r.term()
    r.run("masir daemon restart", ("wait", "ing the masir service"), ("sleep", 1.5), ("key", "C-c"), exit=130, timeout=20, want="Cancelled")
    r.term(width=60, height=24)
    r.run("masir daemon restart", ("wait", "ing the masir"), *password(), timeout=40)


@scenario("V04", "service", "A stopped service, and what the advice leads to", needs="V02")
def v04(r):
    r.term()
    r.run("masir daemon stop", want="stopped")
    r.run("masir status", want="not running")
    advice = "masir connect" in r.t.history()
    out = r.run("masir connect", exit=(0, 1), timeout=20)
    r.check(not (advice and "isn't running" in out), "status advises `masir connect` for a stopped service, and connect refuses")
    r.run("masir sub", exit=(0, 1))
    r.run("masir daemon start", ("wait", "ing the masir service"), *password(), want="running", timeout=40)
    pid = machine.service_pid()
    r.run("masir daemon start", exit=0, timeout=40, want="already running")
    r.check(pid not in ("", "0"), "the service has no process after `daemon start`")
    r.check(pid == machine.service_pid(), "`daemon start` restarts a service that already runs")


@scenario("V05", "service", "TUN through the service: connect, inspect, disconnect", needs="V02")
def v05(r):
    r.term()
    r.run("masir connect", want="Connected in TUN mode", timeout=60, never="sudo")
    r.run("masir status", want=["TUN", "Local DNS"], timeout=40)
    lookup = "dscacheutil -q host -a name example.com" if MAC else "timeout 6 getent ahostsv4 example.com"
    r.run(lookup, want="example.com")  # names resolve through the tunnel
    r.run("masir doctor", exit=(0, 1, 2), timeout=60)
    r.run("masir rules test example.com", want="Goes to")
    r.run("masir connect --proxy", want="Connected in proxy mode", timeout=60)
    r.run("masir disconnect", want="Disconnected")
    r.run("masir connect", want=["Connected in TUN mode", "Online"], timeout=60)  # a second time in the same daemon
    r.run("curl -s -m 6 -o /dev/null -w '%{http_code}\\n' https://1.1.1.1/", want="^[23]")
    r.run("masir disconnect", want="Disconnected")
    r.run("masir logs --no-follow -n 10")


REMOTE = {"SSH_CONNECTION": "192.0.2.7 51000 198.51.100.1 22"}  # an address nobody has


@scenario("V10", "service", "Connect from a remote session: no answer, the code, giving up", needs="V02")
def v10(r):
    def saved():
        with open(f"{machine.config_dir(r.home)}/settings.json") as f:
            return json.load(f)["power"]

    def type_code(t):
        t.type(re.search(r"Type (\d{3}) to keep", t.screen()).group(1))
        t.key("Enter")

    code = ("wait", r"Type \d{3} to keep", 30)
    r.quiet("masir disconnect")
    r.term(env=REMOTE)
    # Keys pressed at a screen that seems frozen, then nothing.
    r.run("masir connect --confirm-within 6", code, r.snap("question"), ("key", "Enter"), ("type", "y"), ("key", "Enter"),
          ("wait", "press Esc"), r.snap("after y"), exit=31, want=["remote session", "within 6 seconds", "so is masir"], timeout=30)
    r.run("masir status --no-check", want="masir is off")
    r.run("masir connect", code, ("key", "Escape"), exit=130, want="The tunnel is off")
    r.run("masir connect", code, lambda t: r.check(not saved(), "a tunnel nobody confirmed is saved as on"), type_code,
          want=["Connected in TUN mode", "Confirmed", "Online"], timeout=60)
    r.check(saved(), "a confirmed tunnel isn't saved")
    r.run("masir connect", want="Connected in TUN mode", never="to keep the tunnel", timeout=60)  # it is on already
    r.run("masir disconnect", want="Disconnected")
    # The terminal closes, which is what a dead SSH session comes to in the end.
    t = r.term(env=REMOTE)
    t.start("masir connect --confirm-within 60")
    t.wait(*code[1:])
    t.close()
    time.sleep(4)
    r.term(env=REMOTE)
    r.run("masir status --no-check", want="masir is off")
    out = r.quiet(f"SSH_CONNECTION='{REMOTE['SSH_CONNECTION']}' masir connect")
    r.check(out.returncode == 31 and "cut this session off" in out.stderr, f"without a terminal: exit {out.returncode}: {out.stderr}")
    r.check(not saved(), "a tunnel that cut the session off is saved as on")
    r.run("masir connect --yes", want="Connected in TUN mode", never="to keep the tunnel", timeout=60)
    r.run("masir disconnect", want="Disconnected")


@scenario("V11", "service", "Start the service from a remote session, with a saved tunnel", needs="V02")
def v11(r):
    def tunnel_saved():
        with open(f"{machine.config_dir(r.home)}/settings.json") as f:
            s = json.load(f)
        r.check(s["power"], "masir is saved as off")
        return s["tun"]

    def type_code(t):
        t.type(re.search(r"Type (\d{3}) to keep", t.screen()).group(1))
        t.key("Enter")

    code = ("wait", r"Type \d{3} to keep", 40)
    asks = [("wait", ASKS), ("type", PASSWORD), ("key", "Enter")]
    for command in ("start", "restart", "enable"):
        r.term(env=REMOTE)
        r.quiet("masir connect --yes --no-check && masir daemon stop")
        r.check(tunnel_saved(), "setup: the tunnel is saved as on")
        r.run(f"masir daemon {command} --confirm-within 6", *asks, code, r.snap(command), ("key", "Enter"), exit=31,
              want=["remote session", "within 6 seconds", "The tunnel stays off until"], timeout=60)
        r.check(not tunnel_saved(), "a tunnel nobody confirmed comes back at the next start")
        r.run("masir daemon start", want="already running")  # nothing starts, so nothing is asked
    r.quiet("masir connect --yes --no-check && masir daemon stop")
    r.run("masir daemon start", code, type_code, want=["The tunnel is on", "Confirmed"], timeout=60)
    r.check(tunnel_saved(), "a confirmed tunnel isn't saved")
    r.run("masir daemon restart", want="Service restarted", never="to keep the tunnel", timeout=60)  # it is up already
    r.quiet("masir daemon stop")
    r.term()
    r.run("masir daemon start", *asks, want="service is running", never="to keep the tunnel", timeout=60)  # not remote
    r.run("masir disconnect", want="Disconnected")


@scenario("V06", "service", "Run with sudo by habit", needs="V02")
def v06(r):
    r.term()
    r.run("sudo masir connect", ("wait", ASKS), ("type", PASSWORD), ("key", "Enter"), exit=1, want="without sudo")
    r.run("sudo masir status", exit=1, want="without sudo")
    r.run("sudo masir daemon restart", want="(?i)restarted|running", timeout=40)
    r.run("masir daemon rollback", exit=1, want="previous version")
    r.run("masir daemon label", exit=(0, 1), timeout=40)


@scenario("V07", "service", "The service crashes while masir is used", needs="V02")
def v07(r):
    r.term()
    r.run("masir use", ("wait", "enter confirm"), lambda t: machine.service_stop(), ("sleep", 1), r.snap("daemon gone"),
          ("key", "Enter"), exit=1, timeout=20)
    machine.service_start()
    time.sleep(2)
    r.run("masir logs", ("wait", "Ctrl-C"), lambda t: machine.service_restart(), ("sleep", 3), r.snap("after a restart"), ("key", "C-c"),
          exit=(0, 130))


@scenario("V08", "service", "Remove the service", needs="V02")
def v08(r):
    r.term()
    r.run("masir daemon disable", ("wait", ASKS), prompt_visible(r, "daemon disable"), ("key", "C-c"), exit=(1, 130), timeout=20)
    r.check(machine.service_installed(), "the service went although sudo was refused")
    r.run("masir daemon disable", ("wait", ASKS), *password(), want="removed", timeout=60)
    r.run("masir status", want="not running")


@scenario("V09", "service", "A user who may not use sudo, and a system without it")
def v09(r):
    machine.allow_sudo("e2e-service", False)
    try:
        r.term()
        def answer(t):  # classic sudo asks for the password first, sudo-rs refuses at once
            if t.running():
                t.type(PASSWORD)
                t.key("Enter")

        r.run("masir daemon enable", ("sleep", 1.5), answer, ("sleep", 1), exit=1, timeout=20, want="masir|administrator")
        r.run("PATH=/usr/local/bin masir daemon enable", exit=1, timeout=20, want="neither sudo nor doas is installed")
        r.fresh()
        add(r, "good", use=True)
        r.run("PATH=/usr/local/bin masir connect", exit=1, timeout=20, want="neither sudo nor doas is installed")
    finally:
        machine.allow_sudo("e2e-service", True)


@scenario("V11", "service", "Linux: a system with doas instead of sudo")
def v11(r):
    if MAC:
        return  # it has no doas
    machine.doas_only("e2e-service", True)
    try:
        r.fresh()
        add(r, "good", use=True)
        r.run("masir connect", ("wait", ASKS), prompt_visible(r, "connect"), ("type", "wrong"), ("key", "Enter"), exit=1,
              want="doas didn't accept the password", timeout=20)
        r.run("masir connect", ("wait", ASKS), *password(), want=["doas asks for your password", "Connected in TUN mode"], timeout=60)
        r.run("masir daemon enable", ("wait", "Stop it and install"), ("key", "Enter"), ("wait", ASKS), prompt_visible(r, "daemon enable"),
              *password(), want="installed as a system service", timeout=60)
        r.run("masir daemon restart", ("wait", ASKS), prompt_visible(r, "daemon restart"), *password(), want="(?i)service restarted", timeout=40)
        r.run("masir daemon restart", ("wait", ASKS), ("key", "C-c"), exit=130, timeout=20, want="Cancelled")
        r.run("masir status --no-check", want="service")
        r.run("doas masir status", ("wait", ASKS), *password(), exit=1, want="without doas")
        r.run("doas masir connect", exit=1, want="without doas")  # `persist`: the same shell isn't asked twice
        r.run("masir daemon disable", ("wait", ASKS), *password(), want="removed", timeout=60)
    finally:
        machine.doas_only("e2e-service", False)


@scenario("V12", "service", "Linux: sudo refuses the account, and doas allows it")
def v12(r):
    if MAC:
        return
    machine.allow_sudo("e2e-service", False)
    machine.doas_rule("e2e-service", "permit persist")
    try:
        r.fresh()
        add(r, "good", use=True)
        switched = "sudo doesn't allow this account, so masir uses doas."
        r.run("masir connect", ("wait", r"doas \("), prompt_visible(r, "connect"), *password(),
              want=["doas asks for your password", switched, "Connected in TUN mode"], never=r"\[sudo", timeout=60)
        r.run("masir daemon enable", ("wait", "Stop it and install"), ("key", "Enter"), ("wait", r"doas \("), *password(),
              want=[switched, "installed as a system service"], never=r"\[sudo", timeout=60)
        r.run("masir daemon restart", ("wait", r"doas \("), *password(), want=[switched, "(?i)service restarted"], never=r"\[sudo", timeout=40)
        machine.doas_rule("root", "permit")
        r.run("masir daemon restart", exit=1, want=["Neither sudo nor doas allows this account", "masir daemon restart"], timeout=20)
        machine.doas_rule("e2e-service", "permit persist")
        r.run("masir daemon disable", ("wait", r"doas \("), *password(), want="removed", never=r"\[sudo", timeout=60)
    finally:
        machine.doas_rule("e2e-service", None)
        machine.allow_sudo("e2e-service", True)


# --- updates -----------------------------------------------------------------------------

def server(mode):
    with open(f"{RELEASES}/mode", "w") as f:
        f.write(mode)


@scenario("U01", "updates", "Check for a release: there is one, declined, unreachable, limited")
def u01(r):
    server("")
    r.fresh()
    r.run("masir update --check", want=["0.99.1", "available"])
    r.run("masir update", ("wait", "Install masir"), r.snap("question"), ("key", "Right", "Enter"), exit=(0, 1, 130))
    r.run("masir update", ("wait", "Install masir"), ("key", "C-c"), exit=130, want="Cancelled")
    r.run("masir update </dev/null", exit=1, want="--yes")
    for mode in ("ratelimit", "down"):
        server(mode)
        r.run("masir update --check", exit=1, want="(?i)couldn't check", never="subscription", timeout=60)
    server("")
    r.run("masir update pause", exit=1, want="(?i)no update is in progress")
    r.run("masir update status")


@scenario("U02", "updates", "Geo data: slow download, pause, resume, stop, leave and come back")
def u02(r):
    r.fresh()
    server("slow")
    r.run("masir update geo", ("wait", ASKS), *password(), ("wait", "%"), r.snap("downloading"), ("key", "C-c"), exit=(0, 130), want="masir update status")
    r.run("masir update pause", want="Paused")
    r.run("masir update status", want="(?i)paused")
    r.run("masir update resume", ("wait", "%"), ("sleep", 0.5), ("key", "C-c"), exit=(0, 130))
    r.run("masir update stop", want="Stopped")
    r.term(width=60, height=20)
    r.run("masir update geo", ("wait", "%"), ("sleep", 1), r.snap("60 columns"), lambda t: server(""), exit=0, timeout=60)
    server("")
    r.term()
    r.run("masir update geo", timeout=60)


@scenario("U03", "updates", "A damaged download", needs="U02")
def u03(r):
    server("badsum")
    r.run("masir update --yes", exit=1, want="verify", timeout=60)
    server("")


@scenario("U04", "updates", "Update masir with the service, sudo at the end")
def u04(r):
    r.fresh()
    r.term()
    r.run("masir daemon enable", ("wait", ASKS), *password(), want="installed", timeout=60)
    r.term()
    r.run("masir update", ("wait", "Install masir"), ("key", "Enter"), ("wait", ASKS, 30), prompt_visible(r, "update"),
          ("type", PASSWORD), ("key", "Enter"), want="0.99.1", timeout=30)
    r.show_frames("the steps", "Downloading|Starting|sudo")
    r.run("masir version", want=["masir 0.99.1", "daemon 0.99.1"])
    r.run("masir update", want="latest version")
    r.term()  # a new terminal: sudo asks again
    r.run("masir daemon rollback", ("wait", ASKS), prompt_visible(r, "daemon rollback"), ("type", PASSWORD), ("key", "Enter"),
          want="previous masir version", timeout=60)
    r.run("masir version", want="daemon 0.99.0")
    sh("install -m 0755 /opt/e2e/bin/masir-0.99.0 /usr/local/bin/masir")


@scenario("U05", "updates", "Update without the service: a root-owned copy")
def u05(r):
    r.fresh()
    r.check(r.quiet("masir connect --proxy --no-check && masir daemon stop").returncode == 0, "setup: masir was on when it last ran")
    r.term()
    r.run("masir update --yes", ("wait", ASKS), r.snap("before the download"), *password(), want="0.99.1 is installed", timeout=60)
    r.run("masir version", want=["masir 0.99.1", "daemon 0.99.1"])
    r.run("masir status --no-check", want="masir is off")  # an update doesn't turn it on
    sh("install -m 0755 /opt/e2e/bin/masir-0.99.0 /usr/local/bin/masir")


@scenario("U06", "updates", "Linux: update masir and the service with doas, asked once")
def u06(r):
    if MAC:
        return
    r.fresh()
    machine.doas_only("e2e-updates", True, "permit")  # a second question would show
    try:
        r.run("masir daemon enable", ("wait", ASKS), *password(), want="installed", timeout=60)
        r.run("masir update", ("wait", "Install masir"), ("key", "Enter"), ("wait", ASKS, 30), prompt_visible(r, "update"),
              ("type", PASSWORD), ("key", "Enter"), want="0.99.1", timeout=30)
        r.show_frames("the steps", "Downloading|Starting|doas")
        r.run("masir version", want=["masir 0.99.1", "daemon 0.99.1"])
        r.run("masir daemon rollback", ("wait", ASKS), *password(), want="previous masir version", timeout=60)
    finally:
        machine.doas_only("e2e-updates", False)
        sh("install -m 0755 /opt/e2e/bin/masir-0.99.0 /usr/local/bin/masir")

#!/usr/bin/env python3
"""Runs the command-line scenarios inside a disposable Linux guest, as root.

  run.py --out DIR [--only S03,V02 | --only subs] [--list]

A scenario is what a person does: commands typed in a terminal, keys pressed at the prompts,
and what must (and must never) be on the screen. Each group has its own user and daemon, so
the groups run at the same time; the service and update groups change the machine and run
after them, one by one. DIR gets a transcript per scenario and report.md.
"""
import argparse
import os
import pwd
import re
import shutil
import subprocess
import sys
import threading
import time
import traceback

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from term import Term, Timeout  # noqa: E402

PASSWORD = "e2e-pass"
SCENARIOS = []
NEEDS = {}
SUBS = os.environ.get("E2E_SUBS", "http://192.168.5.2:18080")
RELEASES = os.environ.get("E2E_RELEASES", "/opt/e2e/releases")


def scenario(ident, group, title, needs=None):
    """Registers a scenario. needs is the one whose result it starts from: choosing this one
    runs that one first."""
    def wrap(fn):
        SCENARIOS.append((ident, group, title, fn))
        NEEDS[ident] = needs
        return fn
    return wrap


def selected(only):
    """The ids to run for a comma-separated list of ids and groups; empty means all."""
    chosen = {x for x in only.split(",") if x}
    ids = {i: g for i, g, _, _ in SCENARIOS}
    unknown = chosen - set(ids) - set(ids.values())
    if unknown:
        sys.exit(f"no scenario or group is called {', '.join(sorted(unknown))}; --list shows them")
    wanted = {i for i, g in ids.items() if not chosen or i in chosen or g in chosen}
    for i in list(wanted):
        while i := NEEDS[i]:
            wanted.add(i)
    return wanted


def sh(cmd, **kw):
    return subprocess.run(cmd, shell=True, capture_output=True, text=True, **kw)


class Run:
    """One scenario: its terminal, its checks and its transcript."""

    def __init__(self, ident, group, title, user, work):
        self.ident, self.group, self.title, self.user, self.work = ident, group, title, user, work
        self.home = pwd.getpwnam(user).pw_dir
        self.uid = pwd.getpwnam(user).pw_uid
        self.failures, self.text, self.terms, self.checks = [], [], [], 0
        self.t = None

    def term(self, **kw):
        self.t = Term(self.user, self.work, **kw)
        self.terms.append(self.t)
        return self.t

    def check(self, ok, what):
        self.checks += 1
        if not ok:
            self.failures.append(what)
            self.text.append(f"  ✖ {what}")
        return ok

    def quiet(self, args, timeout=60):
        """masir run by a script: no terminal. Used to set up and to read the state back."""
        return subprocess.run(["runuser", "-u", self.user, "--", "env", "-i", f"HOME={self.home}",
                               f"USER={self.user}", "PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C.UTF-8",
                               f"XDG_RUNTIME_DIR=/run/user/{self.uid}", "sh", "-c", args],
                              capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)

    def fresh(self):
        """Back to a user who has never run masir. An installed service goes too."""
        if os.path.exists("/etc/systemd/system/masird.service"):
            sh("systemctl disable --now masird.service; rm -f /etc/systemd/system/masird.service; "
               "rm -rf /usr/local/lib/masir; systemctl daemon-reload")
        # The session daemon runs as root. [d] keeps the pattern from matching the shell that
        # runs pkill, which has it on its own command line.
        mine = f"-u {self.uid} -x masir", f"-f '[d]aemon run --user {self.uid}( |$)'"
        for signal in ("-TERM", "-KILL"):
            for who in mine:
                sh(f"pkill {signal} {who}")
            for _ in range(20):
                if all(sh(f"pgrep {who}").returncode for who in mine):
                    break
                time.sleep(0.1)
        shutil.rmtree(f"{self.home}/.config/masir", ignore_errors=True)

    def run(self, command, *acts, exit=0, want=(), never=(), timeout=30, frames=(), clean=True):
        """Type command, act (("wait", re) / ("key", ...) / ("type", text) / callables), and
        check the exit status, what the screen holds at the end (want, never), what it
        held at some moment (frames), and what every command must respect."""
        t = self.t or self.term()
        t.start(command)
        problem = None
        try:
            for act in acts:
                if callable(act):
                    act(t)
                elif act[0] == "wait":
                    t.wait(act[1], act[2] if len(act) > 2 else 15)
                elif act[0] == "key":
                    t.key(*act[1:])
                elif act[0] == "type":
                    t.type(act[1])
                    t.sleep(0.15)
                elif act[0] == "sleep":
                    t.sleep(act[1])
            code = t.finish(timeout)
        except Timeout as e:
            problem = f"never happened: {e}"
            code = None
        history = t.history()
        self.text += [f"\n$ {command}    [{t.width}x{t.height}]"]
        self.checks += 1
        if problem:
            self.record_frames(t)
        self.text += ["  | " + l for l in history.split("\n")[1:]]
        self.text.append(f"  = exit {code}, {time.time() - t.begun:.1f}s, keys: {', '.join(t.log[1:]) or 'none'}")
        if problem:
            self.check(False, f"`{command}`: {problem}")
            self.recover(t)
            return history
        if exit is not None:
            ok = code in exit if isinstance(exit, tuple) else code == exit
            self.check(ok, f"`{command}`: exit {code}, want {exit}")
        flat = re.sub(r"\n│? *", " ", history)
        for w in ([want] if isinstance(want, str) else want):
            self.check(re.search(w, history, re.M) or re.search(w, flat), f"`{command}`: missing on screen: {w}")
        for n in ([never] if isinstance(never, str) else never):
            self.check(not re.search(n, history, re.M), f"`{command}`: must not be on screen: {n}")
        for f in ([frames] if isinstance(frames, str) else frames):
            self.check(any(re.search(f, s, re.M) for _, s in t.frames), f"`{command}`: never seen: {f}")
        if clean:
            for fault in t.faults(leaks="masir logs" not in command):  # a log is technical
                self.check(False, f"`{command}`: {fault}")
        return history

    def record_frames(self, t, limit=8):
        self.text.append(f"  ({len(t.frames)} frames; the last {limit}:)")
        for at, s in t.frames[-limit:]:
            self.text.append(f"  -- {at}s")
            self.text += ["  : " + l for l in s.split("\n") if l.strip()]

    def show_frames(self, title, pick=None):
        """Put moments of the last command in the transcript, for a person to read."""
        self.text.append(f"  ({title})")
        for at, s in self.t.frames:
            if pick is None or re.search(pick, s, re.M):
                self.text.append(f"  -- {at}s")
                self.text += ["  : " + l for l in s.split("\n") if l.strip()]

    def snap(self, title):
        def act(t):
            t.sleep(0.1)
            self.text.append(f"  ({title})")
            self.text += ["  : " + l for l in t.screen().split("\n") if l.strip()]
        return act

    def recover(self, t):
        for k in ("C-c", "C-c", "Escape", "C-c"):
            t.key(k, pause=0.3)
        if t.running():
            sh(f"pkill -9 -P {t.pid()}")
        try:
            t.wait(lambda: not t.running(), 5)
        except Timeout:
            t.close()
            self.t = None

    def close(self):
        for t in self.terms:
            t.close()


def setup_user(name, sudoer):
    if sh(f"id {name}").returncode:
        sh(f"useradd -m -s /bin/bash {name}")
    sh(f"echo '{name}:{PASSWORD}' | chpasswd")
    sh(f"usermod -aG sudo {name}" if sudoer else f"gpasswd -d {name} sudo")
    sh(f"loginctl enable-linger {name}")
    for _ in range(50):
        if os.path.isdir(f"/run/user/{pwd.getpwnam(name).pw_uid}"):
            break
        time.sleep(0.1)


def run_group(group, wanted, out, results, lock):
    try:
        run_scenarios(group, wanted, out, results, lock)
    except Exception as e:  # its user or its first cleanup failed: nothing of it was tested
        with lock:
            print(f"FAIL  {group}: the group couldn't run", flush=True)
            traceback.print_exc()
            results.append((group, "the group couldn't run", 0, [f"{type(e).__name__}: {e}"]))


def run_scenarios(group, wanted, out, results, lock):
    user = f"e2e-{group}"
    setup_user(user, group in ("service", "updates"))
    work = f"/tmp/e2e-{group}"
    shutil.rmtree(work, ignore_errors=True)
    os.makedirs(work, mode=0o755)
    Run("", group, "", user, work).fresh()  # nothing left from an earlier run
    for ident, g, title, fn in SCENARIOS:
        if g != group or ident not in wanted:
            continue
        r = Run(ident, g, title, user, work)
        began = time.time()
        try:
            fn(r)
        except Exception as e:  # the scenario itself broke: say so, go on with the next
            r.check(False, f"scenario stopped: {type(e).__name__}: {e}")
            r.text.append(traceback.format_exc())
        finally:
            r.close()
        slug = re.sub(r"[^a-z0-9]+", "-", title.lower()).strip("-")[:60]
        with open(f"{out}/{ident}-{slug}.txt", "w") as f:
            f.write(f"{ident} {title}\n" + "\n".join(r.text) + "\n")
        with lock:
            print(f"{'FAIL' if r.failures else 'PASS'}  {ident}  {title}  ({time.time() - began:.0f}s)", flush=True)
            for x in r.failures:
                print(f"        ✖ {x}", flush=True)
            results.append((ident, title, r.checks, r.failures))


def main():
    import scenarios  # noqa: F401  registers them
    p = argparse.ArgumentParser()
    p.add_argument("--out", default="/tmp/e2e-out")
    p.add_argument("--only", default="")
    p.add_argument("--list", action="store_true")
    a = p.parse_args()
    wanted = selected(a.only)
    if a.list:
        for i, g, title, _ in SCENARIOS:
            if i in wanted:
                print(f"{i}  {g:9} {title}" + (f"  (after {NEEDS[i]})" if NEEDS[i] else ""))
        return 0
    os.makedirs(a.out, exist_ok=True)
    results, lock = [], threading.Lock()
    groups = list(dict.fromkeys(g for i, g, _, _ in SCENARIOS if i in wanted))
    alone = [g for g in groups if g in ("service", "updates")]
    threads = [threading.Thread(target=run_group, args=(g, wanted, a.out, results, lock)) for g in groups if g not in alone]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    for g in alone:
        run_group(g, wanted, a.out, results, lock)
    results.sort()
    with open(f"{a.out}/report.md", "w") as f:
        f.write("| Scenario | Checks | Result |\n|---|---|---|\n")
        for ident, title, checks, failures in results:
            shown = "<br>".join(x.replace("|", "\\|") for x in failures)
            f.write(f"| {ident} {title} | {checks} | {'✖ ' + shown if failures else '✔'} |\n")
    bad = sum(1 for r in results if r[3])
    print(f"\n{len(results) - bad} scenarios passed, {bad} failed; transcripts in {a.out}")
    return 1 if bad else 0


if __name__ == "__main__":
    # scenarios.py imports this file by name; make that the same module.
    sys.modules["run"] = sys.modules["__main__"]
    sys.exit(main())

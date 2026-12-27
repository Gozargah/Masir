"""A real terminal for the command-line scenarios.

Every Term is a tmux session running bash as an ordinary user. tmux emulates the terminal, so
what `screen()` returns is what a person would see: cursor movement, erased lines, wrapped
text and all. Commands are typed at the prompt, and the prompt itself records the exit status
and the terminal's settings to files, so nothing extra shows on the screen.
"""
import os
import pwd
import re
import subprocess
import time

SPINNER = "◒◐◓◑⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"
# What a person should never read: Go and gRPC internals, broken format verbs.
LEAKS = re.compile(r"rpc error|code = |%!\w?\(|<nil>|goroutine \d+|panic:|exit status \d|"
                   r"exec: \"|context deadline|context canceled|\bEOF\b")


class Timeout(Exception):
    pass


class Term:
    count = 0

    def __init__(self, user, work, width=100, height=30, env=None):
        Term.count += 1
        self.user, self.name = user, f"t{os.getpid()}-{Term.count}"
        self.width, self.height = width, height
        self.dir = os.path.join(work, self.name)
        os.makedirs(self.dir, exist_ok=True)
        entry = pwd.getpwnam(user)
        os.chown(self.dir, entry.pw_uid, entry.pw_gid)
        self.base = {
            "HOME": entry.pw_dir, "USER": user, "LOGNAME": user, "SHELL": "/bin/bash",
            "PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8",
            "XDG_RUNTIME_DIR": f"/run/user/{entry.pw_uid}", "TERM": "xterm-256color",
        }
        self.frames, self.begun, self.log = [], time.time(), []
        rc = os.path.join(self.dir, "rc")
        with open(rc, "w") as f:
            f.write("PS1='$ '\nset +o history\n"
                    f"PROMPT_COMMAND='s=$?; stty -a >{self.dir}/tty; echo $s >>{self.dir}/status'\n")
            for k, v in (env or {}).items():
                f.write(f"export {k}={v!r}\n")
        self.tmux("-f", "/dev/null", "new-session", "-d", "-s", self.name, "-x", str(width), "-y", str(height),
                  f"cd; exec bash --noprofile --rcfile {rc} -i", ";", "set", "-g", "history-limit", "20000",
                  ";", "set", "-g", "escape-time", "0", ";", "set", "-g", "status", "off")
        self.tmux("pipe-pane", "-t", self.name, f"cat >>{self.dir}/raw")
        self.wait(lambda: self.prompts() >= 1, 10)

    # --- tmux ---

    def tmux(self, *args, check=True):
        r = subprocess.run(["runuser", "-u", self.user, "--", "env", "-i",
                            *[f"{k}={v}" for k, v in self.base.items()], "tmux", "-u", "-L", "e2e", *args],
                           capture_output=True, text=True)
        if check and r.returncode:
            raise RuntimeError(f"tmux {args[:3]}: {r.stderr.strip()}")
        return r.stdout

    def screen(self, colors=False):
        return self.tmux("capture-pane", "-p", *(["-e"] if colors else []), "-t", self.name).rstrip("\n")

    def history(self):
        """Everything still on the terminal, scrolled-off lines included."""
        return self.tmux("capture-pane", "-p", "-S", "-", "-t", self.name).rstrip("\n")

    def cursor_visible(self):
        return self.tmux("display", "-p", "-t", self.name, "#{cursor_flag}").strip() == "1"

    def pid(self):
        return int(self.tmux("display", "-p", "-t", self.name, "#{pane_pid}"))

    def resize(self, width, height):
        self.width, self.height = width, height
        self.tmux("resize-window", "-t", self.name, "-x", str(width), "-y", str(height))

    def close(self):
        self.tmux("kill-session", "-t", self.name, check=False)

    # --- the shell ---

    def prompts(self):
        try:
            with open(f"{self.dir}/status") as f:
                return len(f.read().split())
        except OSError:
            return 0

    def status(self):
        with open(f"{self.dir}/status") as f:
            return int(f.read().split()[-1])

    def tty_sane(self):
        with open(f"{self.dir}/tty") as f:
            words = f.read().replace(";", " ").split()
        return all(w in words for w in ("echo", "icanon", "isig", "icrnl", "opost"))

    # --- input ---

    def type(self, text):
        self.log.append(f"type {text!r}")
        self.tmux("send-keys", "-t", self.name, "-l", "--", text)

    def key(self, *keys, pause=0.12):
        for k in keys:
            self.log.append(f"key {k}")
            self.tmux("send-keys", "-t", self.name, k)
            self.sleep(pause)

    # --- watching ---

    def sample(self):
        s = self.screen()
        if not self.frames or self.frames[-1][1] != s:
            self.frames.append((round(time.time() - self.begun, 2), s))
        return s

    def sleep(self, seconds):
        end = time.time() + seconds
        while True:
            self.sample()
            if time.time() >= end:
                return
            time.sleep(0.04)

    def wait(self, until, timeout):
        """until is a function, or a regular expression looked for on the visible screen."""
        test = until if callable(until) else lambda: re.search(until, self.screen(), re.M)
        end = time.time() + timeout
        while True:
            if hasattr(self, "frames"):
                self.sample()
            if test():
                return True
            if time.time() >= end:
                raise Timeout(getattr(until, "pattern", None) or (until if isinstance(until, str) else "condition"))
            time.sleep(0.04)

    def start(self, command):
        """Type a command and return without waiting for it."""
        self.key("C-l", pause=0.1)
        self.tmux("clear-history", "-t", self.name)
        self.frames, self.begun, self.log = [], time.time(), []
        open(f"{self.dir}/raw", "w").close()
        self.before = self.prompts()
        self.type(command)
        self.tmux("send-keys", "-t", self.name, "Enter")

    def running(self):
        return self.prompts() <= self.before

    def finish(self, timeout=30):
        self.wait(lambda: not self.running(), timeout)
        self.sleep(0.05)
        return self.status()

    def raw(self):
        with open(f"{self.dir}/raw", errors="replace") as f:
            return f.read()

    # --- what every command must respect ---

    def faults(self, leaks=True):
        """Problems no command may leave behind, whatever it does."""
        out = []
        history = self.history()
        if not self.cursor_visible():
            out.append("the cursor stays hidden")
        if not self.tty_sane():
            out.append("the terminal isn't restored (stty)")
        copies = {}
        for line in history.split("\n"):
            text = line.strip()
            if text[:1] in SPINNER and text[:1]:
                body = text[1:].strip(" .")
                copies[body] = copies.get(body, 0) + 1
        worst = max(copies.items(), key=lambda kv: kv[1], default=("", 0))
        if worst[1] > 1:
            out.append(f"spinner left {worst[1]} copies of itself: {worst[0][:50]!r}")
        elif worst[1] == 1:
            out.append(f"a spinner frame stays on the screen: {worst[0][:50]!r}")
        leak = leaks and LEAKS.search(history)
        if leak:
            line = next(l for l in history.split("\n") if leak.group(0) in l)
            out.append(f"internal text shown: {line.strip()[:110]!r}")
        last = history.split("\n")[-1]
        if not self.running() and last.strip() != "$":
            out.append(f"the shell prompt isn't on its own line: {last[-60:]!r}")
        return out

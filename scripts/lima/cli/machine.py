"""What differs between the systems the scenarios run on: users, sudo, processes, the service.

Linux runs in a Lima guest, macOS on a throwaway runner. Everything here runs as root and
changes the machine.
"""
import os
import pwd
import shutil
import subprocess
import time

MAC = os.uname().sysname == "Darwin"
PASSWORD = "e2e-pass"
LANG = "en_US.UTF-8" if MAC else "C.UTF-8"
PATH = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
TMUX = shutil.which("tmux") or "tmux"  # Homebrew's isn't on a person's PATH here

# sudo's prompt: classic or sudo-rs on Linux, or that of doas, and macOS's own.
ASKS = r"(?m)^Password: *$" if MAC else r"(?i)(\[sudo|doas \().*(password|authenticate)"

LABEL = "com.masir.masird"
DEFINITION = f"/Library/LaunchDaemons/{LABEL}.plist" if MAC else "/etc/systemd/system/masird.service"
SERVICE_DIR = "/Library/PrivilegedHelperTools/masir" if MAC else "/usr/local/lib/masir"
SUDOERS = "/etc/sudoers.d/zz-masir-e2e"  # macOS only; read last, so it decides


def sh(cmd, **kw):
    return subprocess.run(cmd, shell=True, capture_output=True, text=True, **kw)


# --- users -------------------------------------------------------------------------------

def as_user(user, env):
    """The start of a command line that runs as user with only env."""
    become = ["sudo", "-n", "-u", user] if MAC else ["runuser", "-u", user, "--"]
    return [*become, "env", "-i", *[f"{k}={v}" for k, v in env.items()]]


def user_env(user):
    entry = pwd.getpwnam(user)
    env = {"HOME": entry.pw_dir, "USER": user, "LOGNAME": user, "SHELL": "/bin/bash", "PATH": PATH, "LANG": LANG}
    if MAC:
        env["BASH_SILENCE_DEPRECATION_WARNING"] = "1"
    else:
        env["XDG_RUNTIME_DIR"] = f"/run/user/{entry.pw_uid}"
    return env


def add_user(name, sudoer):
    """Creates name if needed. Not for several at a time: macOS then gives them one uid."""
    if MAC:
        if sh(f"id {name}").returncode:
            must(f"sysadminctl -addUser {name} -password {PASSWORD} -home /Users/{name} -shell /bin/bash")
            must(f"createhomedir -c -u {name}")
        allow_sudo(name, sudoer)
        return
    if sh(f"id {name}").returncode:
        must(f"useradd -m -s /bin/bash {name}")
    must(f"echo '{name}:{PASSWORD}' | chpasswd")
    allow_sudo(name, sudoer)
    sh(f"loginctl enable-linger {name}")
    for _ in range(50):
        if os.path.isdir(f"/run/user/{pwd.getpwnam(name).pw_uid}"):
            break
        time.sleep(0.1)


def allow_sudo(name, allowed):
    """Whether name may use sudo, always with a password: a runner's own rules ask for none."""
    if not MAC:
        sh(f"usermod -aG sudo {name}" if allowed else f"gpasswd -d {name} sudo")
        return
    rule = f"{name} ALL=(ALL) PASSWD: ALL\n"
    try:
        with open(SUDOERS) as f:
            rules = [l for l in f if l != rule]
    except OSError:
        rules = []
    draft = SUDOERS.replace("/sudoers.d/", "/") + ".new"
    with open(draft, "w") as f:
        f.writelines(rules + ([rule] if allowed else []))
    os.chmod(draft, 0o440)
    os.rename(draft, SUDOERS)


def doas_only(name, only, rule="permit persist"):
    """Linux: gives name doas and no sudo that it can run, or the usual sudo again."""
    doas_rule(name, rule if only else None)
    os.chmod(os.path.realpath(shutil.which("sudo")), 0o4700 if only else 0o4755)


def doas_rule(name, rule):
    """Linux: makes this the only rule for doas, or removes its configuration."""
    if not rule:
        os.remove("/etc/doas.conf")
        return
    with open("/etc/doas.conf", "w") as f:
        f.write(f"{rule} {name}\n")
    os.chmod("/etc/doas.conf", 0o600)


def must(cmd):
    r = sh(cmd)
    if r.returncode:
        raise RuntimeError(f"{cmd.replace(PASSWORD, '***')}: {(r.stderr or r.stdout).strip()}")


def config_dir(home):
    return f"{home}/Library/Application Support/masir" if MAC else f"{home}/.config/masir"


# --- processes ---------------------------------------------------------------------------

def alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    state = sh(f"ps -o stat= -p {pid}").stdout.strip()
    return bool(state) and not state.startswith("Z")


def cpu(pid):
    """The share of a CPU pid uses; on Linux, the average since it started."""
    return sh(f"ps -o %cpu= -p {pid}").stdout.strip()


# --- the service -------------------------------------------------------------------------

def service_installed():
    return os.path.exists(DEFINITION)


def service_stop():
    if MAC:
        sh(f"launchctl kill SIGTERM system/{LABEL}")
        for _ in range(100):
            if not service_pid():
                return
            time.sleep(0.1)
    else:
        sh("systemctl stop masird")


def service_start():
    sh(f"launchctl kickstart system/{LABEL}" if MAC else "systemctl start masird")


def service_restart():
    sh(f"launchctl kickstart -k system/{LABEL}" if MAC else "systemctl restart masird")


def service_pid():
    if MAC:
        return sh(f"launchctl print system/{LABEL} | sed -n 's/^[[:space:]]pid = //p'").stdout.strip()
    return sh("systemctl show -p MainPID --value masird").stdout.strip()


def service_remove():
    if MAC:
        sh(f"launchctl bootout system/{LABEL}")
        for _ in range(100):
            if sh(f"launchctl print system/{LABEL}").returncode:
                break
            time.sleep(0.1)
        os.remove(DEFINITION)
    else:
        sh("systemctl disable --now masird.service; rm -f /etc/systemd/system/masird.service; systemctl daemon-reload")
    shutil.rmtree(SERVICE_DIR, ignore_errors=True)

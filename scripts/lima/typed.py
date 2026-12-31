"""typed.py PASSWORD CODE ACCOUNT command...: runs it on a terminal of its own, as ACCOUNT if
that isn't empty, types PASSWORD at every password prompt and, with CODE yes, the code that
keeps a tunnel on trial. Prints what was on the screen, then how many prompts there were, and
exits as the command did.

What hasn't ended after LIMIT seconds (60 if unset) is stopped with whatever it started. The
last lines are then TIMED OUT and what ran, and the exit status is 124."""
import fcntl, os, pty, pwd, re, select, signal, struct, subprocess, sys, termios, time

password, code, account, argv = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]
limit = float(os.environ.get("LIMIT", "60"))
pid, fd = pty.fork()
if pid == 0:
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 160, 0, 0))
    if account:  # not with su, whose -c takes the terminal away on some systems
        who = pwd.getpwnam(account)
        os.fchown(0, who.pw_uid, -1)
        os.initgroups(account, who.pw_gid)
        os.setgid(who.pw_gid)
        os.setuid(who.pw_uid)
        os.chdir(who.pw_dir)
        path = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"  # as the system's own login shells have it
        os.environ.clear()
        os.environ.update(HOME=who.pw_dir, USER=account, LOGNAME=account, SHELL="/bin/sh", PATH=path, TERM="xterm")
    os.execvp(argv[0], argv)

status = None


def ended(seconds):
    """Waits for the command to end, for that long at most."""
    global status
    until = time.time() + seconds
    while status is None:
        done, how = os.waitpid(pid, os.WNOHANG)
        if done:
            status = os.waitstatus_to_exitcode(how) & 255
        elif time.time() >= until:
            return False
        else:
            time.sleep(0.05)
    return True


seen, prompts, typed, closed, end = "", 0, False, False, time.time() + limit
while time.time() < end and not closed:
    if select.select([fd], [], [], 0.3)[0]:
        try:
            data = os.read(fd, 65536)
        except OSError:
            data = b""
        closed = not data
        seen += data.decode(errors="replace")
    elif ended(0):  # `sudo -b` keeps the terminal open after the command
        break
    text = re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", seen)
    asked = len(re.findall(r"(?i)(?:doas \(|\[sudo)[^\n]*(?:password|authenticate)[^\n]*:", text))
    if asked > prompts:
        prompts = asked
        time.sleep(0.2)
        os.write(fd, password.encode() + b"\n")
    m = re.search(r"Type (\d{3}) to keep", text)
    if m and not typed and code == "yes":
        typed = True
        time.sleep(0.5)
        os.write(fd, m.group(1).encode())
        time.sleep(0.3)
        os.write(fd, b"\r")

print(re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", seen).replace("\r", "\n"))
print(f"PROMPTS={prompts}")
late = ""
if status is None and not closed:
    late = f"no end after {limit:g} s"
elif not ended(10):
    late = "it closed its terminal and runs on"
if late:
    running = subprocess.run(["ps", "-eo", "pid,ppid,user,args"], capture_output=True, text=True, timeout=5).stdout
    print(f"TIMED OUT: {late}. Running:")
    print("\n".join(l for l in running.splitlines() if re.search("masir|sudo|doas", l) and not re.search("typed.py|-test.sh", l)))
    # A session of its own, so its group is all it started and didn't detach.
    for sign in signal.SIGTERM, signal.SIGKILL:
        try:
            os.killpg(pid, sign)
        except ProcessLookupError:
            pass
        if ended(2):
            break
sys.stdout.flush()
os._exit(124 if late else status)  # never wait for anything else

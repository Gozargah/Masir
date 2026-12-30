#!/bin/bash
# Runs inside a Lima guest as root, after root-test.sh or on its own. Checks the tunnel's
# trial over a real SSH connection, for root and for an ordinary account, with systemd or
# OpenRC: a tunnel that cuts the session off goes away by itself, and one that doesn't can be
# kept. So for `masir connect`, and for the commands that start a daemon with a saved tunnel.
#
#   bash trial-test.sh
#
# The SSH client is in a network namespace. From "near" its address is on a network that the
# guest is attached to. From "far" it is on the internet, which leads to the namespace for as
# long as from_outside says so. masir keeps the replies to both out of the tunnel
# (docs/linux-tun-routing.md), so for a tunnel that cuts the session off, from_far has a
# routing rule that sends them into it all the same, as another VPN's rule could.
set -u

# Never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
	exit 2
}

# Alpine's bash is busybox's, whose timeout and ip don't do either, and the tunnel needs nft.
if [ -z "${BASH_VERSION:-}" ] || { command -v apk && ! command -v nft; } >/dev/null; then
	apk --wait 60 add -q bash python3 iproute2 coreutils openssh-client nftables || exit 2
	exec /bin/bash "$0"
fi
pass=0
fail=0
ok() {
	printf '   PASS  %s\n' "$*"
	pass=$((pass + 1))
}
bad() {
	printf '   FAIL  %s\n' "$*"
	fail=$((fail + 1))
}
command -v python3 >/dev/null || {
	echo "   SKIP  python3 is missing"
	exit 0
}

u=$(awk -F: '$3>=500 && $3<65534 && $6 ~ /^\/home\// {print $1; exit}' /etc/passwd)
home=$(getent passwd "$u" | cut -d: -f6)
work=$(mktemp -d)
mark=masir-trial-test
monitor=""
cleanup() {
	[ -n "$monitor" ] && kill "$monitor" 2>/dev/null
	ip netns pids far 2>/dev/null | xargs -r kill 2>/dev/null
	ip netns del far 2>/dev/null
	ip rule del pref 100 2>/dev/null
	ip link del masir-near 2>/dev/null
	for f in /root/.ssh/authorized_keys "$home/.ssh/authorized_keys"; do [ -f "$f" ] && sed -i "/$mark/d" "$f"; done
	rm -rf "$work"
}
trap cleanup EXIT
cleanup
mkdir -p "$work" /root/.ssh
ssh-keygen -q -t ed25519 -N '' -C "$mark" -f "$work/key"
for f in /root/.ssh/authorized_keys "$home/.ssh/authorized_keys"; do cat "$work/key.pub" >>"$f"; done

ip monitor link >>"$work/links" 2>/dev/null &
monitor=$!
ip netns add far
ip link add masir-near type veth peer name eth0 netns far
ip addr add 10.213.0.1/24 dev masir-near
ip link set masir-near up
ip -n far link set lo up
ip -n far addr add 10.213.0.2/24 dev eth0
ip -n far addr add 203.0.113.7/32 dev lo
ip -n far link set eth0 up
ip -n far route add default via 10.213.0.1
sysctl -qw net.ipv4.conf.masir-near.rp_filter=2
# Before DHCP's route.
from_outside() { ip route replace default via 10.213.0.2 dev masir-near metric 50; }
from_far() {
	from_outside
	ip rule add pref 100 to 203.0.113.7 lookup 7353 # the tunnel's table, empty without it
}
from_near() {
	ip route del default via 10.213.0.2 dev masir-near metric 50 2>/dev/null
	ip rule del pref 100 2>/dev/null
}

# login account from [ssh options…] command: an SSH session from "near" or "far".
login() {
	local account=$1 src=10.213.0.2
	[ "$2" = far ] && src=203.0.113.7
	shift 2
	# In the foreground: ssh has to own the terminal that typed gives it.
	timeout --foreground "${limit:-40}" ip netns exec far ssh -b "$src" -i "$work/key" -o BatchMode=yes -o StrictHostKeyChecking=no \
		-o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o ServerAliveInterval=2 -o ServerAliveCountMax=3 \
		"$account@10.213.0.1" "$@"
}
# typed answer from command: the same with a terminal of its own; answer is "code" or "nothing".
typed() {
	cat >"$work/typed.py" <<-'PY'
		import fcntl, os, pty, re, select, struct, sys, termios, time
		answer, argv = sys.argv[1], sys.argv[2:]
		pid, fd = pty.fork()
		if pid == 0:
		    os.execvp(argv[0], argv)
		fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 120, 0, 0))
		seen, typed, end = "", False, time.time() + 45
		while time.time() < end:
		    if select.select([fd], [], [], 0.5)[0]:
		        try:
		            data = os.read(fd, 65536)
		        except OSError:
		            break
		        if not data:
		            break
		        seen += data.decode(errors="replace")
		    m = re.search(r"Type (\d{3}) to keep", re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", seen))
		    if m and not typed and answer == "code":
		        typed = True
		        time.sleep(0.5)
		        os.write(fd, m.group(1).encode())
		        time.sleep(0.3)
		        os.write(fd, b"\r")
		print(re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", seen))
		os.close(fd) # a client that is still there hangs up
		_, status = os.waitpid(pid, 0)
		sys.exit(os.waitstatus_to_exitcode(status) & 255)
	PY
	local answer=$1
	shift
	export -f login
	export work
	python3 "$work/typed.py" "$answer" bash -c 'login "$@"' _ "$@"
}

m=/usr/local/bin/masir
# As root in this guest, without the trace of sudo.
r() { env -i HOME=/root PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin TERM=dumb timeout 40 "$m" "$@"; }
# As the account under test, which has masir's settings in $cfg.
account=root cfg=/root/.config/masir
p() {
	[ "$account" = root ] && { r "$@"; return; }
	timeout 40 su "$account" -s /bin/bash -c "cd; $m $*"
}
if [ -d /run/systemd/system ]; then
	log_since() { journalctl -u masird --since "@$1" -o cat 2>/dev/null; }
	daemon_pid() { systemctl show -p MainPID --value masird; }
else
	log_since() { awk -v since="$(date -d "@$1" '+%Y/%m/%d %H:%M:%S')" '$0 >= since' /var/log/masird.log; }
	daemon_pid() { pgrep -P "$(cat /run/masird.pid)"; }
fi
tun_up() { ip -br link | grep -qE '^(tun|utun)'; }
# A tunnel that cuts the session off can be gone within a second, so the kernel's events tell.
came_up() { # since the last reset, within 15 seconds
	local i
	for ((i = 0; i < 60; i++)); do
		grep -qE ' (tun|utun)[0-9]*:' "$work/links" && return 0
		sleep 0.25
	done
	return 1
}
saved_on() { grep -Eq '"power": *true' "$cfg/settings.json" && grep -Eq '"tun": *true' "$cfg/settings.json"; }
off() { # within $1 seconds the tunnel is off, and nothing saved says otherwise
	local i
	for ((i = 0; i < $1 * 2; i++)); do
		tun_up || break
		sleep 0.5
	done
	! tun_up && ! saved_on
}
said() { tr -s '\r\n ' ' ' <"$work/out" | tail -c 300; }
reset() {
	from_near
	p disconnect >/dev/null 2>&1
	p settings set tun false >/dev/null 2>&1
	sleep 0.5
	: >"$work/links"
}

# masir is off, with a tunnel saved as on and no daemon.
reset_stopped() {
	from_near
	p connect --yes --no-check >/dev/null 2>&1
	p daemon stop >/dev/null 2>&1
	[ ! -d /run/systemd/system ] || systemctl reset-failed masird 2>/dev/null # or the starts here are too many for it
	saved_on && ! tun_up || bad "setup: no stopped daemon with a saved tunnel"
	sleep 0.5
	: >"$work/links"
}
# watch_request watches for the request the command leaves for the daemon, and says whose
# directory has it. The daemon removes it as soon as it has read it.
watch_request() {
	rm -f "$work/request"
	python3 - "$work/request" /root/.config/masir/start-request.json "$home/.config/masir/start-request.json" <<-'PY'
		import os, pwd, sys, time
		end = time.time() + 20
		while time.time() < end:
		    for f in sys.argv[2:]:
		        try:
		            owner = pwd.getpwuid(os.stat(f).st_uid).pw_name
		        except OSError:
		            continue
		        with open(sys.argv[1], "w") as out:
		            print(f, owner, file=out)
		        sys.exit()
		    time.sleep(0.001)
	PY
}

install -m 0755 /tmp/masir "$m"
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/
r daemon disable >/dev/null 2>&1
rm -rf /root/.config/masir
r daemon enable >"$work/out" 2>&1 || bad "daemon enable: $(said)"
r mode direct >/dev/null 2>&1

login root near true && ok "root logs in over SSH" || bad "no SSH login: nothing below can work"

# --no-check: whether the guest gets out isn't what this is about.
# connect_unasked what cmd code: no terminal, so masir watches the session itself.
connect_unasked() {
	local what=$1 cmd=$2 code=$3 came client
	[ "$code" = 0 ] && tun_up && saved_on && grep -q 'Confirmed' "$work/out" && ok "$what: without a terminal, a tunnel that leaves the session alone is kept" ||
		bad "$what, near, no terminal: exit $code: $(said)"

	reset
	from_outside
	login "$account" far "$cmd" >"$work/out" 2>&1
	code=$?
	[ "$code" = 0 ] && tun_up && saved_on && login "$account" far true && ok "$what: from the internet the session stays outside the tunnel, which is kept" ||
		bad "$what, from the internet: exit $code: $(said)"

	reset
	from_outside
	login "$account" far "$cmd >/dev/null 2>&1"
	code=$?
	[ "$code" = 0 ] && tun_up && saved_on && ok "$what: also when the session shows none of the output" || bad "$what, from the internet, no output: exit $code"

	reset
	from_far
	login "$account" far "$cmd" >"$work/out" 2>&1 &
	client=$!
	came_up && came=yes || came=no
	wait "$client"
	code=$?
	[ "$came" = yes ] && [ "$code" != 0 ] && off 65 && ok "$what: a tunnel that cuts the session off goes away by itself" || bad "$what, far, no terminal: came up: $came, exit $code: $(said)"
	login "$account" far true && ok "$what: and the account logs in again" || bad "$what: no login after the trial"
}
connect_trials() { # what cmd
	local what=$1 cmd=$2 came client code start
	reset
	login "$account" near "$cmd" >"$work/out" 2>&1
	code=$?
	if [ "$code" = 1 ] && [[ $cmd = su* ]] && [ -L "$(command -v su)" ]; then
		# busybox's su becomes the new shell, so no process is left that knows the connection.
		grep -q 'no terminal to ask on' "$work/out" && ! came_up && off 0 && ok "$what: without a terminal nobody can be asked, so nothing is changed" ||
			bad "$what, near, no terminal: exit $code: $(said)"
	else
		connect_unasked "$what" "$cmd" "$code"
	fi

	reset
	typed code "$account" near -tt "$cmd" >"$work/out" 2>&1
	code=$?
	[ "$code" = 0 ] && tun_up && saved_on && ok "$what: the code on the screen keeps the tunnel" || bad "$what, near, code: exit $code: $(said)"

	reset
	typed nothing "$account" near -tt "${cmd/connect/connect --confirm-within 6}" >"$work/out" 2>&1
	code=$?
	came_up && [ "$code" = 31 ] && off 2 && grep -q 'within 6 seconds' "$work/out" && ok "$what: the tunnel goes when nobody types the code, with exit 31" ||
		bad "$what, near, no answer: exit $code: $(said)"

	reset
	from_far
	typed nothing "$account" far -tt "${cmd/connect/connect --confirm-within 6}" >"$work/out" 2>&1 &
	client=$!
	came_up && came=yes || came=no
	start=$SECONDS
	[ "$came" = yes ] && off 15 && ok "$what: a terminal that is cut off ends the trial, $((SECONDS - start)) s later" || bad "$what, far, no answer: came up: $came: $(said)"
	limit=10 login "$account" far "$m status --no-check" >"$work/status" 2>&1 && grep -q 'masir is off' "$work/status" && ok "$what: and a new login finds masir off" ||
		bad "$what: a new login: $(tail -3 "$work/status" | tr '\n' ' ')"
	wait "$client"
}
connect_trials "a root login" "$m connect --no-check"
connect_trials "su - in it" "su - root -c '$m connect --no-check'"

# An ordinary account's login that becomes root and leaves no trace of itself.
if login "$u" near 'sudo -n true' 2>/dev/null; then
	reset
	from_far
	login "$u" far "sudo su - root -c '$m connect --no-check'" >"$work/out" 2>&1 &
	client=$!
	came_up && came=yes || came=no
	wait "$client"
	[ "$came" = yes ] && off 65 && login root far true && ok "sudo su -: the tunnel goes away by itself too" || bad "sudo su -: $(said)"
fi

# trial_ends_with_update what command…: an update that restarts the daemon during a trial.
# The command still holds its request then, which must not start another one.
trial_ends_with_update() {
	local what=$1 came client since before
	shift
	since=$(date +%s)
	typed nothing "$account" near -tt "$* --confirm-within 30" >"$work/out" 2>&1 &
	client=$!
	came_up && came=yes || came=no
	sleep 1
	before=$(daemon_pid)
	r daemon sync-unit --retry >/dev/null 2>&1
	[ "$came" = yes ] && [ -n "$before" ] && [ "$(daemon_pid)" != "$before" ] && off 10 && sleep 5 && off 0 && login "$account" near true &&
		! log_since "$since" | grep -q 'traffic was held' &&
		ok "$what: a restart for an update ends the trial, leaves the tunnel off and holds no traffic for it" ||
		bad "$what, sync-unit during a trial: came up: $came, tunnel: $(tun_up && echo up || echo down), saved: $(saved_on && echo on || echo off): $(log_since "$since" | tail -3 | tr '\n' ' ')"
	kill "$client" 2>/dev/null
	wait "$client" 2>/dev/null
}
# A setup isn't applied while a tunnel waits to be confirmed, and is afterwards.
apply_waits() {
	local client came code setup=/tmp/masir-trial-setup.json
	printf '{"version":1,"rules":[{"name":"trial","match":{"domain":["full:trial.example"]},"target":"block"}]}' >"$setup"
	chmod 644 "$setup"
	reset
	typed nothing "$account" near -tt "$m connect --no-check --confirm-within 12" >"$work/out" 2>&1 &
	client=$!
	came_up && came=yes || came=no
	p apply "$setup" >"$work/apply" 2>&1
	code=$?
	[ "$came" = yes ] && [ "$code" = 1 ] && grep -q 'waits to be confirmed' "$work/apply" && ! p export | grep -q trial.example &&
		ok "$account: a setup isn't applied while the tunnel is on trial" || bad "$account, apply during a trial: exit $code: $(tr '\n' ' ' <"$work/apply")"
	wait "$client"
	off 2 && p apply "$setup" >"$work/apply" 2>&1 && p export | grep -q trial.example && ! tun_up && ok "$account: and is once it ended, with the tunnel off" ||
		bad "$account, apply after a trial: $(tr '\n' ' ' <"$work/apply")"
	rm -f "$setup"
}
# The commands that start a daemon, which brings a saved tunnel up by itself.
daemon_trials() {
	local command what cmd client came code watcher
	for command in start restart enable; do
		what="$account, daemon $command" cmd="$m daemon $command"
		reset_stopped
		watch_request &
		watcher=$!
		login "$account" near "$cmd" >"$work/out" 2>&1
		code=$?
		if [ "$code" = 31 ] && grep -q 'No connectivity' "$work/out"; then
			# masir is right not to keep it then, but one bad moment of the line isn't the subject.
			echo "   note: $what: no internet through the tunnel, trying once more: $(said)"
			reset_stopped
			login "$account" near "$cmd" >"$work/out" 2>&1
			code=$?
		fi
		[ "$code" = 0 ] && tun_up && saved_on && grep -q 'Confirmed' "$work/out" && ok "$what: a tunnel that leaves the session alone is kept" ||
			bad "$what, near, no terminal: exit $code: $(said)"
		wait "$watcher"
		[ "$(cat "$work/request" 2>/dev/null)" = "$cfg/start-request.json $account" ] && [ ! -e "$cfg/start-request.json" ] &&
			ok "$what: the request was in the directory of the account the daemon serves, and is gone" || bad "$what: the request: $(cat "$work/request" 2>&1)"

		reset_stopped
		from_far
		login "$account" far "$cmd" >"$work/out" 2>&1 &
		client=$!
		came_up && came=yes || came=no
		wait "$client"
		code=$?
		[ "$came" = yes ] && [ "$code" != 0 ] && off 65 && login "$account" far true && ok "$what: a tunnel that cuts the session off goes away by itself" ||
			bad "$what, far, no terminal: came up: $came, exit $code: $(said)"

		reset_stopped
		typed code "$account" near -tt "$cmd" >"$work/out" 2>&1
		code=$?
		[ "$code" = 0 ] && tun_up && saved_on && ok "$what: the code on the screen keeps the tunnel" || bad "$what, near, code: exit $code: $(said)"

		reset_stopped
		from_far
		typed nothing "$account" far -tt "$cmd --confirm-within 6" >"$work/out" 2>&1 &
		client=$!
		came_up && came=yes || came=no
		[ "$came" = yes ] && off 15 && login "$account" far "$m status --no-check" >"$work/status" 2>&1 && ok "$what: a terminal that is cut off ends the trial" ||
			bad "$what, far, no answer: came up: $came: $(said)"
		wait "$client"

		reset_stopped
		typed nothing "$account" near -tt "$cmd --confirm-within 6" >"$work/out" 2>&1
		code=$?
		[ "$code" = 31 ] && off 2 && ok "$what: exit 31 when nobody types the code" || bad "$what, near, no answer: exit $code: $(said)"
		p daemon stop >/dev/null 2>&1
		login "$account" near "$cmd" >"$work/out" 2>&1
		off 0 && ! grep -q 'Confirmed' "$work/out" && ok "$what: and the next start has no tunnel" || bad "$what: the next start: $(said)"
	done
	reset
	trial_ends_with_update "$account, connect" "$m connect --no-check"
	reset_stopped
	trial_ends_with_update "$account, daemon start" "$m daemon start"
}
apply_waits
daemon_trials

reset
r daemon disable >/dev/null 2>&1

if login "$u" near 'sudo -n true' 2>/dev/null; then
	account=$u cfg=$home/.config/masir
	rm -rf "$cfg"
	p daemon enable >"$work/out" 2>&1 || bad "daemon enable as $u: $(said)"
	p mode direct >/dev/null 2>&1
	connect_trials "an ordinary login" "$m connect --no-check"
	apply_waits
	daemon_trials
	reset
	p daemon disable >/dev/null 2>&1
else
	echo "   SKIP  the ordinary account can't use sudo without a password"
fi
printf '   %d passed, %d failed\n' "$pass" "$fail"
[ "$fail" = 0 ]

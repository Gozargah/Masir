#!/bin/bash
# Runs inside a Lima guest as root, after root-test.sh or on its own. Checks the tunnel's
# trial for root over a real SSH connection: a tunnel that cuts the session off goes away by
# itself, and one that doesn't can be kept.
#
#   bash trial-test.sh
#
# The SSH client is in a network namespace. From "near" its address is on a network that the
# guest is attached to. From "far" it is on the internet, which leads to the namespace for as
# long as from_outside says so. masir keeps the replies to both out of the tunnel
# (docs/linux-tun-routing.md), so for a tunnel that cuts the session off, from_far has a
# routing rule that sends them into it all the same, as another VPN's rule could.
set -u

[ -x /tmp/masir ] || {
	echo "FAIL: /tmp/masir is missing"
	exit 2
}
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
for f in /root/.ssh/authorized_keys $(ls "$home/.ssh/authorized_keys" 2>/dev/null); do cat "$work/key.pub" >>"$f"; done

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
saved_on() { grep -Eq '"power": *true' /root/.config/masir/settings.json && grep -Eq '"tun": *true' /root/.config/masir/settings.json; }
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
	r disconnect >/dev/null 2>&1
	r settings set tun false >/dev/null 2>&1
	sleep 0.5
	: >"$work/links"
}

install -m 0755 /tmp/masir "$m"
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/
r daemon disable >/dev/null 2>&1
rm -rf /root/.config/masir
r daemon enable >"$work/out" 2>&1 || bad "daemon enable: $(said)"
r mode direct >/dev/null 2>&1

login root near true && ok "root logs in over SSH" || bad "no SSH login: nothing below can work"

# --no-check: whether the guest gets out isn't what this is about.
for how in "$m" "su -"; do
	if [ "$how" = "$m" ]; then
		what="a root login" cmd="$m connect --no-check"
	else
		what="su - in it" cmd="su - root -c '$m connect --no-check'"
	fi
	reset
	login root near "$cmd" >"$work/out" 2>&1
	code=$?
	[ "$code" = 0 ] && tun_up && saved_on && grep -q 'Confirmed' "$work/out" && ok "$what: without a terminal, a tunnel that leaves the session alone is kept" ||
		bad "$what, near, no terminal: exit $code: $(said)"

	reset
	from_outside
	login root far "$cmd" >"$work/out" 2>&1
	code=$?
	[ "$code" = 0 ] && tun_up && saved_on && login root far true && ok "$what: from the internet the session stays outside the tunnel, which is kept" ||
		bad "$what, from the internet: exit $code: $(said)"

	reset
	from_outside
	login root far "$cmd >/dev/null 2>&1"
	code=$?
	[ "$code" = 0 ] && tun_up && saved_on && ok "$what: also when the session shows none of the output" || bad "$what, from the internet, no output: exit $code"

	reset
	from_far
	login root far "$cmd" >"$work/out" 2>&1 &
	client=$!
	came_up && came=yes || came=no
	wait "$client"
	code=$?
	[ "$came" = yes ] && [ "$code" != 0 ] && off 65 && ok "$what: a tunnel that cuts the session off goes away by itself" || bad "$what, far, no terminal: came up: $came, exit $code: $(said)"
	login root far true && ok "$what: and root logs in again" || bad "$what: no login after the trial"

	reset
	typed code root near -tt "$cmd" >"$work/out" 2>&1
	code=$?
	[ "$code" = 0 ] && tun_up && saved_on && ok "$what: the code on the screen keeps the tunnel" || bad "$what, near, code: exit $code: $(said)"

	reset
	typed nothing root near -tt "${cmd/connect/connect --confirm-within 6}" >"$work/out" 2>&1
	code=$?
	came_up && [ "$code" = 31 ] && off 2 && grep -q 'within 6 seconds' "$work/out" && ok "$what: the tunnel goes when nobody types the code, with exit 31" ||
		bad "$what, near, no answer: exit $code: $(said)"

	reset
	from_far
	typed nothing root far -tt "${cmd/connect/connect --confirm-within 6}" >"$work/out" 2>&1 &
	client=$!
	came_up && came=yes || came=no
	start=$SECONDS
	[ "$came" = yes ] && off 15 && ok "$what: a terminal that is cut off ends the trial, $((SECONDS - start)) s later" || bad "$what, far, no answer: came up: $came: $(said)"
	limit=10 login root far "$m status --no-check" >"$work/status" 2>&1 && grep -q 'masir is off' "$work/status" && ok "$what: and a new login finds masir off" ||
		bad "$what: a new login: $(tail -3 "$work/status" | tr '\n' ' ')"
	wait "$client"
done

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

# An update that restarts the daemon during a trial.
reset
typed nothing root near -tt "$m connect --no-check --confirm-within 30" >"$work/out" 2>&1 &
client=$!
came_up && came=yes || came=no
since=$(date '+%F %T')
r daemon sync-unit --retry >/dev/null 2>&1
[ "$came" = yes ] && off 10 && login root near true && ! journalctl --since "$since" -o cat 2>/dev/null | grep -q 'traffic was held' &&
	ok "a restart for an update ends the trial, and holds no traffic for it" || bad "sync-unit during a trial: $(journalctl -u masird --since "$since" -o cat | tail -3 | tr '\n' ' ')"
kill "$client" 2>/dev/null
wait "$client" 2>/dev/null

reset
r daemon disable >/dev/null 2>&1
printf '   %d passed, %d failed\n' "$pass" "$fail"
[ "$fail" = 0 ]

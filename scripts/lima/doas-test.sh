#!/bin/sh
# Runs inside a Lima guest as root, on Alpine (OpenRC) or Ubuntu (systemd): masir for an
# account that has doas and can't run sudo, then for one that sudo refuses or allows.
#
#   sh doas-test.sh                 # everything
#   ONLY=persist sh doas-test.sh    # one part: nopass, persist, password, narrow, shim, neither,
#                                 # ssh or both
#
# Run it with a limit, `timeout -k 90 600 sh doas-test.sh`; each step has its own.
#
# Lima needs sudo for its own account, so sudo stays and only that account's group may run it
# while this runs: for the test's account the machine has none. Commands run on a terminal of
# their own, with the password typed at the prompt, and some without a terminal. The tunnel's
# trial is reached over a real SSH connection from a network namespace, as in trial-test.sh.
set -u

# It replaces doas.conf and changes who may run sudo, so never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
	exit 2
}
# Two tests at once would fight over the service, the port and the tools they hide. A lock whose
# test is gone counts for nothing.
lock=/run/masir-test
mkdir "$lock" 2>/dev/null || ! kill -0 "$(cat "$lock/pid" 2>/dev/null)" 2>/dev/null || {
	echo "FAIL: another masir test runs in this guest (pid $(cat "$lock/pid"))"
	exit 3
}
echo $$ >"$lock/pid"
trap 'rm -rf "$lock"' EXIT
trap 'exit 143' HUP INT TERM # what `timeout` sends, so that a run that was cut short cleans up too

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

if command -v apk >/dev/null; then
	for tool in doas python3 ssh ip; do
		command -v "$tool" >/dev/null || {
			apk add -q doas python3 openssh-client-default iproute2
			break
		}
	done
elif ! command -v doas >/dev/null; then
	apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq opendoas
fi >/tmp/doas-install.log 2>&1
command -v doas >/dev/null && command -v python3 >/dev/null || {
	echo "   SKIP  doas or python3 can't be installed: $(tail -1 /tmp/doas-install.log)"
	exit 0
}

u=masir-doas
password=doas-pass
m=/usr/local/bin/masir
if ! id "$u" >/dev/null 2>&1; then
	if command -v useradd >/dev/null; then useradd -m -s /bin/sh "$u"; else adduser -D "$u"; fi
fi
uid=$(id -u "$u")
home=$(awk -F: -v u="$u" '$1 == u {print $6}' /etc/passwd)
case $uid:$home in
[1-9]*:/home/?*) ;;
*)
	echo "FAIL: the test's account has no uid or home of its own: $uid $home"
	exit 2
	;;
esac
echo "$u:$password" | chpasswd 2>/dev/null
work=$(mktemp -d) || exit 2
chmod 755 "$work"
out=$work/out

sudo_was=""
if sudo_bin=$(command -v sudo); then
	sudo_bin=$(readlink -f "$sudo_bin")
	sudo_was=$(stat -c '%u:%g %a' "$sudo_bin")
fi
doas_bin=$(command -v doas)
[ ! -f /etc/doas.conf ] || cp -p /etc/doas.conf "$work/doas.conf"
cleanup() {
	timeout -k 2 40 "$m" daemon disable --user "$uid" >/dev/null 2>&1 </dev/null
	pkill -f '[m]asir daemon run --user'
	ip netns pids far 2>/dev/null | xargs -r kill 2>/dev/null
	ip netns del far 2>/dev/null
	ip link del masir-near 2>/dev/null
	rm -f /usr/local/bin/sudo
	if [ -n "$sudo_was" ]; then
		chown "${sudo_was% *}" "$sudo_bin" && chmod "${sudo_was#* }" "$sudo_bin"
	fi
	rm -f /etc/sudoers.d/zz-masir-doas
	chmod 4755 "$doas_bin"
	if [ -f "$work/doas.conf" ]; then cp -p "$work/doas.conf" /etc/doas.conf; else rm -f /etc/doas.conf; fi
	rm -rf "$work"
	pkill -KILL -u "$u"
	if command -v userdel >/dev/null; then userdel -r "$u"; else deluser --remove-home "$u"; fi >/dev/null 2>&1
	rm -rf "$lock"
}
trap cleanup EXIT

sysctl -qw net.ipv4.ip_unprivileged_port_start=1024 # as on real machines; Lima sets 0
# As on real machines too. Classic sudo looks its host name up, for seconds while DNS is down.
grep -qw "$(hostname)" /etc/hosts || echo "127.0.1.1 $(hostname)" >>/etc/hosts
install -m 0755 /tmp/masir "$m"
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/

# typed runs a command as the account on a terminal, and quiet without one. Both leave what
# was said in $out and the exit status in $code.
typing=$password
typed() {
	python3 /tmp/typed.py "$typing" no "$u" sh -c "$1; exit \$?" >"$out" 2>&1
	code=$?
	in_time "$1"
}
quiet() {
	began=$(date +%s)
	setsid timeout -k 2 40 su - "$u" -c "$1" >"$out" 2>&1 </dev/null
	code=$?
	took=$(($(date +%s) - began))
	case $code in 124 | 137 | 143) echo "TIMED OUT: no end after ${took} s" >>"$out" ;; esac
	in_time "$1"
}
# in_time fails a step that never ended, whatever is checked next, and shows what was on its
# screen. The same step twice ends the run: every later one would only wait as well.
stuck=""
in_time() {
	grep -q '^TIMED OUT' "$out" || return 0
	bad "${rule:-}: $1: never ended. The screen's last lines, and what ran:"
	tail -n 25 "$out" | cut -c1-200 | sed 's/^/         /'
	case $stuck in
	*"|$1|"*)
		printf '   STOP  the same step never ended twice\n   %d passed, %d failed\n' "$pass" "$fail"
		exit 1
		;;
	esac
	stuck="$stuck|$1|"
}
prompts() { sed -n 's/^PROMPTS=//p' "$out"; }
flat() { sed '/^PROMPTS=/d; /^TIMED OUT/,$d' "$out" | sed 's/│/ /g' | tr -s '\r\n ' ' '; } # lines wrap on a terminal
said() { flat | tail -c 400; }
says() { flat | grep -qE -- "$1"; }
# want what exit prompts words: checks the last typed command.
want() {
	if [ "$code" = "$2" ] && [ "$(prompts)" = "$3" ] && says "$4"; then
		ok "$rule: $1"
	else
		bad "$rule: $1: exit $code (want $2), $(prompts) prompts (want $3): $(said)"
	fi
}
within() {
	end=$(($(date +%s) + $1))
	shift
	until "$@"; do
		[ "$(date +%s)" -lt "$end" ] || return 1
		sleep 0.2
	done
}
status() { timeout -k 2 15 su - "$u" -c 'masir status --no-check' 2>/dev/null </dev/null; }
answers() { status | grep -q 'privileged, service'; }
session_up() { status | grep -q '[^n]privileged'; }
proxy_up() { grep -qiE ':1ED2 0+:0000 0A' /proc/net/tcp /proc/net/tcp6; } # 7890, listening
proxy_gone() { ! proxy_up; }
tun_up() { ip link 2>/dev/null | grep -qE ' (tun|utun)[0-9]*:'; }
tun_gone() { ! tun_up; }
daemons() { pgrep -f '[m]asir (-- )?daemon run --user'; }
none_left() { ! daemons >/dev/null; }

definition=/etc/init.d/masird
[ ! -d /run/systemd/system ] || definition=/etc/systemd/system/masird.service

echo "   host: $(grep PRETTY_NAME /etc/os-release | cut -d= -f2- | tr -d '"')"
timeout -k 2 40 "$m" daemon disable >/dev/null 2>&1 </dev/null
pkill -f '[m]asir daemon run --user' && sleep 1 # what an interrupted run left
if [ -n "$sudo_was" ]; then
	# The account that Lima made is in a group of its own.
	lima=$(awk -F: -v u="$u" '$3>=500 && $3<65534 && $6 ~ /^\/home\// && $1 != u {print $4; exit}' /etc/passwd)
	chgrp "$lima" "$sudo_bin" && chmod 4750 "$sudo_bin"
	timeout -k 2 15 su - "$u" -c 'command -v sudo && sudo -n true' >/dev/null 2>&1 && bad "$u can still run sudo" || ok "the account has no sudo that it can run"
fi

rules() { # name rule
	rule=$1 asks=1
	[ "$rule" != nopass ] || asks=0
	printf '%s\n' "$2" >"$work/new.conf"
	install -m 0600 "$work/new.conf" /etc/doas.conf
	rm -rf "$home/.config/masir" /usr/local/lib/masir
}

service_rounds() {
	typed 'masir daemon enable --help'
	want "the help names doas" 0 0 'asks for doas'
	if [ "$asks" = 1 ]; then
		typing=wrong
		typed 'masir daemon enable'
		typing=$password
		want "a wrong password" 1 1 "doas didn't accept the password"
		[ ! -e "$definition" ] && ok "$rule: and nothing is installed" || bad "$rule: installed after a wrong password"
		quiet 'masir daemon enable'
		[ "$code" = 1 ] && [ "$took" -lt 5 ] && says 'only in a terminal' && says "masir daemon enable --user $uid" && [ ! -e "$definition" ] &&
			ok "$rule: without a terminal it says what to do, at once" || bad "$rule: no terminal: exit $code after ${took}s: $(said)"
	fi
	typed 'masir daemon enable'
	want "masir daemon enable" 0 "$asks" 'installed as a system service'
	within 10 answers && grep -q -- "--user $uid" "$definition" && ok "$rule: status: the service serves uid $uid" || bad "$rule: status: $(status | head -3)"

	typed 'masir connect --proxy --no-check'
	[ "$code" = 0 ] && [ "$(prompts)" = 0 ] && within 5 proxy_up && ok "$rule: the proxy port is open, and nothing was asked" || bad "$rule: connect --proxy: $(said)"
	typed 'masir daemon stop'
	[ "$code" = 0 ] && within 10 proxy_gone && ok "$rule: masir daemon stop" || bad "$rule: stop: $(said)"
	typed 'masir daemon start'
	want "masir daemon start" 0 "$asks" 'service is running'
	typed 'masir daemon restart'
	want "masir daemon restart" 0 "$asks" 'Service restarted'
	if [ "$asks" = 1 ]; then says 'doas asks for your password' && ok "$rule: the prompt is announced" || bad "$rule: no announcement: $(said)"; fi
	within 10 proxy_up && ok "$rule: the proxy port is open again" || bad "$rule: no proxy after a restart"

	quiet 'masir daemon restart'
	if [ "$asks" = 0 ]; then
		[ "$code" = 0 ] && within 10 answers && ok "$rule: a restart without a terminal" || bad "$rule: restart without a terminal: $(said)"
	else
		[ "$code" = 1 ] && [ "$took" -lt 5 ] && says 'only in a terminal' && answers && ok "$rule: a restart without a terminal is refused at once, and the service runs on" ||
			bad "$rule: restart without a terminal: exit $code after ${took}s: $(said)"
	fi

	typed 'doas masir status'
	want "doas masir status is refused" 1 "$asks" 'needs your normal user.*Run it again without doas: masir status'
	typed 'doas masir daemon enable'
	want "doas masir daemon enable is refused" 1 "$asks" 'without doas: masir daemon enable'
	typed "doas masir daemon enable --user $uid --confirmed"
	want "doas masir daemon enable --user $uid" 0 "$asks" 'installed as a system service'
	within 10 answers || bad "$rule: the service doesn't answer after that"

	typed 'masir daemon disable'
	want "masir daemon disable" 0 "$asks" 'service is removed'
	[ ! -e "$definition" ] && [ ! -e /usr/local/lib/masir ] && none_left && proxy_gone && ok "$rule: and nothing is left" ||
		bad "$rule: left behind: $(ls -d "$definition" /usr/local/lib/masir 2>/dev/null) $(daemons)"
}

# Without a service, the tunnel needs a root daemon for the session. Whether the tunnel then
# works depends on the guest, so only the daemon counts here.
session() {
	if [ "$asks" = 1 ]; then
		quiet 'masir connect --no-check --yes'
		[ "$code" = 1 ] && [ "$took" -lt 15 ] && says 'only in a terminal' && ok "$rule: connect without a service or a terminal says what to do" ||
			bad "$rule: connect without a terminal: exit $code after ${took}s: $(said)"
		typing=wrong
		typed 'masir connect --no-check'
		typing=$password
		want "connect with a wrong password" 1 1 "doas didn't accept the password"
	fi
	typed 'masir connect --no-check'
	pid=$(daemons | head -1)
	if [ "$(prompts)" = "$asks" ] && within 5 session_up && [ "$(daemons | wc -l)" = 1 ] && grep -q '^PPid:.1$' "/proc/$pid/status"; then
		ok "$rule: connect starts one root daemon in the background (exit $code)"
	else
		bad "$rule: session: exit $code, $(prompts) prompts, $(daemons | wc -l) daemons: $(said)"
	fi
	typed 'masir daemon stop'
	within 10 none_left && ok "$rule: and masir daemon stop ends it" || bad "$rule: session stop: $(said)"
	leftovers
}

# What a killed daemon leaves is removed as root too, so by the same way. words, if any, are
# what masir says about the tool it uses.
leftovers() { # words
	typed 'masir connect --no-check --yes'
	within 5 tun_up || bad "$rule: no tunnel to kill: $(said)"
	pkill -KILL -f '[m]asir daemon run'
	sleep 1
	if [ "$asks" = 1 ]; then
		quiet 'masir disconnect'
		[ "$code" = 1 ] && [ "$took" -lt 15 ] && says "names don't resolve" && says 'only in a terminal' && says 'as root: *masir daemon cleanup' && ! says 'asks for your password' &&
			ok "$rule: a killed daemon's leftovers, without a terminal: masir says what to do" || bad "$rule: leftovers without a terminal: exit $code after ${took}s: $(said)"
	fi
	typed 'masir disconnect'
	if [ "$code" = 0 ] && [ "$(prompts)" = "$asks" ] && says "Name lookups use the network's own DNS again" && { [ -z "${1:-}" ] || says "$1"; } && ! nft list table inet masir_dns >/dev/null 2>&1; then
		ok "$rule: masir disconnect removes them"
	else
		bad "$rule: leftovers: exit $code, $(prompts) prompts: $(said)"
	fi
	typed 'masir daemon stop'
	within 10 none_left || bad "$rule: a daemon stays: $(daemons)"
}

chosen() { [ -z "${ONLY:-}" ] || [ "$ONLY" = "$1" ]; }
for name in nopass persist password; do
	chosen "$name" || continue
	if [ "$name" = password ]; then rules password "permit $u"; else rules "$name" "permit $name $u"; fi
	service_rounds
	session
done

if chosen narrow; then # a rule for masir alone, then an account without any
	rules nopass "permit nopass $u cmd $m"
	rule=narrow
	typed 'masir daemon enable'
	want "enable with a rule for masir alone" 0 0 'installed as a system service'
	typed 'masir daemon restart'
	want "a restart, which that rule doesn't cover, is refused as such" 1 0 "doas doesn't allow this account.*Refused: .*(rc-service|systemctl).*restart"
	answers && ok "$rule: and the service runs on" || bad "$rule: the service is down"
	typed 'masir daemon disable'
	want "disable with it" 0 0 'service is removed'
	rules nopass "permit nopass root"
	rule=none
	typed 'masir daemon enable'
	want "an account without a rule" 1 0 "doas doesn't allow this account.*masir daemon enable --user $uid"
	rm /etc/doas.conf
	typed 'masir daemon enable'
	want "doas without its configuration" 1 0 "doas isn't set up on this system"
fi

if chosen shim; then # Alpine's doas-sudo-shim: a script called sudo that knows few of its flags
	rules nopass "permit nopass $u"
	rule=shim
	printf '#!/bin/sh\necho "sudo: unknown option" >&2\nexit 1\n' >/usr/local/bin/sudo
	chmod 755 /usr/local/bin/sudo
	session
	rm /usr/local/bin/sudo
fi

if chosen neither; then
	rules password "permit $u"
	rule=neither
	chmod 0700 "$doas_bin"
	typed 'masir daemon enable'
	want "without sudo or doas, it gives root's command" 1 0 "neither sudo nor doas is installed.*run this as root: *masir daemon enable --user $uid"
	typed 'masir daemon enable --help'
	want "and the help says so" 0 0 'needs root'
	chmod 4755 "$doas_bin"
	# What it told root to run, by a root that no tool made.
	timeout -k 2 60 env -i HOME=/root PATH="$PATH" "$m" daemon enable --user "$uid" --confirmed >"$out" 2>&1 && within 10 answers && ok "$rule: root's command installs it" || bad "$rule: root's command: $(said)"
	timeout -k 2 60 env -i HOME=/root PATH="$PATH" "$m" daemon disable --user "$uid" >"$out" 2>&1 && none_left && ok "$rule: and removes it" || bad "$rule: root's removal: $(said)"
fi

if chosen ssh; then # a real SSH session
	rules password "permit $u"
	rule=ssh
	mkdir -p "$home/.ssh"
	ssh-keygen -q -t ed25519 -N '' -C masir-doas-test -f "$work/key"
	cp "$work/key.pub" "$home/.ssh/authorized_keys"
	chown -R "$u" "$home/.ssh" && chmod 700 "$home/.ssh" && chmod 600 "$home/.ssh/authorized_keys"
	ip netns add far
	ip link add masir-near type veth peer name eth0 netns far
	ip addr add 10.213.0.1/24 dev masir-near
	ip link set masir-near up
	ip -n far link set lo up
	ip -n far addr add 10.213.0.2/24 dev eth0
	ip -n far link set eth0 up
	near() { # code command: over SSH, on a terminal
		python3 /tmp/typed.py "$password" "$1" "" ip netns exec far ssh -tt -i "$work/key" -o BatchMode=yes -o StrictHostKeyChecking=no \
			-o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$u@10.213.0.1" "$2" >"$out" 2>&1
		code=$?
		in_time "$2"
	}
	near no true
	[ "$code" = 0 ] && ok "$rule: the account logs in" || bad "$rule: no login: $(said)"

	near no 'masir connect --no-check --confirm-within 6'
	[ "$code" = 31 ] && [ "$(prompts)" = 1 ] && says 'Type [0-9]{3} to keep' && within 5 tun_gone &&
		ok "$rule: a session daemon through doas: the trial asks, and goes back when nobody answers" || bad "$rule: trial: exit $code, $(prompts) prompts: $(said)"
	near yes 'masir connect --no-check'
	[ "$code" = 0 ] && says 'Confirmed' && tun_up && ok "$rule: the code keeps the tunnel" || bad "$rule: code: exit $code: $(said)"
	near no 'masir daemon stop'
	within 10 tun_gone && within 5 none_left && ok "$rule: masir daemon stop ends it" || bad "$rule: the session's daemon stays"

	# doas clears sshd's variables, and `su -` those of doas.
	near no "doas su - root -c 'env; masir connect --no-check --confirm-within 6; exit \$?'"
	says 'SSH_CONNECTION|DOAS_USER' && bad "$rule: the root shell has a trace, so this proves nothing: $(said)"
	[ "$code" = 31 ] && says 'Type [0-9]{3} to keep' && within 5 tun_gone && ok "$rule: a root shell from doas su - is still a remote session" || bad "$rule: doas su -: exit $code: $(said)"
	near no "doas su - root -c 'masir daemon stop; exit \$?'"
	within 5 none_left || bad "$rule: root's daemon stays"
	# With busybox's su nothing is left between the account's shell and masir.
	near no "doas su - root -c 'exec masir status --no-check'"
	if says "can't tell whose masir" || [ "$code" != 1 ]; then ok "$rule: masir started by doas su - itself: exit $code"; else bad "$rule: exec: exit $code: $(said)"; fi
	near no "doas sh -c 'masir connect --no-check; true'"
	says 'without doas' && ok "$rule: a root shell that keeps the account is refused" || bad "$rule: doas sh: exit $code: $(said)"

	# The service that doas starts brings a saved tunnel up, so these are on trial as well. The
	# masir that asks for the code runs as the account and holds the request; the one that doas
	# makes root only starts the service.
	cat >"$work/lock.py" <<'PY'
"""lock.py FILE: waits for the start request, and prints the account and the command of the
process that has it locked."""
import os, pwd, sys, time
end = time.time() + 30
while time.time() < end:
    try:
        inode = os.stat(sys.argv[1]).st_ino
    except OSError:
        time.sleep(0.001)
        continue
    for _ in range(200): # the lock comes right after the file, which the daemon soon removes
        for line in open("/proc/locks"):
            f = line.split()
            if f[1] == "FLOCK" and f[3] == "WRITE" and f[5].endswith(f":{inode}"):
                with open(f"/proc/{f[4]}/cmdline") as c:
                    print(pwd.getpwuid(os.stat(f"/proc/{f[4]}").st_uid).pw_name, c.read().replace("\0", " ").strip())
                sys.exit()
        time.sleep(0.001)
    sys.exit("nobody has it locked")
sys.exit("there was no request")
PY
	saved_tunnel() { grep -Eq '"power": *true' "$home/.config/masir/settings.json" && grep -Eq '"tun": *true' "$home/.config/masir/settings.json"; }
	typed 'masir daemon enable --yes' # a tunnel is saved, and Lima's own login is remote as well
	want "the service for the trials" 0 1 'installed as a system service'
	for command in start restart enable; do
		for answer in no yes; do
			typed 'masir connect --no-check --yes; masir daemon stop'
			saved_tunnel && within 10 tun_gone || bad "$rule: setup: no stopped service with a saved tunnel"
			python3 "$work/lock.py" "$home/.config/masir/start-request.json" >"$work/lock" 2>&1 &
			watcher=$!
			limit=''
			[ "$answer" = yes ] || limit=' --confirm-within 6'
			near "$answer" "masir daemon $command$limit"
			wait "$watcher"
			if [ "$answer" = no ]; then
				[ "$code" = 31 ] && [ "$(prompts)" = 1 ] && within 5 tun_gone && ! saved_tunnel && answers && ok "$rule: daemon $command: nobody confirms, so the tunnel goes and stays off" ||
					bad "$rule: daemon $command, no answer: exit $code, $(prompts) prompts: $(said)"
			else
				[ "$code" = 0 ] && says 'Confirmed' && tun_up && saved_tunnel && ok "$rule: daemon $command: the code keeps the tunnel" || bad "$rule: daemon $command, code: exit $code: $(said)"
			fi
			case $(cat "$work/lock") in
			"$u masir daemon $command"*) ok "$rule: daemon $command: the account's own masir holds the request" ;;
			*) bad "$rule: daemon $command: the request is held by: $(cat "$work/lock")" ;;
			esac
		done
	done
	typed 'masir disconnect; masir daemon disable'
	within 10 none_left && ok "$rule: and the service is removed" || bad "$rule: the service stays: $(said)"
fi

# Both tools, and sudo itself decides. Every sudo of the guest takes a turn: Ubuntu has sudo-rs
# as its sudo and classic sudo beside it.
sudoers() { # line, or nothing for an account that sudo doesn't know
	rm -f /etc/sudoers.d/zz-masir-doas
	[ -z "$1" ] || { printf '%s\n' "$1" >"$work/sudoers" && install -m 0440 "$work/sudoers" /etc/sudoers.d/zz-masir-doas; }
	rm -rf /run/sudo/ts/* /var/lib/sudo/lectured/* /var/db/sudo/lectured/* # what sudo remembers
}
doas_prompts() { grep -cE '^doas \(' "$out"; }
sudo_prompts() { grep -cE '^\[sudo' "$out"; }
# steps what sudo-prompts doas-prompts words: install, restart and remove the service, where each
# command asks sudo and doas that often and says words, or doesn't if they start with "!".
steps() {
	for step in enable restart disable; do
		rm -rf /run/sudo/ts/* # a refusal that needed the password is remembered by some
		typed "masir daemon $step"
		case $4 in
		!*) ! says "${4#!}" ;;
		*) says "$4" ;;
		esac && [ "$code" = 0 ] && [ "$(sudo_prompts)" = "$2" ] && [ "$(doas_prompts)" = "$3" ] && ok "$rule: $1: masir daemon $step" ||
			bad "$rule: $1: masir daemon $step: exit $code, sudo asked $(sudo_prompts) (want $2), doas $(doas_prompts) (want $3): $(said)"
	done
}
# unasked what: sudo needs the password and has no terminal to ask on. masir says so itself, and
# changes nothing.
unasked() {
	typed 'masir disconnect; masir daemon stop' # a saved tunnel would put a starting daemon on trial
	rm -rf /var/lib/sudo/lectured/* /var/db/sudo/lectured/* # a new account's sudo may lecture it first
	quiet 'sudo true'
	! says 'great power' || echo "   -- $1: this sudo lectures without a terminal"
	for step in 'daemon enable' 'connect --no-check --yes'; do
		quiet "masir $step"
		[ "$code" = 1 ] && [ "$took" -lt 10 ] && says 'sudo can ask for your password only in a terminal.*ssh -t.*NOPASSWD.*as root: *masir daemon enable --user '"$uid" &&
			! says 'sudo: |great power|uses doas|doas asks|Neither' && [ ! -e "$definition" ] && ! pgrep -u 0 -f '[m]asir daemon run --user' >/dev/null &&
			ok "$rule: $1: without a terminal, masir $step says what to do" || bad "$rule: $1: no terminal, masir $step: exit $code after ${took}s: $(said)"
	done
	quiet 'masir daemon stop' # connect leaves the account's own idle daemon, which enable would ask about
	typed 'masir daemon enable'
	rm -rf /var/lib/sudo/lectured/* /var/db/sudo/lectured/* /run/sudo/ts/*
	for step in restart disable; do
		quiet "masir daemon $step"
		[ "$code" = 1 ] && [ "$took" -lt 10 ] && says 'sudo can ask for your password only in a terminal' && says "as root: *masir daemon $step" && ! says 'sudo: |great power' && [ -e "$definition" ] &&
			ok "$rule: $1: nor masir daemon $step" || bad "$rule: $1: no terminal, masir daemon $step: exit $code after ${took}s: $(said)"
	done
	typed 'masir daemon disable'
}
# The trial of a starting daemon, where masir first finds out that sudo refuses: that may not
# take from the trial's time, or start it twice.
refused_trial() {
	command -v near >/dev/null && ip netns list | grep -q '^far' || return 0
	typed 'masir daemon enable'
	typed 'masir connect --no-check --yes; masir daemon stop'
	near no 'masir daemon restart --confirm-within 6'
	[ "$code" = 31 ] && [ "$(doas_prompts)" = 1 ] && says "$switched" && [ "$(grep -c 'This is a remote session' "$out")" = 1 ] && within 5 tun_gone && ! saved_tunnel &&
		ok "$rule: a daemon on trial that nobody confirms, through doas after sudo refused" || bad "$rule: trial, no answer: exit $code, $(doas_prompts) prompts: $(said)"
	typed 'masir connect --no-check --yes; masir daemon stop'
	near yes 'masir daemon restart'
	[ "$code" = 0 ] && says 'Confirmed' && tun_up && saved_tunnel && ok "$rule: and the code keeps it" || bad "$rule: trial, code: exit $code: $(said)"
	typed 'masir disconnect; masir daemon disable'
	within 10 none_left || bad "$rule: the service stays: $(said)"
}
both() {
	version=$(sudo --version 2>&1 | head -1)
	late=1 # classic sudo refuses a command only after the password; sudo-rs before it
	case $version in *sudo-rs*) late=0 ;; esac
	echo "   -- $version"
	switched="sudo doesn't allow this account, so masir uses doas"
	switched_command="sudo doesn't allow this account to run this command, so masir uses doas"

	rules nopass "permit nopass $u"
	rule="not in sudoers"
	sudoers ''
	steps "doas nopass" 0 0 "$switched\\."
	quiet 'masir daemon enable'
	[ "$code" = 0 ] && [ "$took" -lt 15 ] && within 10 answers && ok "$rule: without a terminal, doas nopass" || bad "$rule: no terminal: exit $code after ${took}s: $(said)"
	typed 'masir daemon disable'
	typed 'masir connect --no-check --yes'
	[ "$(sudo_prompts)$(doas_prompts)" = 00 ] && says "$switched" && within 5 session_up && ok "$rule: the tunnel's daemon without a service" || bad "$rule: session: exit $code: $(said)"
	typed 'masir daemon stop'
	within 10 none_left || bad "$rule: the session's daemon stays"

	rules password "permit $u"
	rule="not in sudoers"
	steps "doas with a password" 0 1 "$switched\\."
	typed 'masir connect --no-check --yes'
	[ "$(sudo_prompts)$(doas_prompts)" = 01 ] && says 'doas asks for your password' && ! says 'sudo asks' && within 5 session_up &&
		ok "$rule: the tunnel's daemon, one password" || bad "$rule: session: exit $code: $(said)"
	typed 'masir daemon stop'
	within 10 none_left || bad "$rule: the session's daemon stays"
	leftovers "$switched"
	refused_trial
	quiet 'masir daemon enable'
	[ "$code" = 1 ] && [ "$took" -lt 5 ] && says 'doas can ask for your password only in a terminal' && [ ! -e "$definition" ] &&
		ok "$rule: without a terminal it fails at once" || bad "$rule: no terminal, password: exit $code after ${took}s: $(said)"

	rules nopass "permit nopass root"
	rule="both refuse"
	typed 'masir daemon enable'
	want "both are named, with root's command" 1 0 "Neither sudo nor doas allows this account.*sudoers or doas\\.conf, or run this as root: *masir daemon enable --user $uid"
	quiet 'masir daemon enable'
	[ "$code" = 1 ] && [ "$took" -lt 5 ] && says 'Neither sudo nor doas allows' && ok "$rule: at once without a terminal" || bad "$rule: no terminal: exit $code after ${took}s: $(said)"
	rm /etc/doas.conf
	typed 'masir daemon enable'
	want "doas isn't set up" 1 0 "$switched.*sudo doesn't allow this account, and doas isn't set up"

	rules nopass "permit nopass $u"
	rule="both allow"
	sudoers "$u ALL=(ALL:ALL) ALL"
	steps "sudo wins" 1 0 '!uses doas|doas asks'
	typed 'masir connect --no-check --yes'
	[ "$(sudo_prompts)$(doas_prompts)" = 10 ] && ! says 'uses doas|doas asks|Neither' && within 5 session_up && ok "$rule: the tunnel's daemon through sudo" || bad "$rule: session: exit $code: $(said)"
	typed 'masir daemon stop'
	within 10 none_left || bad "$rule: the session's daemon stays"
	typing=wrong
	typed 'masir daemon enable'
	typing=$password
	[ "$code" = 1 ] && [ "$(sudo_prompts)" -ge 2 ] && ! says 'uses doas|doas asks|Neither' && [ ! -e "$definition" ] && ok "$rule: a wrong password doesn't switch to doas" || bad "$rule: wrong password: exit $code: $(said)"
	unasked "doas is there"
	chmod 0700 "$doas_bin"
	unasked "sudo alone"
	chmod 4755 "$doas_bin"
	sudoers "$u ALL=(ALL:ALL) NOPASSWD: ALL"
	steps "sudo without a password" 0 0 '!uses doas|doas asks'

	rule="only id in sudoers"
	sudoers "$u ALL=(root) NOPASSWD: /usr/bin/id"
	steps "nopass for id" 0 0 "$switched_command\\."
	sudoers "$u ALL=(root) /usr/bin/id"
	steps "a password for id" "$late" 0 "$switched_command\\."
	typed 'masir connect --no-check --yes'
	[ "$(sudo_prompts)$(doas_prompts)" = "${late}0" ] && says "$switched_command" && within 5 session_up && ok "$rule: the tunnel's daemon" || bad "$rule: session: exit $code: $(said)"
	typed 'masir daemon stop'
	within 10 none_left || bad "$rule: the session's daemon stays"
	if locale -a 2>/dev/null | grep -qi '^de_DE.utf'; then
		typed 'LC_ALL=de_DE.UTF-8 masir daemon enable'
		[ "$code" = 0 ] && says "$switched_command" && ok "$rule: in a German locale" || bad "$rule: German: exit $code: $(said)"
		typed 'masir daemon disable'
	fi
	sudoers ''
}
if chosen both && [ -n "$sudo_was" ]; then
	chown "${sudo_was% *}" "$sudo_bin" && chmod "${sudo_was#* }" "$sudo_bin"
	both
	if classic=$(command -v sudo.ws) && [ "$(readlink -f "$classic")" != "$sudo_bin" ]; then
		ln -s "$classic" /usr/local/bin/sudo
		both
		rm /usr/local/bin/sudo
	fi
fi

printf '   %d passed, %d failed\n' "$pass" "$fail"
[ "$fail" = 0 ]

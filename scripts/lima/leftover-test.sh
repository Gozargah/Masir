#!/bin/bash
# What a daemon that was killed leaves in the network: masir has to name it, to remove it on
# disconnect, and to leave it alone while a daemon, a service or an update uses it. With
# systemd or OpenRC. For the regular user it needs guest-test.sh or openrc-test.sh to have run
# before, for the subscription.
#
#   sudo bash leftover-test.sh            # SHOW=1 also prints what masir says
#   sudo AS=root bash leftover-test.sh    # only a daemon of root's own, where root is the person
set -u

# Never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
	exit 2
}

# Alpine's bash is busybox's, and the tunnel needs nft.
if [ -z "${BASH_VERSION:-}" ] || { command -v apk && ! command -v nft; } >/dev/null; then
	apk --wait 60 add -q bash python3 iproute2 coreutils nftables || exit 2
	exec /bin/bash "$0"
fi
# Two tests at once would fight over the service, the port and the tools they hide. A lock whose
# test is gone counts for nothing.
lock=/run/masir-test
mkdir "$lock" 2>/dev/null || ! kill -0 "$(cat "$lock/pid" 2>/dev/null)" 2>/dev/null || {
	echo "FAIL: another masir test runs in this guest (pid $(cat "$lock/pid"))"
	exit 3
}
echo $$ >"$lock/pid"
# restore puts back what this changes in the guest, as far as it has. A sudo that still asked for
# a password would keep every later script out, as the runner comes in through it. No output:
# after a run that was cut short nobody may be there to read it.
hash="" filter="" slowed=""
restore() {
	rm -f /etc/sudoers.d/zz-masir-test
	[ -z "$hash" ] || echo "$u:$hash" | chpasswd -e
	[ -z "$filter" ] || echo "$filter" >/proc/sys/net/ipv4/conf/all/rp_filter
	[ -z "$slowed" ] || svc_as_before
} >/dev/null 2>&1
trap 'trap "" HUP INT TERM PIPE; restore; rm -rf "$lock"' EXIT
trap 'exit 143' HUP INT TERM # what `timeout` sends, so that a run that was cut short cleans up too

pass=0
fail=0
ok() { printf '   PASS  %s\n' "$*"; pass=$((pass + 1)); }
bad() { printf '   FAIL  %s\n' "$*"; fail=$((fail + 1)); }
check() { local what=$1; shift; if "$@"; then ok "$what"; else bad "$what: $(printf '%s' "${out:-}" | tail -4 | tr '\n' ' ')"; fi; }

u=$(awk -F: '$3>=500 && $3<65534 && $6 ~ /^\/home\// {print $1; exit}' /etc/passwd)
uid=$(id -u "$u")
home=$(awk -F: -v u="$u" '$1==u {print $6}' /etc/passwd)
[ "${AS:-}" != root ] || u=root uid=0 home=/root
echo "   what a killed daemon leaves, for $u"
masir=/usr/local/bin/masir
install -m 0755 /tmp/masir "$masir"
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/
out=""
all_said=""
code=0
# as says what the person's masir prints without a terminal. An own session keeps it from
# finding one.
as() {
	if [ "$u" = root ]; then # a root login: no trace of sudo
		out=$(setsid env -i HOME=/root PATH="$PATH" TERM=dumb timeout 60 "$masir" "$@" </dev/null 2>&1)
	else
		out=$(setsid timeout 60 su - "$u" -c "$masir $*" </dev/null 2>&1)
	fi
	code=$?
	all_said="$all_said
$out"
	show "masir $*" "without a terminal"
}
# typed is the same in a terminal, where the person types a password.
typed() {
	out=$(python3 /tmp/typed.py masir-test no "$u" $masir $1 2>&1)
	code=$?
	show "masir $1" "in a terminal"
}
show() {
	[ "${SHOW:-0}" = 1 ] || return 0
	printf '      $ %s   (%s, exit %s)\n' "$1" "$2" "$code"
	printf '%s\n' "$out" | sed 's/\x1b\[[0-9;?]*[a-zA-Z]//g; s/^/      | /' | head -"${LINES_MAX:-24}"
}
cleanup() {
	out=$(timeout 60 $masir daemon cleanup 2>&1)
	code=$?
	show "sudo masir daemon cleanup" root
}
# Lines may be wrapped to a terminal's width.
flat() { printf '%s' "$out" | sed 's/\x1b\[[0-9;?]*[a-zA-Z]//g; s/^[│▲●◆■] *//' | tr -s '\n ' '  '; }
has() { case "$(flat)" in *"$1"*) return 0 ;; esac; return 1; }
hasnt() { ! has "$1"; }
exits() { [ "$code" = "$1" ]; }
table() { nft list tables | grep -q masir_dns; }
rules() { ip rule | grep -q 'lookup 7353'; }
gone() { ! table && ! rules && [ -z "$(ip -6 rule 2>/dev/null | grep 7353)" ] && [ ! -e /run/masir/dns-rule ]; }
there() { table && rules; }
tunnel() { ip -br link | grep -q '^utun'; }
lookups() { timeout 8 python3 -c 'import socket; socket.getaddrinfo("www.example.com", 80)' 2>/dev/null; }
broken() { ! lookups; }
soon() { local i; for i in $(seq 40); do "$@" && return 0; sleep 0.25; done; return 1; }
password() { # yes: sudo asks for one
	rm -f /etc/sudoers.d/zz-masir-test
	[ "$1" = no ] || (umask 337; echo "$u ALL=(ALL) PASSWD: ALL" >/etc/sudoers.d/zz-masir-test)
	su - "$u" -c 'sudo -k' 2>/dev/null
}
# The daemon that masir starts through sudo, killed as the system does when memory runs out.
kill_session() { pkill -KILL -f "$masir daemon run --user"; sleep 0.5; pkill -KILL -f "$masir daemon run"; sleep 0.5; }
connect() { as connect --yes; soon tunnel && soon table || bad "masir connect brought no tunnel: $(printf '%s' "$out" | tail -4)"; }
finish() {
	restore
	printf '   %d passed, %d failed\n' "$pass" "$fail"
	[ "$fail" = 0 ]
	exit
}

# The service, whichever init system has it.
if [ -d /run/systemd/system ]; then
	svc_crash() { systemctl kill -s KILL masird; }
	svc_stop() { systemctl stop masird; }
	svc_start() { systemctl start masird; }
	svc_comes_back() { [ "$(systemctl show -p SubState --value masird)" = auto-restart ]; }
	# Long enough to look at it between a crash and the restart.
	svc_slow() {
		mkdir -p /etc/systemd/system/masird.service.d
		printf '[Service]\nRestartSec=6\n' >/etc/systemd/system/masird.service.d/masir-test.conf
		systemctl daemon-reload && systemctl restart masird
	}
	svc_as_before() { rm -rf /etc/systemd/system/masird.service.d && systemctl daemon-reload; }
	systemctl reset-failed masird 2>/dev/null
else
	supervisor() { cat /run/masird.pid; }
	svc_crash() { pkill -KILL -P "$(supervisor)"; }
	svc_stop() { rc-service -q masird stop; }
	svc_start() { rc-service -q masird start; }
	svc_comes_back() { rc-service -q masird status && ! pgrep -P "$(supervisor)" >/dev/null; }
	svc_slow() { sed -i 's/^respawn_delay=1$/respawn_delay=6/' /etc/init.d/masird && rc-service -q masird restart; }
	# Nobody starts the daemon again once its supervisor is killed as well.
	svc_give_up() { kill -KILL "$(supervisor)" && pkill -KILL -f "[m]asir daemon run --user"; }
	svc_as_before() { sed -i 's/^respawn_delay=6$/respawn_delay=1/' /etc/init.d/masird; }
fi

if [ "$u" = root ]; then
	$masir daemon disable >/dev/null 2>&1
	pkill -f "[m]asir daemon run"
	rm -rf /root/.config/masir # an earlier script's server carries no traffic, and lookups go through it
	as mode direct
	connect
	kill_session
	check "a killed daemon leaves its rules" there
	check "and lookups fail" broken
	all_said=""
	as status --no-check
	check "status says so" has "names don't resolve"
	as disconnect
	check "disconnect repairs it" has "Name lookups use the network's own DNS again."
	check "everything is gone" gone
	check "lookups work" lookups
	connect
	kill_session
	as daemon cleanup
	check "masir daemon cleanup does the same" gone
	connect
	kill_session
	as connect --yes --no-check
	check "connect says what it found" has "names don't resolve"
	check "and that it is repaired" has "masir removed that."
	check "lookups work in the new tunnel" soon lookups
	as disconnect
	out=$(printf '%s' "$all_said" | grep -iE 'sudo|doas|password|permission|normal user')
	check "root reads nothing about sudo, doas or a password" test -z "$out"
	as daemon stop
	rm -rf /root/.config/masir
	finish
fi

hash=$(awk -F: -v u="$u" '$1==u {print $2}' /etc/shadow)
echo "$u:masir-test" | chpasswd 2>/dev/null
password no
valid=/proc/sys/net/ipv4/conf/all/src_valid_mark
echo 0 >$valid
filter=$(cat /proc/sys/net/ipv4/conf/all/rp_filter)
echo 1 >/proc/sys/net/ipv4/conf/all/rp_filter

echo "   a daemon that no service supervises"
$masir daemon disable --user "$uid" >/dev/null 2>&1
check "lookups work before all this" lookups
as disconnect
before=$out
check "disconnect with nothing left says only that it is off" test "$(printf '%s\n' "$out" | grep -c .)" = 1
connect
check "lookups work in the tunnel" lookups
check "src_valid_mark is on for the strict filter" test "$(cat $valid)" = 1
as status --no-check
check "status of a running tunnel names nothing left" hasnt "was killed"
cleanup
check "a cleanup refuses while the tunnel runs" has "a running masir has its tunnel up"
check "and removes nothing" there
kill -STOP "$(pgrep -f "^$masir daemon run --user" | head -1)" 2>/dev/null
cleanup
check "it refuses for a daemon that hangs, too" has "Nothing was removed"
kill -CONT "$(pgrep -f "^$masir daemon run --user" | head -1)" 2>/dev/null

kill_session
check "a killed daemon leaves its rules" there
check "and lookups fail" broken
as status
check "status says so" has "names don't resolve"
as status --json
check "status --json says so" has '"leftover":{"dns":true'
as doctor
check "doctor says so" has "names don't resolve"
check "doctor says how to repair it" has "masir disconnect"
password yes
as disconnect
check "disconnect without a way to root says so" has "names don't resolve"
check "and why, in masir's own words" has "sudo can ask for your password only in a terminal"
check "without promising a prompt" hasnt "asks for your password"
check "it doesn't claim to be done" hasnt "Disconnected"
check "it fails" exits 1
check "it removes nothing" there
check "it gives root's command" has "run this as root: masir daemon cleanup"
password no
cleanup
check "that command removes everything" gone
check "lookups work again" lookups
check "src_valid_mark is off again" test "$(cat $valid)" = 0
as disconnect
check "then disconnect says what it always did" test "$out" = "$before"

connect
kill_session
check "lookups fail after another kill" broken
password yes
typed disconnect
check "disconnect in a terminal asks for the password" has "password"
check "it says that names resolve again" has "Name lookups use the network's own DNS again."
check "it is off" has "Disconnected."
check "everything is gone" gone
check "lookups work" lookups
password no

connect
kill_session
as disconnect
check "disconnect without a terminal repairs it where sudo doesn't ask" has "Name lookups use the network's own DNS again."
check "it succeeds" exits 0
check "everything is gone again" gone
check "lookups work once more" lookups

connect
kill_session
nft flush ruleset
as status --no-check
check "without the table, status names only the routing rules" has "routing rules behind"
as disconnect
check "and disconnect removes them" gone

echo "   a daemon that is killed while its tunnel is on trial"
settings="$home/.config/masir/settings.json"
saved_on() { grep -Eq '"power": *true' "$settings" && grep -Eq '"tun": *true' "$settings"; }
as disconnect
LIMIT=50 python3 /tmp/typed.py "" no "$u" $masir connect --no-check --confirm-within 30 >/tmp/trial.out 2>&1 &
client=$!
soon tunnel && soon table || bad "no tunnel on trial: $(tail -3 /tmp/trial.out)"
sleep 1
kill_session
wait $client
code=$?
out=$(cat /tmp/trial.out)
check "the client doesn't take that for a success (exit $code)" test "$code" -gt 0 -a "$code" != 124
check "nothing says that the tunnel is on" test "$(saved_on && echo on)" = ""
as status --no-check
check "status names what is left" has "names don't resolve"
out=$(python3 /tmp/typed.py "" yes "$u" $masir connect --no-check 2>&1)
code=$?
check "the next trial says what it found first" has "names don't resolve"
check "and that it is repaired" has "masir removed that."
check "and then works" exits 0
check "lookups work in it" lookups
as disconnect
check "nothing is left of either" gone

echo "   a service, which starts again by itself"
kill_session
$masir daemon enable --user "$uid" >/tmp/enable.log 2>&1 || bad "daemon enable: $(tail -1 /tmp/enable.log)"
slowed=yes
svc_slow
sleep 2
connect
svc_crash
sleep 1
check "the service waits for its restart" svc_comes_back
as status --no-check
check "status names nothing left meanwhile" hasnt "was killed"
as disconnect
check "disconnect removes nothing meanwhile" there
cleanup
check "a cleanup refuses" has "about to start again"
check "the rules are still there" there
check "the tunnel comes back by itself" soon tunnel
sleep 2
check "lookups work in it" lookups
cleanup
check "a cleanup refuses afterwards, too" has "a running masir has its tunnel up"
check "nothing was removed under the living daemon" there
as disconnect
check "disconnect of the service leaves nothing" gone

connect
svc_crash
svc_stop
check "a service that is stopped after a crash leaves its rules" there
check "lookups fail" broken
as status
check "status says so for a stopped service" has "names don't resolve"
as disconnect
check "disconnect repairs it without starting the service" has "The masir service is stopped, so masir is off."
check "nothing is left" gone
check "lookups work without the service" lookups
svc_start
sleep 3

if command -v svc_give_up >/dev/null; then
	connect
	svc_give_up
	sleep 1
	check "a service whose supervisor is killed too leaves its rules" there
	as disconnect
	check "disconnect repairs that as well" gone
	svc_stop
	svc_start
	sleep 3
fi

echo "   an update that holds traffic"
connect
setsid $masir daemon hold --user "$uid" >/tmp/hold.out 2>&1 &
soon grep -q holding /tmp/hold.out || bad "no hold: $(tail -1 /tmp/hold.out)"
svc_crash
svc_stop
as status --no-check
check "status names nothing left during a hold" hasnt "was killed"
cleanup
check "a cleanup refuses during a hold" has "an update holds traffic"
check "nothing was removed during a hold" there
svc_start
check "the next daemon takes it over" soon tunnel
sleep 2
check "lookups work after the hold" lookups
as disconnect
check "nothing is left after the update" gone

finish

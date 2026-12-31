#!/bin/bash
[ "$(uname -s)" = Linux ] && [ -d /mnt/lima-cidata ] && [ "$(id -u)" = 0 ] || { echo "this runs as root inside a Lima guest only" >&2; exit 2; }
# What a daemon that was killed leaves in the network: masir has to name it, to remove it on
# disconnect, and to leave it alone while a daemon or an update uses it. It needs guest-test.sh
# to have run before, for the service and its subscription.
#
#   sudo bash leftover-test.sh          # SHOW=1 also prints what masir says
set -u
pass=0
fail=0
ok() { printf '   PASS  %s\n' "$*"; pass=$((pass + 1)); }
bad() { printf '   FAIL  %s\n' "$*"; fail=$((fail + 1)); }
check() { local what=$1; shift; if "$@"; then ok "$what"; else bad "$what: $(printf '%s' "${out:-}" | tail -4 | tr '\n' ' ')"; fi; }

u=$(awk -F: '$3>=500 && $3<65534 && $6 ~ /^\/home\// {print $1; exit}' /etc/passwd)
uid=$(id -u "$u")
masir=/usr/local/bin/masir
out=""
code=0
# as says what the person's masir prints without a terminal. An own session keeps it from
# finding one.
as() {
	out=$(setsid su - "$u" -c "$masir $*" </dev/null 2>&1)
	code=$?
	show "masir $*" "without a terminal"
}
# typed is the same in a terminal, where the person types a password.
typed() {
	local terminal="script -qec '$masir $1' /dev/null"
	command -v script >/dev/null || terminal="python3 -c 'import pty, sys; pty.spawn(sys.argv[1:])' $masir $1"
	out=$( (sleep 4; printf 'masir-test\n'; sleep 6) | su - "$u" -c "$terminal" 2>&1 | tr -d '\r')
	code=0
	show "masir $1" "in a terminal"
}
show() {
	[ "${SHOW:-0}" = 1 ] || return 0
	printf '      $ %s   (%s, exit %s)\n' "$1" "$2" "$code"
	printf '%s\n' "$out" | sed 's/\x1b\[[0-9;?]*[a-zA-Z]//g; s/^/      | /' | head -"${LINES_MAX:-24}"
}
cleanup() {
	out=$($masir daemon cleanup 2>&1)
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
lookups() { timeout 8 getent ahosts www.example.com >/dev/null; }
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
	password no
	usermod -p "$hash" "$u"
	printf '   %d passed, %d failed\n' "$pass" "$fail"
	[ "$fail" = 0 ]
	exit
}

hash=$(getent shadow "$u" | cut -d: -f2)
echo "$u:masir-test" | chpasswd
password no
systemctl reset-failed masird 2>/dev/null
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

echo "   a service, which starts again by itself"
kill_session
$masir daemon enable --user "$uid" >/tmp/enable.log 2>&1 || bad "daemon enable: $(tail -1 /tmp/enable.log)"
# Long enough to look at it between the crash and the restart.
mkdir -p /etc/systemd/system/masird.service.d
printf '[Service]\nRestartSec=6\n' >/etc/systemd/system/masird.service.d/masir-test.conf
systemctl daemon-reload
systemctl restart masird
sleep 2
connect
systemctl kill -s KILL masird
sleep 1
check "the service waits for its restart" test "$(systemctl show -p SubState --value masird)" = auto-restart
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
systemctl kill -s KILL masird
systemctl stop masird
check "a service that is stopped after a crash leaves its rules" there
check "lookups fail" broken
as status
check "status says so for a stopped service" has "names don't resolve"
as disconnect
check "disconnect repairs it without starting the service" has "The masir service is stopped, so masir is off."
check "nothing is left" gone
check "lookups work without the service" lookups
systemctl start masird
sleep 3

echo "   an update that holds traffic"
connect
setsid $masir daemon hold --user "$uid" >/tmp/hold.out 2>&1 &
soon grep -q holding /tmp/hold.out || bad "no hold: $(tail -1 /tmp/hold.out)"
systemctl kill -s KILL masird
systemctl stop masird
as status --no-check
check "status names nothing left during a hold" hasnt "was killed"
cleanup
check "a cleanup refuses during a hold" has "an update holds traffic"
check "nothing was removed during a hold" there
systemctl start masird
check "the next daemon takes it over" soon tunnel
sleep 2
check "lookups work after the hold" lookups
as disconnect
check "nothing is left after the update" gone

rm -rf /etc/systemd/system/masird.service.d
systemctl daemon-reload
echo "$filter" >/proc/sys/net/ipv4/conf/all/rp_filter
finish

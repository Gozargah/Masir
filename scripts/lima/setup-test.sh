#!/bin/sh
# masir export and masir apply against a real service, with systemd or OpenRC. Runs as root in
# the guest and installs /tmp/masir as the service.
#
#   sh setup-test.sh            # for the regular user
#   AS=root sh setup-test.sh    # for a machine whose person is root
#
# Every check prints PASS or FAIL; the exit status is non-zero if anything failed.
set -u

# Never on somebody's own machine.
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
u=$(awk -F: '$3>=500 && $3<65534 && $6 ~ /^\/home\// {print $1; exit}' /etc/passwd)
home=$(awk -F: -v u="$u" '$1==u {print $6}' /etc/passwd)
m=/usr/local/bin/masir
work=/tmp/masir-setup-test
# p command: as the person, in a shell of theirs.
if [ "${AS:-}" = root ]; then
	person=root home=/root
	p() { env -i HOME=/root PATH="$PATH" TERM=dumb sh -c "cd; $1"; }
else
	person=$u
	p() { su "$u" -s /bin/sh -c "cd; $1"; }
fi
cfg=$home/.config/masir
echo "   apply and export for $person"

listener=""
cleanup() {
	[ -z "$listener" ] || kill "$listener" 2>/dev/null
	chattr -i "$cfg" 2>/dev/null
	p "masir disconnect; masir daemon disable" >/dev/null 2>&1
	rm -rf "$work" "$cfg" # the next script expects the default port
}
trap 'cleanup; rm -rf "$lock"' EXIT
rm -rf "$work"
mkdir -m 755 "$work"
said() { tr -s '\n ' ' ' <"$work/out" | tail -c 300; }
# run expected-exit command: keeps what it said in $work/out.
run() {
	want=$1
	shift
	p "$*" >"$work/out" 2>&1
	code=$?
	[ "$code" = "$want" ]
}
port_up() { if command -v ss >/dev/null; then ss -ltn; else netstat -ltn; fi | grep -q ":$1 "; }
file() { cat >"$work/$1" && chmod 644 "$work/$1"; }
# What a refused setup must leave as it was: the files, and what masir says.
snapshot() {
	(cd "$cfg" && sha256sum settings.json routing.json 2>/dev/null; ls "$cfg"; p "masir export") 2>&1 | grep -v 'daemon.log'
}
unchanged() { [ "$(snapshot)" = "$before" ] && port_up 7891; }

# What the last run or another script left belongs to somebody else's test.
"$m" daemon disable >/dev/null 2>&1
install -m 0755 /tmp/masir "$m"
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/
rm -rf "$cfg"
run 0 "masir daemon enable" || bad "daemon enable: $(said)"
run 0 "masir connect --proxy --yes --no-check" || bad "connect: $(said)"

file setup.json <<'EOF'
{"version":1,"settings":{"mixedPort":7891},
 "servers":[{"name":"Home","link":"trojan://secret@home.example:443?security=tls"}],
 "rules":[{"name":"ads","match":{"domain":["full:ads.example"]},"target":"block"}],
 "active":{"server":"Home"}}
EOF
run 0 "masir apply $work/setup.json --dry-run" && ! port_up 7891 && ok "a dry run changes nothing" || bad "dry run: exit $code: $(said)"
run 42 "masir apply $work/setup.json --exit-code" && port_up 7891 && ! port_up 7890 && ok "a setup is applied, and the proxy moves to its port" || bad "apply: exit $code: $(said)"
run 0 "masir apply $work/setup.json --exit-code" && grep -q 'Nothing to change' "$work/out" && ok "the same file again changes nothing" || bad "again: exit $code: $(said)"
[ -z "$(find "$cfg" ! -user "$person")" ] && ok "every file belongs to $person" || bad "files of another account: $(find "$cfg" ! -user "$person" | tr '\n' ' ')"
run 0 "masir export -o exported.json" && [ "$(stat -c '%U %a' "$home/exported.json")" = "$person 600" ] && grep -q ads.example "$home/exported.json" &&
	ok "export writes a file only $person can read" || bad "export: exit $code: $(said) $(stat -c '%U %a' "$home/exported.json" 2>&1)"
run 0 "masir apply exported.json --prune --exit-code" && ok "and what it wrote is what is there" || bad "round trip: exit $code: $(said)"
run 0 "cat exported.json | masir apply - --exit-code" && ok "from standard input too" || bad "stdin: exit $code: $(said)"
p "rm -f exported.json"

# Failures, early and late: all of it stays as it was.
before=$(snapshot)
file bad.json <<'EOF'
{"version":1,"settings":{"mixedPort":7892},"rules":[{"name":"x","match":{"domain":["full:x.example"]},"target":"outbound:missing"}]}
EOF
run 40 "masir apply $work/bad.json" && unchanged && ok "a file that can't be right: exit 40, nothing changed" || bad "invalid: exit $code: $(said)"
file fetch.json <<'EOF'
{"version":1,"settings":{"mixedPort":7892},"subscriptions":[{"name":"Gone","url":"http://127.0.0.1:9/sub"}]}
EOF
run 43 "masir apply $work/fetch.json" && unchanged && ok "a subscription that can't be downloaded: exit 43, nothing changed" || bad "fetch: exit $code: $(said)"

file taken.json <<'EOF'
{"version":1,"settings":{"mixedPort":7893},"rules":[{"name":"new","match":{"domain":["full:new.example"]},"target":"direct"}]}
EOF
nc -h 2>&1 | grep -q BusyBox && listen="nc -lk -p 7893" || listen="nc -lk 127.0.0.1 7893"
$listen >/dev/null 2>&1 </dev/null &
listener=$!
sleep 1
port_up 7893 || bad "setup: nothing listens on 7893"
run 1 "masir apply $work/taken.json" && unchanged && ok "a port that is taken: exit 1, nothing changed" || bad "taken port: exit $code: $(said)"
kill "$listener"
wait "$listener" 2>/dev/null
listener=""

# The last step: Xray runs the new setup already when the files can't be saved.
if chattr +i "$cfg" 2>/dev/null; then
	run 1 "masir apply $work/taken.json"
	chattr -i "$cfg"
	[ "$code" = 1 ] && unchanged && ! port_up 7893 && ok "files that can't be saved: exit 1, and the old setup runs" || bad "unsaved: exit $code: $(said)"
else
	bad "chattr can't lock $cfg, so a failed save wasn't tested"
fi
[ ! -e "$cfg/apply-undo.json" ] && ok "nothing is left to undo" || bad "apply-undo.json is left"
run 0 "masir apply $work/taken.json" && port_up 7893 && ok "the same file is applied once nothing is in its way" || bad "at last: exit $code: $(said)"

before=$(p "masir export")
run 0 "masir daemon restart" && [ "$(p "masir export")" = "$before" ] && ok "it survives a restart of the service" || bad "restart: exit $code: $(said)"
if [ "$person" != root ] && p "sudo -n true" 2>/dev/null; then
	of_root=$(ls -la /root/.config/masir 2>&1) # an earlier script may have left it
	run 1 "sudo masir apply $work/setup.json --prune" && grep -q "masir apply $work/setup.json --prune" "$work/out" && grep -qi 'without sudo' "$work/out" &&
		[ "$(ls -la /root/.config/masir 2>&1)" = "$of_root" ] && [ "$(p "masir export")" = "$before" ] && ok "sudo masir apply is refused, with the whole command to run instead" || bad "sudo apply: exit $code: $(said)"
	run 1 "sudo masir export" && ! grep -q mixedPort "$work/out" && ok "and so is sudo masir export" || bad "sudo export: exit $code: $(said)"
fi

printf '   %d passed, %d failed\n' "$pass" "$fail"
[ "$fail" = 0 ]

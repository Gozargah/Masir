#!/bin/sh
# guest-test.sh for a guest without systemd: OpenRC, busybox and musl, as on Alpine, whose
# bash is busybox's ash. Runs as root in the guest and installs /tmp/masir as the service.
#
#   SUB_URL=http://… sh openrc-test.sh          # everything but the boot
#   PHASE=boot sh openrc-test.sh                # after a reboot: the service came back
#   PHASE=remove sh openrc-test.sh              # masir daemon disable leaves nothing
#   AS=root sh openrc-test.sh                   # each of them for a machine whose person is root
#
# Every check prints PASS, FAIL or SKIP; the exit status is non-zero if anything failed.
set -u

# Never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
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
note() { printf '   SKIP  %s\n' "$*"; }
finish() {
	printf '   %d passed, %d failed\n' "$pass" "$fail"
	[ "$fail" = 0 ]
	exit
}

u=$(awk -F: '$3>=500 && $3<65534 && $6 ~ /^\/home\// {print $1; exit}' /etc/passwd)
[ -n "$u" ] || {
	echo "FAIL: no regular user with a home under /home"
	exit 2
}
uid=$(id -u "$u")
person=$u
as_user() { su "$u" -s /bin/sh -c "cd; $1"; }
said=/tmp/root-said.log
if [ "${AS:-}" = root ]; then
	# A root login: no trace of sudo or doas. What it reads is kept, to look for advice about them.
	unset SUDO_UID SUDO_GID SUDO_USER SUDO_COMMAND DOAS_USER
	person=root uid=0 HOME=/root
	export HOME
	as_user() {
		env -i HOME=/root PATH="$PATH" TERM=dumb sh -c "cd; $1" >/tmp/as.out 2>/tmp/as.err
		code=$?
		cat /tmp/as.out /tmp/as.err >>"$said"
		cat /tmp/as.out
		cat /tmp/as.err >&2
		return $code
	}
fi
no_sudo() {
	[ "$person" = root ] || return 0
	! grep -qiE 'sudo|doas|password|normal user' "$said" && ok "root never reads about sudo, doas or another account" ||
		bad "root was told: $(grep -iE 'sudo|doas|password|normal user' "$said" | sort -u | head -3 | tr '\n' ' ')"
}
proxy_up() { netstat -ltn | grep -q ':7890 '; }

# The daemon is the supervisor's only child, and the supervisor names it in its arguments.
masirs() { pgrep -f '/masir (-- )?daemon run'; }
supervisor() { cat /run/masird.pid 2>/dev/null; }
daemon_pid() { s=$(supervisor) && [ -n "$s" ] && pgrep -P "$s"; }
started() { rc-service --quiet masird status; }
answers() { as_user "masir status --no-check" 2>/dev/null | grep -q 'privileged, service'; }
# within waits up to $1 seconds for the rest to succeed.
within() {
	end=$(($(date +%s) + $1))
	shift
	until "$@"; do
		[ "$(date +%s)" -lt "$end" ] || return 1
		sleep 0.2
	done
}
one_daemon() { [ "$(masirs | wc -l)" = 2 ]; } # it and its supervisor
healthy() { started && answers && one_daemon; }
gone() { ! masirs >/dev/null; }
tun_up() { ip link 2>/dev/null | grep -qE ' (tun|utun)[0-9]*:'; }
connected=/var/tmp/masir-connected # the last run left the tunnel on; /tmp is empty after a boot

if [ "${PHASE:-}" = boot ]; then
	within 30 healthy && ok "the service started at boot" || bad "the service did not start at boot: $(rc-service masird status 2>&1)"
	if [ -e "$connected" ]; then
		within 15 tun_up && ok "the tunnel came back with it" || bad "no tunnel after the boot: $(tail -2 /var/log/masird.log | tr '\n' ' ')"
	else
		within 15 proxy_up && ok "the proxy came back with it" || bad "no proxy after the boot: $(tail -2 /var/log/masird.log | tr '\n' ' ')"
	fi
	finish
fi

if [ "${PHASE:-}" = remove ]; then
	rm -f "$connected"
	as_user "masir connect --proxy" >/dev/null 2>&1
	as_user "masir daemon disable" >/tmp/disable.log 2>&1 && ok "masir daemon disable" || bad "daemon disable: $(tail -2 /tmp/disable.log | tr '\n' ' ')"
	gone && ok "neither the daemon nor its supervisor is left" || bad "still running: $(ps -o pid,args | grep '[d]aemon run')"
	[ ! -e /etc/init.d/masird ] && [ -z "$(ls /etc/runlevels/*/masird 2>/dev/null)" ] && [ ! -e /usr/local/lib/masir ] &&
		ok "the script, the runlevel and the service's files are gone" || bad "files are left: $(ls -d /etc/init.d/masird /etc/runlevels/*/masird /usr/local/lib/masir 2>/dev/null)"
	proxy_up && bad "the proxy port is still taken" || ok "the proxy port is free"
	no_sudo
	finish
fi

echo "   host: $(grep PRETTY_NAME /etc/os-release | cut -d= -f2- | tr -d '"') · kernel $(uname -r) · $(rc-status --version)"
echo "   user: $person (uid $uid)"
: >"$said"
rm -f "$connected"
sysctl -qw net.ipv4.ip_unprivileged_port_start=1024 # as on real machines; Lima sets 0

install -m 0755 /tmp/masir /usr/local/bin/masir
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/
if [ "$person" = root ]; then
	rm -rf /root/.config/masir
	as_user "masir connect --proxy --no-check" >/tmp/connect.log 2>&1 && proxy_up && [ -S /var/run/masir/0.sock ] &&
		ok "root connects without a service" || bad "without a service: $(tail -2 /tmp/connect.log | tr '\n' ' ')"
	as_user "masir daemon enable" >/tmp/enable.log 2>&1
else
	masir daemon enable --user "$uid" >/tmp/enable.log 2>&1
fi || {
	bad "masir daemon enable failed: $(tail -1 /tmp/enable.log)"
	finish
}
within 10 healthy && ok "the service runs and answers $person" || bad "after enable: $(rc-service masird status 2>&1), $(as_user 'masir status --no-check' | head -2 | tr '\n' ' ')"
grep -q "daemon run --user $uid\"" /etc/init.d/masird && ok "it serves uid $uid" || bad "it serves another uid: $(grep command_args= /etc/init.d/masird)"
[ -L /etc/runlevels/default/masird ] && ok "it is in the default runlevel" || bad "it is in no default runlevel"

pid=$(daemon_pid)
caps=$(awk '/^CapBnd/ {print $2}' "/proc/$pid/status")
[ "$caps" = 0000000000081403 ] && ok "capabilities are exactly the five of the systemd unit" ||
	bad "CapBnd = $caps, want 0000000000081403 (chown, dac_override, net_bind_service, net_admin, sys_ptrace)"
grep -q '^NoNewPrivs:.1' "/proc/$pid/status" && ok "no new privileges" || bad "NoNewPrivs is not set"

masir daemon restart >/tmp/restart.log 2>&1 && within 10 healthy && [ "$(daemon_pid)" != "$pid" ] &&
	ok "masir daemon restart" || bad "daemon restart: $(tail -1 /tmp/restart.log)"

pid=$(daemon_pid)
kill -9 "$pid"
within 10 healthy && [ "$(daemon_pid)" != "$pid" ] && ok "a killed daemon comes back" || bad "a killed daemon did not come back"

# supervise-daemon answers every exit with a restart, so this needs the daemon's help.
as_user "masir daemon stop" >/tmp/stop.log 2>&1
within 5 gone && sleep 2.5 && gone && ! started && ok "masir daemon stop keeps it stopped" ||
	bad "after daemon stop: $(rc-service masird status 2>&1) $(ps -o pid,args | grep '[d]aemon run')"
as_user "masir daemon start" >/dev/null 2>&1 && within 10 healthy && ok "masir daemon start starts the service" || bad "daemon start did not start the service"

# A restart that meets the daemon's own stop must not leave a supervisor nobody can reach.
lost=0
for i in 1 2 3 4 5; do
	as_user "masir daemon stop" >/dev/null 2>&1
	masir daemon restart >/dev/null 2>&1
	within 10 healthy || lost=$((lost + 1))
done
[ "$lost" = 0 ] && ok "a stop followed at once by a restart ends in one running service, 5 times" ||
	bad "a stop followed by a restart failed $lost of 5 times: $(rc-service masird status 2>&1); $(ps -o pid,args | grep '[d]aemon run')"

timeout 8 /usr/local/lib/masir/masir daemon run --user "$uid" >/tmp/stray.log 2>&1
grep -q "the masir service owns this socket" /tmp/stray.log && within 5 healthy &&
	ok "a stray root daemon refuses to take the service's socket" || bad "stray daemon: $(tail -1 /tmp/stray.log)"

pid=$(daemon_pid)
masir daemon sync-unit --user "$uid" >/tmp/sync.log 2>&1 && [ "$(daemon_pid)" = "$pid" ] &&
	ok "sync-unit leaves a current script and its service alone" || bad "sync-unit restarted an unchanged service: $(tail -1 /tmp/sync.log)"
sed -i '/^no_new_privs/d' /etc/init.d/masird
masir daemon restart >/dev/null 2>&1
within 10 healthy
masir daemon sync-unit --user "$uid" >/tmp/sync.log 2>&1
within 10 healthy && grep -q '^no_new_privs=yes' /etc/init.d/masird && [ -x /etc/init.d/masird ] && grep -q '^NoNewPrivs:.1' "/proc/$(daemon_pid)/status" &&
	ok "sync-unit replaces an old script and restarts the service with it" || bad "sync-unit: $(tail -1 /tmp/sync.log)"

[ "$(stat -c '%u %a' /var/log/masird.log)" = "$uid 600" ] && grep -q 'serving ' /var/log/masird.log &&
	ok "the service logs to /var/log/masird.log, for $person only" || bad "log: $(ls -l /var/log/masird.log)"

if [ "$person" = root ]; then
	su "$u" -s /bin/sh -c "cd; masir status" >/tmp/other.log 2>&1 && bad "$u got through to root's masir" ||
		{ grep -q 'serves root' /tmp/other.log && ok "$u is told that the service serves root" || bad "$u reads: $(head -3 /tmp/other.log | tr '\n' ' ')"; }
fi
as_user "masir connect --proxy --no-check" >/tmp/connect.log 2>&1 && proxy_up && ok "masir connect --proxy opens the proxy port" ||
	bad "connect --proxy: $(tail -3 /tmp/connect.log | tr '\n' ' ')"
no_sudo

if [ -z "${SUB_URL:-}" ]; then
	note "no subscription server; TUN not tested"
	finish
fi
command -v python3 >/dev/null || {
	note "python3 is missing; TUN not tested"
	finish
}
as_user "masir sub add '$SUB_URL' --name lima || masir sub update --name lima" >/tmp/sub.log 2>&1
node=$(as_user "masir sub list --nodes" 2>/dev/null | awk '{for (i=2; i<=NF; i++) if ($i=="lima-test" && $(i-1) ~ /^[0-9a-f]+$/) {print $(i-1); exit}}')
[ -n "$node" ] || {
	bad "the test subscription did not parse: $(tail -1 /tmp/sub.log)"
	finish
}
as_user "masir use '$node'; masir mode proxy; masir disconnect" >/dev/null 2>&1 # the mode: whatever the last test left

lan=$(ip -4 route show default | awk '/ via / {print $3; exit}')
# Ask the network's resolver for example.com's AAAA record, which Xray answers without the
# server: a reply while the tunnel is up is masir's.
ask_lan() {
	timeout 5 python3 - "$1" "$lan" <<-'EOF' 2>/dev/null
		import socket, sys
		proto, server = sys.argv[1:]
		query = b"\x12\x34\x01\0\0\x01\0\0\0\0\0\0\x07example\x03com\0\0\x1c\0\x01"
		s = socket.socket(socket.AF_INET, socket.SOCK_STREAM if proto == "tcp" else socket.SOCK_DGRAM)
		s.settimeout(3)
		s.connect((server, 53))
		s.sendall((b"\0\x1d" if proto == "tcp" else b"") + query)
		reply = s.recv(512)[2 if proto == "tcp" else 0:]
		sys.exit(not (reply[:2] == b"\x12\x34" and reply[3] & 15 == 0))
	EOF
}

resolv=$(cat /etc/resolv.conf)
apk del nftables >/dev/null 2>&1
if ! command -v nft >/dev/null; then
	as_user "timeout 60 masir connect --yes" >/tmp/connect.log 2>&1
	! tun_up && grep -q 'apk add nftables' /tmp/connect.log && ok "without nft, masir refuses TUN and names the package" ||
		bad "without nft: $(tail -3 /tmp/connect.log | tr '\n' ' ')"
	apk add nftables >/tmp/apk.log 2>&1 || {
		bad "apk add nftables: $(tail -1 /tmp/apk.log)"
		finish
	}
else
	note "something else needs nftables here; a system without it is not tested"
fi
as_user "timeout 60 masir connect --yes" >/tmp/connect.log 2>&1
tun_up && ok "TUN is up after masir connect --yes" || bad "no tun device: $(tail -3 /tmp/connect.log | tr '\n' ' ')"
nft list table inet masir_dns >/dev/null 2>&1 && ok "the DNS firewall rule is in place" || bad "there is no DNS firewall rule"
answered=""
for proto in udp tcp; do ask_lan "$proto" && answered="$answered $proto"; done
[ "$answered" = " udp tcp" ] && ok "a program that asks the network's resolver gets an answer from masir" ||
	bad "asking the network's resolver was answered over:${answered:- nothing}, want udp tcp"
[ "$(cat /etc/resolv.conf)" = "$resolv" ] && ok "/etc/resolv.conf is as it was" || bad "/etc/resolv.conf changed"

# An app rule has to find the program behind another user's connection. The test server
# carries nothing, so only a direct rule that matches lets a TLS handshake through. Not with
# 1.1.1.1, which masir's own DNS always reaches through the server.
fetch() {
	as_user "timeout 8 python3 -c 'import socket, ssl
c = ssl.create_default_context(); c.check_hostname = False; c.verify_mode = ssl.CERT_NONE
c.wrap_socket(socket.create_connection((\"1.0.0.1\", 443), 4))'" >/dev/null 2>&1
}
proc=$(basename "$(readlink -f "$(command -v python3)")")
as_user "masir rules remove lima-app" >/dev/null 2>&1
if fetch; then
	bad "a program got through without the app rule, so the rule cannot be checked"
else
	as_user "masir rules add --process '$proc' -o direct --name lima-app" >/tmp/rule.log 2>&1
	fetch && ok "an app rule matches a program the user runs" || bad "the app rule did not match $proc: $(tail -1 /tmp/rule.log)"
	as_user "masir rules remove lima-app" >/dev/null 2>&1
fi

as_user "masir doctor" >/tmp/doctor.log 2>&1
! grep -qiE 'systemd|journalctl|blackhole' /tmp/doctor.log && ok "masir doctor names nothing this system lacks" ||
	bad "masir doctor: $(grep -iE 'systemd|journalctl|blackhole' /tmp/doctor.log | head -2 | tr '\n' ' ')"

# What the CLI asks for once an update is in place: an empty gRPC message.
if curl -V 2>/dev/null | grep -q HTTP2; then
	printf '\0\0\0\0\0' >/tmp/empty.grpc
	before=$(daemon_pid)
	curl -sS -m 15 --http2-prior-knowledge --unix-socket "/var/run/masir/$uid.sock" -H 'content-type: application/grpc' -H 'te: trailers' \
		--data-binary @/tmp/empty.grpc -o /dev/null http://masir/masir.daemon.v1.DaemonService/Restart
	held() { tail -30 /var/log/masird.log | grep -q 'traffic was held for .*the tunnel is back'; }
	within 15 held && within 10 healthy && [ "$(daemon_pid)" = "$before" ] && tun_up &&
		ok "traffic is held while a new version starts, under the same supervisor" || bad "a new version: $(tail -3 /var/log/masird.log | tr '\n' ' ')"
else
	note "no curl with HTTP/2: a restart into a new version isn't checked"
fi
masir daemon restart >/dev/null 2>&1
within 10 healthy && within 15 tun_up && ok "the tunnel comes back with the service" || bad "no tunnel after a restart: $(tail -2 /var/log/masird.log | tr '\n' ' ')"
rc-service --quiet masird stop
! tun_up && ! nft list table inet masir_dns >/dev/null 2>&1 && ask_lan udp && ok "stopping the service gives DNS and routes back" ||
	bad "after a stop: $(ip -4 route show default | tr '\n' ' ')"
rc-service --quiet masird start
within 10 healthy
as_user "masir disconnect" >/dev/null 2>&1
! tun_up && ask_lan udp && ok "DNS is the network's again after masir disconnect" || bad "after disconnect: $(ip -4 route show default | tr '\n' ' ')"
as_user "timeout 60 masir connect --yes" >/dev/null 2>&1
tun_up && touch "$connected" # for PHASE=boot
finish

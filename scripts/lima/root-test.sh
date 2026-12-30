#!/bin/bash
# Runs inside a Lima guest as root, after guest-test.sh or on its own. Checks masir on a
# machine whose operator is root: no sudo trail, no working sudo, and a daemon that serves
# uid 0, with and without the service. Then the guards between root and a regular user.
#
#   SUB_URL=https://… GEO=1 bash root-test.sh
#
# It removes the masir service and root's masir settings from the guest.
set -u

# Never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
	exit 2
}

u=$(awk -F: '$3>=500 && $3<65534 && $6 ~ /^\/home\// {print $1; exit}' /etc/passwd)
[ -n "$u" ] || {
	echo "FAIL: no regular user with a home under /home"
	exit 2
}
uid=$(id -u "$u")

# A private mount namespace where sudo can't run: the guest itself keeps it.
[ -n "${MASIR_ROOT_TEST:-}" ] || MASIR_ROOT_TEST=1 exec unshare -m bash "$0"
sudo_bin=$(command -v sudo) && mount --bind /dev/null "$(readlink -f "$sudo_bin")"

pass=0
fail=0
skip=0
ok() {
	printf '   PASS  %s\n' "$*"
	pass=$((pass + 1))
}
bad() {
	printf '   FAIL  %s\n' "$*"
	fail=$((fail + 1))
}
note() {
	printf '   SKIP  %s\n' "$*"
	skip=$((skip + 1))
}

m=/usr/local/bin/masir
unit=/etc/systemd/system/masird.service
sock=/var/run/masir/0.sock
said=/tmp/root-said.log
out=/tmp/root-out.log
: >"$said"
clean() { env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin TERM=dumb "$@"; }
# r runs masir as a server's root does; its words are kept to look for advice about sudo.
r() {
	clean HOME=/root timeout 60 "$m" "$@" >"$out" 2>&1
	local code=$?
	cat "$out" >>"$said"
	return $code
}
# as_user is the regular account, and behind_sudo its command run through sudo.
as_user() { timeout 20 su - "$u" -c "$m $*" >"$out" 2>&1; }
behind_sudo() { clean HOME=/root SUDO_UID="$uid" SUDO_USER="$u" timeout 20 "$m" "$@" >"$out" 2>&1; }
last() { grep -v '^ *$' "$out" | tail -3 | tr '\n' ' '; }
has() { grep -qF -- "$1" "$out"; }
# check says what must hold: check "text" command...
check() {
	local what=$1
	shift
	if "$@"; then ok "$what"; else bad "$what: $(last)"; fi
}
refused() { # refused "text" command...: it fails, and says text
	local text=$1
	shift
	! "$@" && has "$text"
}
tun_up() { ip -br link 2>/dev/null | grep -qE '^(tun|utun)'; }
active() { [ "$(systemctl is-active masird 2>/dev/null)" = active ]; }

echo "   root pass: $(grep PRETTY_NAME /etc/os-release | cut -d= -f2- | tr -d '"')"
sysctl -qw net.ipv4.ip_unprivileged_port_start=1024
sudo -n true >/dev/null 2>&1 && bad "sudo still runs in this test" || ok "sudo can't run here"
install -m 0755 /tmp/masir "$m"
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/
[ -f "$unit" ] && r daemon disable
rm -rf /root/.config/masir
[ "$(getenforce 2>/dev/null)" = Permissive ] && setenforce 1
since=$(date '+%Y-%m-%d %H:%M:%S')

server=""
trap '[ -n "$server" ] && kill "$server" 2>/dev/null' EXIT
if command -v python3 >/dev/null 2>&1; then
	mkdir -p /tmp/root-sub
	echo 'vless://b831381d-6324-4d53-ad4f-8cda48b30811@192.0.2.10:443?encryption=none&security=tls&sni=www.example.com&type=tcp#probe' >/tmp/root-sub/sub
	python3 -m http.server 8794 --bind 127.0.0.1 --directory /tmp/root-sub >/dev/null 2>&1 &
	server=$!
	SUB_URL=http://127.0.0.1:8794/sub
fi

# --- a session daemon: no service at all ---
# --yes: this runs over SSH, where the tunnel would be on trial (see trial-test.sh).
check "connect without a service" r connect --yes --no-check
check "the tunnel is up in a session daemon" tun_up
[ -S "$sock" ] && ok "the daemon answers on root's socket" || bad "no $sock"
r status --no-check
check "status says it serves root" has "root (uid 0)"
clean HOME="/home/$u" timeout 20 "$m" status --no-check >"$out" 2>&1
check "su without a login shell finds the same daemon" has "root (uid 0)"
[ -f /root/.config/masir/settings.json ] && ok "the settings are in root's home" || bad "no settings in /root/.config/masir"
check "a regular user is told that root is served" refused "already serves root" as_user status
check "a regular user can't install over root's daemon" refused "already serves root" as_user daemon enable
check "a session daemon restarts" r daemon restart
r status --no-check
check "and still serves root" has "root (uid 0)"
check "disconnect" r disconnect
tun_up && bad "the tunnel is still up after disconnect" || ok "the tunnel is down"
check "daemon stop" r daemon stop

# --- the service, serving root ---
check "daemon enable" r daemon enable
check "the service is active" active
grep -q '^ExecStart=.* daemon run --user 0$' "$unit" && ok "the unit serves uid 0" || bad "ExecStart: $(grep ExecStart "$unit")"
if [ -n "${SUB_URL:-}" ]; then
	check "sub add" r sub add "$SUB_URL" --name probe
	r sub list --nodes
	node=$(awk '{for (i=2; i<=NF; i++) if (($i=="probe" || $i=="lima-test") && $(i-1) ~ /^[0-9a-f]+$/) {print $(i-1); exit}}' "$out")
	check "use" r use "$node"
else
	note "no python3 and no SUB_URL: no subscription"
fi
r connect --yes
code=$?
if [ -n "${SUB_URL:-}" ]; then # a server that doesn't answer
	[ "$code" = 30 ] && ok "connect through the service, and hear that its server doesn't respond" || bad "connect: exit $code, want 30: $(last)"
else
	[ "$code" = 0 ] && ok "connect through the service" || bad "connect: exit $code: $(last)"
fi
check "the tunnel is up through the service" tun_up
r status --no-check
check "status says privileged, service" has "Active (privileged, service)"
check "status says it serves root" has "root (uid 0)"
if clean HOME=/root timeout 8 /usr/local/lib/masir/masir daemon run --user 0 >"$out" 2>&1; then
	bad "a stray daemon exited 0 instead of refusing"
else
	check "a stray root daemon is refused" has "the masir service owns this socket"
fi
check "daemon restart" r daemon restart
check "the service is active after it" active
if [ "$(getenforce 2>/dev/null)" = Enforcing ]; then
	domain=$(ps -eZ | awk '$5=="masir" {print $1; exit}')
	case "$domain" in
	*unconfined_service_t*) ok "the daemon serving root runs in unconfined_service_t" ;;
	*) bad "the daemon serving root runs in ${domain:-an unknown domain}" ;;
	esac
fi
# What the CLI asks for once an update is in place: an empty gRPC message.
if curl -V 2>/dev/null | grep -q HTTP2 && tun_up; then
	printf '\0\0\0\0\0' >/tmp/empty.grpc
	asked=$(date '+%Y-%m-%d %H:%M:%S')
	curl -sS -m 15 --http2-prior-knowledge --unix-socket "$sock" -H 'content-type: application/grpc' -H 'te: trailers' \
		--data-binary @/tmp/empty.grpc -o /dev/null http://masir/masir.daemon.v1.DaemonService/Restart >"$out" 2>&1
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		journalctl -u masird --since "$asked" -o cat --no-pager >"$out"
		has 'the tunnel is back' && break
		sleep 1
	done
	check "traffic is held while root's daemon starts a new version" has 'traffic was held for'
	check "until its tunnel is back" has 'the tunnel is back'
else
	note "no curl with HTTP/2, or no tunnel: a restart into a new version isn't checked"
fi
sed -i '/^CapabilityBoundingSet=/d' "$unit" && systemctl daemon-reload
check "sync-unit without --user" r daemon sync-unit
grep -q '^CapabilityBoundingSet=' "$unit" && grep -q -- '--user 0$' "$unit" && active &&
	ok "the unit is back and still serves root" || bad "the unit after sync-unit: $(grep -c . "$unit") lines"
r daemon sync-unit --user "$uid"
grep -q -- '--user 0$' "$unit" && ok "a reconcile for another user keeps serving root" ||
	bad "sync-unit handed the service to uid $uid"
[ "$(stat -c %u /usr/local/lib/masir/updates/0 2>/dev/null)" = 0 ] && ok "updates are staged for uid 0" ||
	bad "no /usr/local/lib/masir/updates/0"
if [ "${GEO:-0}" = 1 ]; then
	r disconnect # the test server carries no traffic
	check "update geo" r update geo --force
	check "the service is active after the update" active
fi

# --- a regular user where root is served ---
start=$SECONDS
check "a regular user is told that the service serves root" refused "service on this machine serves root" as_user status
check "so is connect" refused "service on this machine serves root" as_user connect
check "so is a user behind sudo" refused "service on this machine serves root" behind_sudo status
[ $((SECONDS - start)) -lt 10 ] && ok "none of them waits" || bad "the refusals took $((SECONDS - start)) s"
check "a regular user can't take the service over" refused "Remove that service first" as_user daemon enable
check "disconnect" r disconnect
check "daemon disable" r daemon disable
[ ! -e "$unit" ] && [ ! -S "$sock" ] && ! active && ok "the service and its socket are gone" || bad "something of the service is left"

# --- root where a regular user is served ---
check "root installs the service for a user" r daemon enable --user "$uid"
check "a root shell is refused by name" refused "serves $u, not root" r status
check "with the command to run as that user" has "su - $u -c 'masir status'"
su - "$u" -c "$m status --no-check" >"$out" 2>&1
check "which works" has "$u (uid $uid)"
check "a root shell can't connect beside it" refused "serves $u, not root" r connect
[ ! -S "$sock" ] && ok "no second root daemon started" || bad "$sock exists"
check "nor install over it" refused "Remove that service first" r daemon enable
check "sudo from the user is refused as before" refused "Run it again without sudo" behind_sudo status
check "root restarts the user's service" r daemon restart
check "root removes it without --user" r daemon disable
[ ! -e "$unit" ] && ok "the user's service is gone" || bad "$unit is still there"

if grep -qiE 'sudo|doas|password' "$said"; then
	bad "root was told about sudo: $(grep -iE 'sudo|doas|password' "$said" | sort -u | head -3 | tr '\n' ' ')"
else
	ok "root never reads about sudo or a password"
fi
if [ "$(getenforce 2>/dev/null)" = Enforcing ]; then
	avc=$(journalctl _TRANSPORT=audit --since "$since" --no-pager 2>/dev/null | grep denied | grep -c masir)
	[ "$avc" = 0 ] && ok "SELinux denied masir nothing" || bad "SELinux logged $avc denials for masir"
else
	note "SELinux is not enforcing"
fi
printf '   %d passed, %d failed, %d skipped\n' "$pass" "$fail" "$skip"
[ "$fail" = 0 ]

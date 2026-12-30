#!/bin/sh
# masir in Docker containers, with the image of docs/containers.md: proxy mode without any
# privilege, and TUN mode with the options that page gives. Runs as root on a machine with
# Docker; /tmp/ctx holds the Dockerfile, masir, geoip.dat and geosite.dat.
#
#   sh container-test.sh
#
# Every check prints PASS, FAIL or SKIP; the exit status is non-zero if anything failed.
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
net=masir-test-net
cleanup() {
	docker rm -f masir-proxy masir-tun masir-root >/dev/null 2>&1
	docker volume rm masir-test >/dev/null 2>&1
	docker network rm "$net" >/dev/null 2>&1
}
trap 'cleanup; rm -rf "$lock"' EXIT
cleanup
one_line() { sed '/^$/d' | head -"${1:-3}" | tr '\n' ' '; }

echo "   docker: $(docker version --format '{{.Server.Version}}') on $(grep PRETTY_NAME /etc/os-release | cut -d= -f2- | tr -d '"') · rp_filter $(cat /proc/sys/net/ipv4/conf/all/rp_filter)"
docker build -q -t masir-test /tmp/ctx >/tmp/build.log 2>&1 && ok "the image builds" || {
	bad "docker build: $(tail -3 /tmp/build.log | one_line)"
	exit 1
}

# start name options… -- command…; masir name arguments… runs the CLI as the image's user.
start() {
	name=$1
	shift
	docker rm -f "$name" >/dev/null 2>&1
	docker run -d --name "$name" "$@" >/tmp/run.log 2>&1 || return 1
	i=0
	until masir "$name" status --no-check >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt 40 ] || return 1
		sleep 0.25
	done
}
masir() {
	name=$1
	shift
	docker exec -u masir "$name" timeout 60 masir "$@" 2>&1
}
running() { [ "$(docker inspect -f '{{.State.Running}}' "$1")" = true ]; }
# stop checks that a container ends by itself, not by Docker's kill after 10 seconds.
stop() {
	docker stop "$1" >/dev/null 2>&1
	code=$(docker inspect -f '{{.State.ExitCode}}' "$1")
	[ "$code" = 0 ] && docker logs "$1" 2>&1 | tail -3 | grep -q 'shutting down'
}

echo "   -- proxy mode, without privileges"
start masir-proxy --cap-drop ALL --security-opt no-new-privileges -v masir-test:/home/masir/.config/masir -p 127.0.0.1:17890:7890 masir-test &&
	ok "the daemon runs as a regular user, and the CLI in the container finds it" || bad "no daemon: $(docker logs masir-proxy 2>&1 | tail -2 | one_line)"
out=$(masir masir-proxy daemon enable)
echo "$out" | grep -q 'no service manager' && echo "$out" | grep -q 'daemon run' && ok "daemon enable says what to do instead" || bad "daemon enable: $(echo "$out" | one_line)"
out=$(masir masir-proxy daemon restart)
running masir-proxy && echo "$out" | grep -q 'docker restart' && ok "daemon restart doesn't end the container" || bad "daemon restart: $(echo "$out" | one_line)"
out=$(masir masir-proxy connect)
running masir-proxy && echo "$out" | grep -q 'NET_ADMIN' && ok "connect names the options that TUN mode needs" || bad "connect: $(echo "$out" | one_line)"
out=$(masir masir-proxy update --force --yes)
if echo "$out" | grep -q 'Reinstalling\|is available'; then
	echo "$out" | grep -q 'image' && ok "update leaves the program to the image" || bad "update: $(echo "$out" | one_line)"
else
	printf '   SKIP  %s\n' "update: GitHub didn't answer"
fi
masir masir-proxy settings set allowLan true >/dev/null
masir masir-proxy rules add --ip 1.0.0.1 -o direct --name direct >/dev/null # without a server the proxy blocks the rest
masir masir-proxy connect --proxy >/tmp/connect.log
through() { curl -sk -o /dev/null -m 10 -x http://127.0.0.1:17890 https://1.0.0.1/; }
through && ok "the published port carries traffic" || bad "nothing comes through the published port: $(one_line </tmp/connect.log)"
stop masir-proxy && ok "docker stop ends it cleanly" || bad "docker stop: exit code $code"
docker start masir-proxy >/dev/null
sleep 2
through && ok "a started container goes on where it was" || bad "the proxy didn't come back after docker start"
docker rm -f masir-proxy >/dev/null

echo "   -- root is the person"
said=/tmp/root-said.log
: >"$said"
as_root() { docker exec -u root masir-root timeout 60 masir "$@" >/tmp/root.out 2>&1; code=$?; cat /tmp/root.out >>"$said"; return $code; }
says() { grep -qF -- "$1" /tmp/root.out; }
docker run -d --name masir-root --user root masir-test sleep 600 >/dev/null
as_root daemon enable
says 'masir daemon run --user 0' && ok "daemon enable says how root runs it" || bad "daemon enable: $(one_line </tmp/root.out)"
as_root connect --proxy --no-check && as_root status --no-check && says 'root (uid 0)' && ok "connect --proxy starts a daemon that serves root" || bad "connect --proxy: $(one_line </tmp/root.out)"
as_root daemon restart && as_root status --no-check && says 'root (uid 0)' && ok "a daemon beside the container's program restarts" || bad "daemon restart: $(one_line </tmp/root.out)"
as_root connect
says '--device /dev/net/tun' && ok "connect names the options that TUN mode needs" || bad "connect: $(one_line </tmp/root.out)"
as_root daemon stop && ! docker exec masir-root pgrep -f 'daemon run' >/dev/null && running masir-root && ok "daemon stop" || bad "daemon stop: $(one_line </tmp/root.out)"
docker rm -f masir-root >/dev/null
docker run -d --name masir-root --user root --cap-drop ALL --security-opt no-new-privileges -p 127.0.0.1:17890:7890 masir-test masir daemon run --user 0 >/dev/null
sleep 2
as_root settings set allowLan true && as_root rules add --ip 1.0.0.1 -o direct --name direct && as_root connect --proxy --no-check && through &&
	ok "without any capability, a daemon that serves root carries traffic" || bad "nothing comes through: $(one_line </tmp/root.out) $(docker logs masir-root 2>&1 | tail -2 | one_line)"
as_root daemon restart
running masir-root && says 'docker restart' && ok "daemon restart doesn't end the container" || bad "daemon restart: $(one_line </tmp/root.out)"
stop masir-root && ok "docker stop ends it cleanly" || bad "docker stop: exit code $code"
docker rm -f masir-root >/dev/null
docker run -d --name masir-root --user root --cap-add NET_ADMIN --device /dev/net/tun --sysctl net.ipv4.conf.all.rp_filter=2 --dns 1.1.1.1 masir-test masir daemon run --user 0 >/dev/null
sleep 2
as_root mode direct && as_root connect --no-check && docker exec masir-root ip link | grep -qE ' u?tun[0-9]+:' && ok "connect brings the tunnel up for root" || bad "connect: $(one_line </tmp/root.out)"
docker rm -f masir-root >/dev/null
# A daemon that is killed beside the container's program leaves its rules in the container's
# network, and no service manager starts another one.
docker run -d --name masir-root --user root --cap-add NET_ADMIN --device /dev/net/tun --sysctl net.ipv4.conf.all.rp_filter=2 --dns 1.1.1.1 masir-test sleep 600 >/dev/null
names() { docker exec masir-root timeout 8 wget -T 6 -qO /dev/null http://example.com/ 2>&1 | grep -q 'bad address' && return 1 || return 0; }
as_root mode direct && as_root connect --no-check && docker exec masir-root pkill -KILL -f 'daemon run'
sleep 1
! names && as_root status --no-check && says "names don't resolve" && ok "status names what a killed daemon left" || bad "after a kill: $(one_line </tmp/root.out)"
as_root disconnect && says "Name lookups use the network's own DNS again." && names && ok "disconnect repairs it without a service manager" || bad "disconnect after a kill: $(one_line </tmp/root.out)"
docker rm -f masir-root >/dev/null
! grep -qiE 'sudo|normal user|password' "$said" && ok "root never reads about sudo or another account" || bad "root was told: $(grep -iE 'sudo|normal user|password' "$said" | sort -u | one_line)"

echo "   -- TUN mode"
start masir-tun --user root masir-test masir daemon run --user masir
out=$(masir masir-tun connect)
echo "$out" | grep -q -- '--device /dev/net/tun' && ok "without the options, connect names them" || bad "connect without the options: $(echo "$out" | one_line)"

# A network of one's own, where Docker's resolver is on loopback, is the harder case.
docker network create "$net" >/dev/null
tun="--user root --cap-add NET_ADMIN --cap-add SYS_PTRACE --device /dev/net/tun --sysctl net.ipv4.conf.all.rp_filter=2 --dns 1.1.1.1 --network $net"
# shellcheck disable=SC2086
start masir-tun $tun masir-test masir daemon run --user masir || bad "no daemon: $(docker logs masir-tun 2>&1 | tail -2 | one_line)"
out=$(docker exec masir-tun masir status 2>&1)
echo "$out" | grep -q "su - masir -c 'masir status'" && ok "root is told whom the daemon serves" || bad "root's status: $(echo "$out" | one_line)"
masir masir-tun mode direct >/dev/null
masir masir-tun connect >/tmp/connect.log
docker exec masir-tun ip link | grep -qE ' u?tun[0-9]+:' && ok "TUN is up" || bad "no tun device: $(one_line </tmp/connect.log)"
docker exec masir-tun nft list table inet masir_dns >/dev/null 2>&1 && ok "the DNS firewall rule is in place" || bad "there is no DNS firewall rule"
# A handshake is enough: some addresses answer with a redirect to a name.
fetch() {
	docker exec -u masir masir-tun timeout 8 wget --no-check-certificate -S -O /dev/null "$1" 2>&1 | grep -q 'HTTP/1'
}
# Docker's own default route has metric 0, so that a route of ours beside it is not enough.
docker exec masir-tun ip route get 1.0.0.1 | grep -qE ' dev u?tun' && ok "traffic is routed into the tunnel" || bad "traffic goes past the tunnel: $(docker exec masir-tun ip route get 1.0.0.1 | one_line)"
fetch https://dl-cdn.alpinelinux.org/ && ok "names resolve, and traffic gets out" || bad "names don't resolve: $(docker exec -u masir masir-tun timeout 5 nslookup dl-cdn.alpinelinux.org 2>&1 | one_line)"
if command -v tcpdump >/dev/null; then
	timeout 6 tcpdump -lni any port 53 >/tmp/dns.cap 2>/dev/null &
	sleep 1
	docker exec -u masir masir-tun timeout 4 nslookup masir-leak.example.com >/dev/null 2>&1
	wait $!
	! grep -q masir-leak /tmp/dns.cap && ok "no lookup leaves the container in the clear" || bad "a lookup leaked: $(grep -m1 masir-leak /tmp/dns.cap)"
else
	printf '   SKIP  %s\n' "tcpdump is missing; DNS leaks not checked"
fi

docker run --rm --network container:masir-tun --user masir masir-test sh -c 'ip route get 1.0.0.1 | grep -qE " dev u?tun" && timeout 8 wget --no-check-certificate -S -O /dev/null https://dl-cdn.alpinelinux.org/ 2>&1 | grep -q HTTP/1' &&
	ok "a container that shares its network uses the tunnel" || bad "a container that shares its network doesn't get out through the tunnel"

# With a server that doesn't exist, only an app rule that matches lets a program out.
masir masir-tun sub add 'vless://b831381d-6324-4d53-ad4f-8cda48b30811@192.0.2.1:443?encryption=none&security=tls&sni=www.example.com&type=tcp#dead' --name dead >/tmp/sub.log
masir masir-tun use dead >>/tmp/sub.log
masir masir-tun mode proxy >>/tmp/sub.log
if fetch https://1.0.0.1/; then
	bad "a program got out past the dead server, so the app rule cannot be checked: $(one_line </tmp/sub.log)"
else
	masir masir-tun rules add --process busybox --process ssl_client -o direct --name app >/tmp/rule.log
	fetch https://1.0.0.1/ && ok "an app rule matches a program in the container" || bad "the app rule didn't match: $(one_line </tmp/rule.log)"
fi
masir masir-tun disconnect >/dev/null
fetch https://1.0.0.1/ && ! docker exec masir-tun ip link | grep -qE ' u?tun[0-9]+:' && ok "disconnect gives the network back" || bad "after disconnect: $(docker exec masir-tun ip route | one_line)"
masir masir-tun connect >/dev/null
stop masir-tun && ok "docker stop ends it cleanly with the tunnel up" || bad "docker stop: exit code $code"

printf '   %d passed, %d failed\n' "$pass" "$fail"
[ "$fail" = 0 ]

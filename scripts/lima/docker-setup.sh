#!/bin/sh
# Runs inside a Lima guest as root: installs Docker, and collects in /tmp/ctx what the image of
# container-test.sh is built from. Exit 3: there is no package for this distribution here.

# Never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
	exit 2
}
if command -v apk >/dev/null; then
	apk add -q docker tcpdump curl && { rc-service -q docker status || rc-service -q docker start; }
elif command -v apt-get >/dev/null; then
	apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker.io tcpdump curl
else
	exit 3
fi >/tmp/docker-install.log 2>&1 || { tail -3 /tmp/docker-install.log; exit 1; }
# In a guest that had it already, the test of a firewall reload took Docker's own rules away.
if command -v rc-service >/dev/null; then rc-service -q docker restart; else systemctl restart docker; fi >/dev/null 2>&1
i=0
until docker info >/dev/null 2>&1; do
	i=$((i + 1))
	[ "$i" -lt 30 ] || { echo "Docker didn't start"; exit 1; }
	sleep 1
done
rm -rf /tmp/ctx && mkdir /tmp/ctx && install -m 0755 /tmp/masir /tmp/ctx/ && cp /tmp/geoip.dat /tmp/geosite.dat /tmp/Dockerfile /tmp/ctx/

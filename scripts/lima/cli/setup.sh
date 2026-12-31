#!/bin/bash
# Prepares the guest for the command-line scenarios; run as root, safe to run again.
# /opt/e2e holds what the host copied: bin/masir-0.99.0, build/geo and releases/.
set -eu

# Never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest"
	exit 2
}
{ command -v tmux && command -v doas || { apt-get update -q && apt-get install -yq tmux opendoas; }; } >/dev/null
# Lima lets any process bind port 53 and lets its user sudo freely; people's machines don't.
sysctl -qw net.ipv4.ip_unprivileged_port_start=1024
install -m 0755 /opt/e2e/bin/masir-0.99.0 /usr/local/bin/masir
install -m 0644 /opt/e2e/build/geo/geoip.dat /opt/e2e/build/geo/geosite.dat /usr/local/bin/
chmod -R a+rX /opt/e2e
rm -f /opt/e2e/releases/mode
pkill -f 'fixtures.py releases' || true
setsid -f python3 /opt/e2e/cli/fixtures.py releases --port 18090 --dir /opt/e2e/releases </dev/null >/tmp/releases.log 2>&1

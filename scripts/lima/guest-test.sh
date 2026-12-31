#!/bin/bash
# Runs inside a Lima guest as root. Installs the Linux binary as the service and checks
# what the repo promises on Linux: the unit's capabilities, the sandbox, the TUN, the
# service's ownership of its socket, and SELinux where it exists.
#
#   SUB_URL=https://… GEO=1 bash guest-test.sh
#   ONLY=no-ipv6 bash guest-test.sh   # after a full run, booted with ipv6.disable=1
#
# Every check prints PASS, FAIL or SKIP; the exit status is non-zero if anything failed.
set -u

# Never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
	exit 2
}
began=$(date '+%F %T') # the guest is reused, and so is its journal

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

# The guest's regular user: Lima maps the host account, so it is 501 on macOS and the
# host uid on Linux. Never pick a system account (uid < 500, home outside /home).
u=$(awk -F: '$3>=500 && $3<65534 && $6 ~ /^\/home\// {print $1; exit}' /etc/passwd)
[ -n "$u" ] || {
	echo "FAIL: no regular user with a home under /home"
	exit 2
}
uid=$(id -u "$u")

echo "   host: $(grep PRETTY_NAME /etc/os-release | cut -d= -f2- | tr -d '"') · kernel $(uname -r) · systemd $(systemctl --version | awk 'NR==1 {print $2}')"
echo "   user: $u (uid $uid)"

# Lima lets every process bind ports below 1024. Real distributions don't, and with that
# setting a unit without CAP_NET_BIND_SERVICE passes here and fails for people.
sysctl -qw net.ipv4.ip_unprivileged_port_start=1024 ||
	bad "cannot restore the kernel's privileged-port limit; the DNS check proves nothing"

install -m 0755 /tmp/masir /usr/local/bin/masir
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/
/usr/local/bin/masir daemon enable --user "$uid" >/tmp/enable.log 2>&1 || {
	bad "masir daemon enable failed: $(tail -1 /tmp/enable.log)"
	exit 1
}
systemctl reset-failed masird >/dev/null 2>&1
systemctl restart masird >/dev/null 2>&1

i=0
while [ "$i" -lt 40 ] && [ "$(systemctl is-active masird 2>/dev/null)" != active ]; do
	i=$((i + 1))
	sleep 0.5
done

[ "$(systemctl is-active masird 2>/dev/null)" = active ] &&
	ok "the service is active" ||
	bad "the service is not active: $(systemctl show -p Result --value masird)"

caps=$(systemctl show -p CapabilityBoundingSet --value masird 2>/dev/null)
want_caps="cap_chown cap_dac_override cap_net_admin cap_net_bind_service cap_sys_ptrace"
[ "$(printf '%s\n' $caps | sort | tr '\n' ' ')" = "$want_caps " ] &&
	ok "capabilities are exactly $want_caps" ||
	bad "CapabilityBoundingSet = ${caps:-empty}, want $want_caps"

[ "$(systemctl show -p ProtectSystem --value masird 2>/dev/null)" = full ] &&
	ok "ProtectSystem=full" ||
	bad "ProtectSystem is not full"

# The updater reconciles the service definition: a unit installed by an older masir must
# be rewritten from the service's binary and applied, not left until the next reinstall.
unit=/etc/systemd/system/masird.service
if [ -f "$unit" ]; then
	cp "$unit" /tmp/unit.before
	sed -i '/^CapabilityBoundingSet=/d' "$unit"
	systemctl daemon-reload
	systemctl restart masird
	sleep 2
	if /usr/local/bin/masir daemon sync-unit --user "$uid" >/tmp/sync-unit.log 2>&1 &&
		grep -q '^CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_NET_ADMIN CAP_NET_BIND_SERVICE CAP_SYS_PTRACE' "$unit" &&
		[ "$(systemctl is-active masird 2>/dev/null)" = active ]; then
		ok "daemon sync-unit reconciles an old definition and the service comes back"
	else
		bad "daemon sync-unit did not restore the unit: $(tail -1 /tmp/sync-unit.log)"
	fi
else
	note "no systemd unit file to reconcile"
fi

status=$(su - "$u" -c "/usr/local/bin/masir status --no-check" 2>&1)
case "$status" in
*"Active (privileged, service)"*) ok "masir status reaches the service as $u" ;;
*) bad "masir status as $u: $(printf '%s' "$status" | head -3 | tr '\n' ' ')" ;;
esac

# The socket belongs to the service: a second, unsupervised daemon must not take it.
if timeout 8 /usr/local/lib/masir/masir daemon run --user "$uid" >/tmp/stray.log 2>&1; then
	bad "a stray daemon exit 0 instead of refusing"
elif grep -q "the masir service owns this socket" /tmp/stray.log; then
	ok "a stray root daemon refuses to take the service's socket"
else
	bad "stray daemon did not refuse: $(tail -1 /tmp/stray.log)"
fi
[ "$(systemctl is-active masird 2>/dev/null)" = active ] &&
	ok "the service survived the stray daemon" ||
	bad "the stray daemon stopped the service"

pid=$(systemctl show -p MainPID --value masird 2>/dev/null)
if [ -n "$pid" ] && command -v nsenter >/dev/null 2>&1; then
	if nsenter -t "$pid" -m -- sh -c 'touch /usr/bin/.masir-probe' 2>/dev/null; then
		bad "/usr/bin is writable inside the unit"
	else
		ok "/usr/bin is read-only inside the unit"
	fi
	if nsenter -t "$pid" -m -- sh -c 'touch /usr/local/lib/masir/.probe && rm -f /usr/local/lib/masir/.probe' 2>/dev/null; then
		ok "/usr/local/lib/masir stays writable for updates"
	else
		bad "/usr/local/lib/masir is read-only inside the unit"
	fi
	if nsenter -t "$pid" -m -- sh -c 'touch /etc/.masir-probe' 2>/dev/null; then
		bad "/etc is writable inside the unit"
	else
		ok "/etc is read-only inside the unit"
	fi
else
	note "nsenter or the service PID is missing; sandbox probes not run"
fi

# A machine that people reach from the internet: the default route leads to the namespace
# masir-peer, where a client with the address 203.0.113.50 lives. masir-box stands in for a
# container with a published port. Lima's own SSH comes from the connected network, so it
# survives whatever happens here.
peer() { ip netns exec masir-peer "$@"; }
as_user() { su - "$u" -c "/usr/local/bin/masir $*"; }
# Ask a service for its first line, as a new connection from the internet. $1 is the
# client's address, $2 the server's and $3 its port.
banner() { peer timeout 6 bash -c "exec 3<>/dev/tcp/$1/$2 && { [ $2 = 22 ] || printf 'GET / HTTP/1.0\r\n\r\n' >&3; } && head -1 <&3" 2>/dev/null | tr -d '\r\n'; }
# An SSH session in which the server speaks all the time, so that a reset ends it at once.
hold() {
	peer ssh -n -i /run/masir-inbound/key -o BatchMode=yes -o StrictHostKeyChecking=no \
		-o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$u@$1" \
		'while :; do echo tick; sleep 0.05; done' >"/run/masir-inbound/$2" 2>&1 &
}
# The session is alive if it got further in the last seconds.
alive() {
	local before after
	before=$(wc -l <"/run/masir-inbound/$1")
	sleep 3
	after=$(wc -l <"/run/masir-inbound/$1")
	[ "$after" -ge $((before + 20)) ]
}
# Packets to a public address that pass by the tunnel, for a connection of this machine.
bypass() {
	# Without the mark: Xray connects directly itself where a rule says so, and must.
	nft -f - <<-EOF
		table inet masir_test {
		 chain out {
		  type filter hook postrouting priority 10;
		  oifname "pub0" ip daddr 198.51.100.0/24 meta mark != 0x353 counter
		 }
		}
	EOF
	timeout 3 bash -c 'exec 3<>/dev/tcp/198.51.100.7/80' 2>/dev/null
	nft list table inet masir_test | awk '/daddr 198.51.100.0/ {for (i=1; i<NF; i++) if ($i=="packets") print $(i+1)}'
	nft delete table inet masir_test
}
leftovers() {
	ip rule
	ip -6 rule
	ip route show table 7353 2>/dev/null
	ip -6 route show table 7353 2>/dev/null
	nft list tables 2>/dev/null | grep masir_tun
}
# IPv6 can be off in two ways: the disable_ipv6 sysctl, where the kernel refuses addresses
# and routes, and the kernel parameter ipv6.disable=1, where it knows nothing of IPv6. $1
# says which. Nothing may be tried that fails, now or by the check that runs every 10 s.
check_without_ipv6() {
	local since report said
	since=$(date '+%F %T')
	as_user connect --yes >/tmp/connect.log 2>&1
	ip -br link | grep -qE '^utun' && ok "$1: the tunnel comes up" || {
		bad "$1: no tunnel: $(tail -4 /tmp/connect.log | tr '\n' ' ')"
		return
	}
	case "$(ip -4 route get 1.1.1.1)" in *"dev utun"*) ok "$1: IPv4 goes into the tunnel" ;; *) bad "$1: IPv4 passes by the tunnel" ;; esac
	[ -z "$(ip -6 rule 2>/dev/null | grep -E 'lookup 7353|fwmark')" ] || bad "$1: there are routing rules for IPv6"
	report=$(as_user doctor 2>&1)
	printf '%s\n' "$report" | grep -qE 'Default route: +✔' && printf '%s\n' "$report" | grep -qE 'Inbound connections: +✔' &&
		! printf '%s\n' "$report" | grep -qE 'IPv6 path: +[^✔]' && ok "$1: doctor finds nothing wrong with the network" ||
		bad "$1: doctor: $(printf '%s\n' "$report" | grep -E 'route|Inbound|IPv6' | tr '\n' ' ')"
	[ "$(timeout 21 ip monitor rule 2>/dev/null | wc -l)" = 0 ] &&
		! journalctl -u masird --since "$since" -o cat --no-pager | grep -E 'tunnel routes:|rule was removed' &&
		ok "$1: nothing is repaired again and again" || bad "$1: the daemon keeps repairing"
	said=$(timeout 6 /usr/local/bin/masir daemon hold --user "$uid" 2>/tmp/hold.log | head -1)
	[ "$said" = holding ] && ok "$1: an update can hold traffic" || bad "$1: an update can't hold traffic: $said $(tail -1 /tmp/hold.log)"
	as_user disconnect >/dev/null 2>&1
	[ -z "$(leftovers 2>/dev/null | grep -E '7353|0x353|masir_tun')" ] && ok "$1: disconnect removes everything" ||
		bad "$1: disconnect leaves: $(leftovers 2>/dev/null | grep -E '7353|0x353|masir_tun' | tr '\n' ' ')"
}
check_inbound() {
	command -v nft >/dev/null 2>&1 && command -v ssh >/dev/null 2>&1 || {
		note "nft or ssh is missing; connections from the network cannot be checked"
		return
	}
	local home v6=1 clean
	home=$(getent passwd "$u" | cut -d: -f6)
	mkdir -p /run/masir-inbound
	ssh-keygen -q -t ed25519 -N '' -C masir-inbound-test -f /run/masir-inbound/key
	cat /run/masir-inbound/key.pub >>"$home/.ssh/authorized_keys"

	ip netns add masir-peer
	# Many clouds have a smaller MTU than the tunnel's 1500.
	ip link add pub0 mtu 1400 type veth peer name gw0 mtu 1400 netns masir-peer
	ip addr add 10.200.0.1/30 dev pub0
	ip link set pub0 up
	peer sysctl -qw net.ipv4.ip_forward=1
	peer ip link set lo up
	peer ip addr add 10.200.0.2/30 dev gw0
	peer ip link set gw0 up
	peer ip addr add 203.0.113.50/32 dev lo
	peer ip route add default via 10.200.0.1 src 203.0.113.50
	ip route add default via 10.200.0.2 dev pub0 metric 50
	ip addr add 2001:db8:1::1/64 dev pub0 nodad 2>/dev/null &&
		peer ip addr add 2001:db8:1::2/64 dev gw0 nodad &&
		peer ip addr add 2001:db8:2::50/128 dev lo &&
		peer ip -6 route add default via 2001:db8:1::1 src 2001:db8:2::50 &&
		ip -6 route add default via 2001:db8:1::2 dev pub0 metric 50 || v6=0
	# The peer reaches 10.200.0.1 over the shared link, so its source has to be chosen.
	peer ip route change 10.200.0.0/30 dev gw0 src 203.0.113.50
	peer ip -6 route change 2001:db8:1::/64 dev gw0 src 2001:db8:2::50 2>/dev/null ||
		peer ip -6 route replace 2001:db8:1::1/128 dev gw0 src 2001:db8:2::50
	clean=$(leftovers)
	case "$(banner 10.200.0.1 22)" in SSH-*) ;; *)
		bad "the test network does not work even without masir"
		return
		;;
	esac

	# Without a firewall the kernel tracks no connections yet, which is the hard case for
	# the ones that exist already. Lima has a table of its own, which would make it.
	nft flush ruleset
	hold 10.200.0.1 held4
	[ "$v6" = 1 ] && hold 2001:db8:1::1 held6
	sleep 2
	as_user connect --yes >/tmp/connect.log 2>&1
	ip -br link | grep -qE '^utun' || bad "no tunnel for the inbound checks: $(tail -2 /tmp/connect.log | tr '\n' ' ')"
	nft delete table inet masir_tun 2>/dev/null && bad "a firewall reload can remove the marks: $(journalctl -u masird -n 20 --no-pager -o cat | grep 'tunnel routes' | tail -1)" ||
		ok "nobody but the daemon can remove the marks"
	alive held4 && ok "an SSH session survives connect" || bad "an SSH session died on connect"
	case "$(banner 10.200.0.1 22)" in SSH-*) ok "a new connection from the internet reaches a service" ;; *) bad "a new connection from the internet gets no answer" ;; esac
	[ "$(peer timeout 20 ssh -n -i /run/masir-inbound/key -o BatchMode=yes -o StrictHostKeyChecking=no \
		-o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$u@10.200.0.1" 'head -c 20000000 /dev/zero' | wc -c)" = 20000000 ] &&
		ok "a download over that connection finishes" || bad "a download over that connection stalls"
	if [ "$v6" = 1 ]; then
		alive held6 && ok "an IPv6 SSH session survives connect" || bad "an IPv6 SSH session died on connect"
		case "$(banner 2001:db8:1::1 22)" in SSH-*) ok "a new IPv6 connection reaches a service" ;; *) bad "a new IPv6 connection gets no answer" ;; esac
	else
		note "no IPv6 in this guest"
	fi
	peer ping -c 1 -W 2 -I 203.0.113.50 10.200.0.1 >/dev/null 2>&1 && ok "the machine answers a ping from the internet" || bad "no answer to a ping from the internet"
	[ "$(bypass)" = 0 ] && ok "the machine's own traffic goes into the tunnel" || bad "the machine's own traffic passes by the tunnel"

	as_user disconnect >/dev/null 2>&1
	alive held4 && ok "the SSH session survives disconnect" || bad "the SSH session died on disconnect"
	[ "$(leftovers)" = "$clean" ] && ok "disconnect removes the routes, rules and marks" ||
		bad "disconnect leaves something: $(diff <(echo "$clean") <(leftovers) | tr '\n' ' ')"
	[ "$(bypass)" -gt 0 ] && ok "the machine's own traffic is direct again" || bad "the count of direct traffic proves nothing"

	# A default route without a metric beats every other one in the main table.
	ip route del default via 10.200.0.2 dev pub0 metric 50
	ip route add default via 10.200.0.2 dev pub0
	# The published port, as Docker does it.
	ip netns add masir-box
	ip link add box0 type veth peer name eth0 netns masir-box
	ip addr add 172.30.0.1/24 dev box0
	ip link set box0 up
	ip netns exec masir-box ip link set lo up
	ip netns exec masir-box ip addr add 172.30.0.2/24 dev eth0
	ip netns exec masir-box ip link set eth0 up
	ip netns exec masir-box ip route add default via 172.30.0.1
	local forward
	forward=$(cat /proc/sys/net/ipv4/ip_forward)
	sysctl -qw net.ipv4.ip_forward=1
	publish() {
		nft -f - <<-EOF
			table ip masir_box {
			 chain pre { type nat hook prerouting priority -100; iifname "pub0" tcp dport 8080 dnat to 172.30.0.2:80; }
			 chain post { type nat hook postrouting priority 100; ip saddr 172.30.0.0/24 oifname != "box0" masquerade; }
			}
		EOF
	}
	publish
	command -v python3 >/dev/null 2>&1 &&
		(cd /run/masir-inbound && exec ip netns exec masir-box python3 -m http.server 80 >/dev/null 2>&1) &
	sleep 1
	as_user connect --yes >/tmp/connect.log 2>&1
	[ "$(bypass)" = 0 ] && ok "the tunnel has the traffic beside a default route without a metric" ||
		bad "a default route without a metric takes the traffic past the tunnel"
	alive held4 && ok "the SSH session survives another connect" || bad "the SSH session died on another connect"
	if command -v python3 >/dev/null 2>&1; then
		case "$(banner 10.200.0.1 8080)" in HTTP/*) ok "a published container port answers" ;; *) bad "a published container port does not answer" ;; esac
	else
		note "python3 is missing; the published port cannot be checked"
	fi
	case "$(ip route get 198.51.100.7 from 172.30.0.2 iif box0 2>&1)" in
	*"dev utun"*) ok "a container's own traffic goes into the tunnel" ;;
	*) bad "a container's own traffic passes by the tunnel" ;;
	esac

	# What a restart of nftables.service does. One lost packet is enough to end a session.
	for _ in $(seq 20); do
		nft flush ruleset
		publish
		sleep 0.1
	done
	alive held4 && ok "the SSH session survives reloads of the firewall" || bad "the SSH session died on a reload of the firewall"
	# What a restart of systemd-networkd does.
	ip rule del pref 32765
	sleep 1
	ip rule | grep -q '^32765:' && ok "a removed routing rule comes back" || bad "a removed routing rule does not come back"

	# The strict filter looks up the way back of each packet.
	as_user disconnect >/dev/null 2>&1
	for f in /proc/sys/net/ipv4/conf/*/rp_filter; do echo "$f $(cat "$f")"; done >/run/masir-inbound/rp_filter
	for f in /proc/sys/net/ipv4/conf/*/rp_filter; do echo 1 >"$f"; done
	as_user connect --yes >/tmp/connect.log 2>&1
	case "$(banner 10.200.0.1 22)" in SSH-*) ok "connections get in with the strict reverse path filter" ;; *) bad "the strict reverse path filter drops connections" ;; esac
	while read -r f value; do echo "$value" >"$f"; done </run/masir-inbound/rp_filter

	# A crash, after which systemd starts the daemon again.
	systemctl kill -s KILL masird
	sleep 8
	case "$(banner 10.200.0.1 22)" in SSH-*) ok "a service answers after the daemon crashed" ;; *) bad "a service does not answer after the daemon crashed" ;; esac
	as_user disconnect >/dev/null 2>&1
	[ "$(leftovers)" = "$clean" ] && ok "nothing is left of the crashed daemon" ||
		bad "the crashed daemon left something: $(diff <(echo "$clean") <(leftovers) | tr '\n' ' ')"

	# Without nft, services of the machine itself still answer.
	local nft_path
	nft_path=$(readlink -f "$(command -v nft)")
	: >/run/masir-inbound/none
	mount --bind /run/masir-inbound/none "$nft_path"
	as_user connect --yes >/tmp/connect.log 2>&1
	if ip -br link | grep -qE '^utun'; then
		case "$(banner 10.200.0.1 22)" in SSH-*) ok "without nft a service still answers" ;; *) bad "without nft a service does not answer" ;; esac
		alive held4 && ok "without nft the SSH session survives" || bad "without nft the SSH session died"
		grep -q nftables /tmp/connect.log && ok "connect says what does not work without nft" || bad "connect does not warn without nft: $(tr '\n' ' ' </tmp/connect.log)"
	else
		note "the tunnel needs nft here: $(tail -1 /tmp/connect.log)"
	fi
	as_user disconnect >/dev/null 2>&1
	umount "$nft_path"

	if [ -d /proc/sys/net/ipv6 ]; then
		local all default
		all=$(cat /proc/sys/net/ipv6/conf/all/disable_ipv6) default=$(cat /proc/sys/net/ipv6/conf/default/disable_ipv6)
		sysctl -qw net.ipv6.conf.all.disable_ipv6=1 net.ipv6.conf.default.disable_ipv6=1
		check_without_ipv6 "disable_ipv6=1"
		# Off for new interfaces, while another one has it: that traffic belongs in the tunnel.
		sysctl -qw net.ipv6.conf.all.disable_ipv6=0 net.ipv6.conf.default.disable_ipv6=1
		ip addr add 2001:db8:1::1/64 dev pub0 nodad 2>/dev/null
		as_user connect --yes >/tmp/connect.log 2>&1
		case "$(ip -6 route get 2001:db8:ffff::1 2>&1)" in
		*"dev utun"*) ok "IPv6 that only new interfaces lack goes into the tunnel" ;;
		*) bad "IPv6 that only new interfaces lack passes by the tunnel: $(tail -2 /tmp/connect.log | tr '\n' ' ')" ;;
		esac
		as_user disconnect >/dev/null 2>&1
		sysctl -qw net.ipv6.conf.all.disable_ipv6="$all" net.ipv6.conf.default.disable_ipv6="$default"
	fi

	# Stopping the daemon has to clean up as well.
	as_user connect --yes >/dev/null 2>&1
	systemctl stop masird
	[ "$(leftovers)" = "$clean" ] && ok "stopping the service removes the routes, rules and marks" ||
		bad "stopping the service leaves something: $(diff <(echo "$clean") <(leftovers) | tr '\n' ' ')"
	alive held4 && ok "the SSH session outlived everything" || bad "the SSH session died on the way"
	# Nothing but the loss of the process that keeps the marks can end a session.
	systemctl start masird
	sleep 3
	pkill -KILL -x nft
	sleep 1
	nft list tables | grep -qx 'table inet masir_tun' && ok "the marks come back when they are lost" || bad "the marks do not come back when they are lost"
	as_user disconnect >/dev/null 2>&1

	pkill -f 'http.server 80$' 2>/dev/null
	pkill -f /run/masir-inbound/key 2>/dev/null
	nft delete table ip masir_box
	ip netns del masir-box
	ip netns del masir-peer
	ip link del pub0 2>/dev/null
	ip link del box0 2>/dev/null
	sysctl -qw net.ipv4.ip_forward="$forward"
	sed -i '/masir-inbound-test/d' "$home/.ssh/authorized_keys"
	rm -rf /run/masir-inbound
}

finish() {
	printf '   %d passed, %d failed, %d skipped\n' "$pass" "$fail" "$skip"
	[ "$fail" = 0 ]
	exit
}

# The service and its subscription are there from the full run.
if [ "${ONLY:-}" = no-ipv6 ]; then
	[ -d /proc/sys/net/ipv6 ] && bad "the kernel still has IPv6, so this proves nothing"
	check_without_ipv6 "ipv6.disable=1"
	check_inbound
	finish
fi

if [ -n "${SUB_URL:-}" ]; then
	su - "$u" -c "/usr/local/bin/masir sub add '$SUB_URL' --name lima" >/tmp/sub.log 2>&1 ||
		su - "$u" -c "/usr/local/bin/masir sub update --name lima" >/tmp/sub.log 2>&1
	node=$(su - "$u" -c "/usr/local/bin/masir sub list --nodes" 2>/dev/null | awk '{for (i=2; i<=NF; i++) if ($i=="lima-test" && $(i-1) ~ /^[0-9a-f]+$/) {print $(i-1); exit}}')
	if [ -z "$node" ]; then
		bad "the test subscription did not parse: $(tail -1 /tmp/sub.log)"
	else
		su - "$u" -c "/usr/local/bin/masir use '$node'" >/tmp/use.log 2>&1 ||
			bad "masir use failed: $(tail -1 /tmp/use.log)"
		su - "$u" -c "/usr/local/bin/masir mode proxy" >/dev/null 2>&1 # whatever the last test left
		su - "$u" -c "/usr/local/bin/masir connect --yes" >/tmp/connect.log 2>&1
		if ip -br link 2>/dev/null | grep -qE '^(tun|utun)'; then
			ok "TUN is up after masir connect --yes"
		else
			bad "no tun device after connect: $(tail -2 /tmp/connect.log | tr '\n' ' ')"
		fi
		if ss -Hlnu 2>/dev/null | grep -qF '127.0.2.2:53 ' && ss -Hlnt 2>/dev/null | grep -qF '127.0.2.2:53 '; then
			ok "the local DNS resolver listens on 127.0.2.2:53 (UDP and TCP)"
		else
			bad "nothing listens on 127.0.2.2:53: $(tail -2 /tmp/connect.log | tr '\n' ' ')"
		fi
		su - "$u" -c "/usr/local/bin/masir status --no-check" 2>/dev/null | grep -q "TUN" &&
			ok "status reports TUN mode" ||
			bad "status does not report TUN mode"
		dev=$(ip -4 route show default | awk '/ via / {for (i=1; i<NF; i++) if ($i=="dev") print $(i+1); exit}')
		# An app rule has to find the program behind a connection, which belongs to another
		# user than the daemon. The test server carries no traffic, so only a direct rule that
		# matches lets curl through. What it asks for comes from the host: a reply lost on the
		# internet would look like a rule that doesn't match.
		app_host=${SUB_URL#*://}
		app_host=${app_host%%/*}
		app_ip=$(getent ahostsv4 "${app_host%%:*}" | awk '{print $1; exit}')
		if ! command -v curl >/dev/null 2>&1 || ! nft --version >/dev/null 2>&1 || [ -z "$app_ip" ]; then
			note "curl, nft or the host's address is missing; app rules cannot be checked"
		else
			nft -f - <<-EOF
				add table ip masir_test_app
				delete table ip masir_test_app
				table ip masir_test_app {
				 chain out {
				  type nat hook output priority -100;
				  oifname "$dev" ip daddr 198.51.100.7 tcp dport 80 dnat to $app_ip:${app_host##*:}
				 }
				}
			EOF
			fetch() { su - "$u" -c "curl -s -m 3 -o /dev/null http://198.51.100.7/" >/dev/null 2>&1; }
			su - "$u" -c "/usr/local/bin/masir rules remove lima-app" >/dev/null 2>&1
			if ! curl -s -m 3 -o /dev/null --interface "$dev" http://198.51.100.7/; then
				bad "the host doesn't answer outside the tunnel, so the app rule cannot be checked"
			elif fetch; then
				bad "curl got through without the app rule, so the rule cannot be checked"
			else
				missed=0
				for _ in 1 2 3 4 5 6 7 8 9 10; do
					su - "$u" -c "/usr/local/bin/masir rules add --process curl -o direct --name lima-app" >/tmp/rule.log 2>&1
					fetch || missed=$((missed + 1))
					su - "$u" -c "/usr/local/bin/masir rules remove lima-app" >/dev/null 2>&1
				done
				[ "$missed" = 0 ] && ok "an app rule matches a program's first request, 10 times of 10" ||
					bad "the app rule missed the first request $missed times of 10: $(tail -1 /tmp/rule.log)"
				# Xray keeps a list of the machine's addresses. Connections forwarded from a container,
				# which has none of them, make it read the list again just before the tunnel's changes.
				ip netns add masir-test
				ip link add masir-test0 type veth peer name masir-test1 netns masir-test
				ip addr add 10.200.200.1/24 dev masir-test0
				ip link set masir-test0 up
				ip -n masir-test addr add 10.200.200.2/24 dev masir-test1
				ip -n masir-test link set masir-test1 up
				ip -n masir-test route add default via 10.200.200.1
				forward=$(sysctl -n net.ipv4.ip_forward)
				sysctl -qw net.ipv4.ip_forward=1
				(while :; do ip netns exec masir-test curl -s -m 0.1 -o /dev/null http://198.51.100.9/; done) &
				container=$!
				missed=0
				for net in 21 22 23 24 25; do
					su - "$u" -c "/usr/local/bin/masir settings set gateway 10.10.$net.1/24" >/dev/null 2>&1
					su - "$u" -c "/usr/local/bin/masir rules add --process curl -o direct --name lima-app" >/tmp/rule.log 2>&1
					ip -4 -br addr | grep -qF "10.10.$net.1/" && fetch || missed=$((missed + 1))
					su - "$u" -c "/usr/local/bin/masir rules remove lima-app" >/dev/null 2>&1
				done
				kill "$container"
				wait "$container" 2>/dev/null
				[ "$missed" = 0 ] && ok "an app rule matches as soon as the tunnel has another address, 5 times of 5" ||
					bad "the app rule did not match after the tunnel's address changed, $missed times of 5"
				su - "$u" -c "/usr/local/bin/masir settings reset gateway" >/dev/null 2>&1
				sysctl -qw "net.ipv4.ip_forward=$forward"
				ip netns delete masir-test
			fi
			nft delete table ip masir_test_app
		fi
		# Count the DNS packets that leave for the network, past Masir's own rule: Xray's carry
		# its mark, any other is a leak. systemd-resolved is asked for a name that fails, and
		# the network's resolver is asked directly. The same lookups after disconnecting prove
		# that the count works.
		lan=$(ip -4 route show default | awk '/ via / {print $3; exit}')
		# Ask the network's resolver for example.com's AAAA record, which Xray answers without
		# the server. $1 is udp or tcp; it succeeds when a reply without an error comes back.
		ask_lan() {
			local query='\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x1c\x00\x01' at=1
			[ "$1" = tcp ] && query='\x00\x1d'$query at=3 # TCP puts the length first
			timeout 3 bash -c "exec 3<>/dev/$1/$lan/53 && printf '$query' >&3 && head -c $((at + 3)) <&3" 2>/dev/null |
				tail -c "+$at" | od -An -tx1 | tr -d ' \n' | grep -qE '^1234..[0-9a-f]0$'
		}
		count_dns() {
			nft -f - <<-EOF
				add table inet masir_test
				delete table inet masir_test
				table inet masir_test {
				 chain out {
				  type filter hook output priority 10;
				  oifname != "$dev" accept
				  ip daddr 127.0.0.0/8 accept
				  meta mark 0x353 th dport 53 counter accept
				  th dport 53 counter accept
				 }
				}
			EOF
			# Xray looks its server up once and remembers it, so count from the start.
			[ "${1:-}" = restart ] && systemctl restart masird && sleep 5
			[ "${1:-}" = connect ] && su - "$u" -c "/usr/local/bin/masir connect --yes" >/dev/null 2>&1
			resolvectl flush-caches
			timeout 12 getent hosts "leak$RANDOM.example.com" >/dev/null 2>&1
			answered=""
			for proto in udp tcp; do ask_lan "$proto" && answered="$answered $proto"; done
			set -- $(nft list table inet masir_test | awk '/dport 53 counter/ {for (i=1; i<NF; i++) if ($i=="packets") print $(i+1)}')
			own=${1:-0} other=${2:-0}
			nft delete table inet masir_test
		}
		if ! nft --version >/dev/null 2>&1; then
			note "nft is missing; the DNS leak rule cannot be checked"
		else
			count_dns restart
			[ "$own" -gt 0 ] && ok "Xray's own lookups get past the rule" || bad "Xray's own lookup did not get out"
			count_dns # without the restart, which takes the tunnel down for a moment
			[ "$other" = 0 ] && ok "no lookup leaves the tunnel" || bad "$other DNS packets left the tunnel"
			[ "$answered" = " udp tcp" ] && ok "a program that asks the network's resolver gets an answer from Masir" ||
				bad "asking the network's resolver was answered over:${answered:- nothing}, want udp tcp"
			su - "$u" -c "/usr/local/bin/masir disconnect" >/dev/null 2>&1
			count_dns
			[ "$other" -gt 0 ] && ok "lookups use the network's DNS again after disconnect" ||
				bad "lookups do not reach the network after disconnect"
			count_dns connect
			[ "$own" -gt 0 ] && ok "Xray gets out again after a reconnect in the same daemon" ||
				bad "Xray's own connections did not get out after a reconnect"
			nft delete table inet masir_dns
			sleep 5
			nft list table inet masir_dns >/dev/null 2>&1 && ok "a removed DNS rule comes back beside systemd-resolved" ||
				bad "a removed DNS rule does not come back beside systemd-resolved"
		fi
		# A restart into a new version must not let traffic out around the tunnel. Count what
		# leaves for an address that only the prober asks, past Xray's own packets, which carry
		# its mark. A plain restart, which nothing holds traffic for, proves that the count works.
		probe=1.0.0.1
		service_socket=$(ss -Hlx | awk '/masir/ && /\.sock/ {for (i=1; i<=NF; i++) if ($i ~ /masir.*\.sock$/) {print $i; exit}}')
		leaked() {
			nft -f - <<-EOF
				add table inet masir_test
				delete table inet masir_test
				table inet masir_test {
				 chain out {
				  type filter hook output priority 10;
				  oifname "$dev" ip daddr $probe meta mark != 0x353 counter accept
				 }
				}
			EOF
			# Every few milliseconds: the gap of a plain restart can be a tenth of a second.
			(while :; do
				echo x >"/dev/udp/$probe/9"
				sleep 0.005
			done) 2>/dev/null &
			local prober=$!
			(while :; do timeout 0.1 bash -c "echo x >/dev/tcp/$probe/80"; done) 2>/dev/null &
			local tcp_prober=$!
			sleep 0.5
			"$@" >/tmp/restart.log 2>&1
			local status=$?
			sleep "${settle:-5}"
			kill "$prober" "$tcp_prober" 2>/dev/null
			wait "$prober" "$tcp_prober" 2>/dev/null
			leaks=$(nft list table inet masir_test | awk '/counter packets/ {for (i=1; i<NF; i++) if ($i=="packets") print $(i+1)}')
			nft delete table inet masir_test
			return "$status"
		}
		# What the app and the CLI ask for once an update is in place: an empty gRPC message.
		new_version() {
			printf '\0\0\0\0\0' >/tmp/empty.grpc
			su - "$u" -c "curl -sS -m 15 --http2-prior-knowledge --unix-socket '$service_socket' -H 'content-type: application/grpc' -H 'te: trailers' --data-binary @/tmp/empty.grpc -o /dev/null http://masir/masir.daemon.v1.DaemonService/Restart"
		}
		# Measure the latency of a config that connects to $1; $2 is more of its outbound.
		measure() {
			local config='{"outbounds":[{"protocol":"freedom","settings":{"redirect":"'$1':443"}'$2'}]}' size
			size=$(printf '%02x' ${#config}) # below 128, so one byte of protobuf
			printf "\\0\\0\\0\\0\\x$(printf '%02x' $((${#config} + 2)))\\x0a\\x$size%s" "$config" >/tmp/measure.grpc
			su - "$u" -c "curl -sS -m 4 --http2-prior-knowledge --unix-socket '$service_socket' -H 'content-type: application/grpc' -H 'te: trailers' --data-binary @/tmp/measure.grpc -o /dev/null http://masir/masir.daemon.v1.DaemonService/TestLatency" >/dev/null 2>&1
		}
		starts() { journalctl -u masird --since "$began" -o cat --no-pager | grep -c 'starting: user='; }
		tunnel_up() { ip -br link | grep -qE '^(tun|utun)'; }
		held() { pgrep -f 'daemon hold' >/dev/null; }
		if ! nft --version >/dev/null 2>&1 || ! curl -V 2>/dev/null | grep -q HTTP2; then
			note "nft or curl with HTTP/2 is missing; restarts into a new version cannot be checked"
		else
			# A latency measurement is of the real network, also for a server whose config sets a
			# mark of its own. Nothing answers at that address; the packets are what counts.
			for sockopt in '' ',"streamSettings":{"sockopt":{"mark":255}}'; do
				nft -f - <<-EOF
					table inet masir_test {
					 chain out {
					  type filter hook postrouting priority 10;
					  ip daddr 198.51.100.77 oifname "$dev" counter
					  ip daddr 198.51.100.77 oifname "utun*" counter
					 }
					}
				EOF
				measure 198.51.100.77 "$sockopt"
				set -- $(nft list table inet masir_test | awk '/daddr 198.51.100.77/ {for (i=1; i<NF; i++) if ($i=="packets") print $(i+1)}')
				nft delete table inet masir_test
				[ "${1:-0}" -gt 0 ] && [ "${2:-0}" = 0 ] && ok "a latency measurement passes by the tunnel${sockopt:+, whatever mark its config sets}" ||
					bad "a latency measurement${sockopt:+ with a mark of its own} sent ${1:-0} packets on $dev and ${2:-0} into the tunnel"
			done
			leaked systemctl restart masird || bad "a plain restart failed: $(tail -1 /tmp/restart.log)"
			[ "$leaks" -gt 0 ] && ok "the count sees traffic leave during a plain restart ($leaks packets)" ||
				bad "no packet left during a plain restart, so the next checks prove nothing"
			before=$(starts)
			leaked new_version || bad "asking for the new version failed: $(tail -1 /tmp/restart.log)"
			[ "$leaks" = 0 ] && tunnel_up && [ "$(starts)" -gt "$before" ] && ok "no traffic leaves while a new version starts" ||
				bad "$leaks packets left while a new version started: $(tail -1 /tmp/restart.log)"
			journalctl -u masird --since -15s -o cat | grep 'traffic was held for' || bad "nothing held traffic"
			held && bad "the hold outlived the restart" || ok "the hold ends once the tunnel is back"
			cp "$unit" /tmp/unit.before
			echo '# older' >>"$unit"
			systemctl daemon-reload
			before=$(starts)
			leaked /usr/local/bin/masir daemon sync-unit --user "$uid" || bad "sync-unit failed: $(tail -1 /tmp/restart.log)"
			[ "$leaks" = 0 ] && tunnel_up && [ "$(starts)" -gt "$before" ] && ok "no traffic leaves while an update applies a new unit" ||
				bad "$leaks packets left while a new unit was applied: $(tail -1 /tmp/restart.log)"

			# New versions that don't work. The network has to come back without the tunnel.
			service_bin=/usr/local/lib/masir/masir
			broken() { # $1 is what `daemon run` does
				cp -a "$service_bin" "$service_bin.works" # with its SELinux label
				printf '#!/bin/sh\n[ "$2" = run ] && { %s; }\nexec %s.works "$@"\n' "$1" "$service_bin" >/tmp/broken
				install -m 0755 /tmp/broken "$service_bin.new" && mv "$service_bin.new" "$service_bin"
			}
			repair() {
				mv "$service_bin.works" "$service_bin"
				systemctl reset-failed masird 2>/dev/null
				systemctl restart masird
				sleep 4
				tunnel_up || bad "the tunnel is not back after the broken version"
			}
			direct() { # says in $why what is in the way
				why=""
				held && why="the hold still runs"
				tunnel_up && why="$why; a TUN is there"
				nft list table inet masir_dns >/dev/null 2>&1 && why="$why; the DNS rule is there"
				[ -n "$why" ] && return 1
				# Whether an answer comes is up to the host's internet connection.
				settle=1 leaked true
				[ "$leaks" -gt 0 ] && return 0
				why="nothing leaves on $dev; $(ip route get "$probe" | head -1)"
				return 1
			}
			broken 'exec sleep 300'
			settle=20 leaked new_version || bad "asking for the version that hangs failed: $(tail -1 /tmp/restart.log)"
			[ "$leaks" = 0 ] && held && ok "traffic waits for a new version that hangs" ||
				bad "with a version that hangs, $leaks packets left before the limit"
			sleep 14
			direct && ok "the network works again when that version never starts" ||
				bad "no network after a version that hangs: $why"
			repair
			broken 'exit 1'
			new_version
			sleep 8
			direct && ok "the network works again after a version that crashes" ||
				bad "no network after a version that crashes: $why"
			repair
		fi
		# Many systems have no systemd-resolved. Then the firewall rule does its work, and
		# without nft either the tunnel must not start. It must not start either while
		# /etc/resolv.conf still names the stopped service.
		su - "$u" -c "/usr/local/bin/masir disconnect" >/dev/null 2>&1
		systemctl mask --runtime --now systemd-resolved >/dev/null 2>&1
		mkdir -p /run/masir-guest-test
		echo 'nameserver 127.0.0.53' >/run/masir-guest-test/resolv.conf
		mount --bind /run/masir-guest-test/resolv.conf "$(readlink -f /etc/resolv.conf)"
		systemctl restart masird && sleep 3
		su - "$u" -c "timeout 60 /usr/local/bin/masir connect --yes" >/tmp/connect.log 2>&1
		! ip -br link | grep -qE '^(tun|utun)' && grep -q 'start systemd-resolved' /tmp/connect.log &&
			ok "masir refuses while DNS points at a stopped systemd-resolved" ||
			bad "with DNS at a stopped systemd-resolved: $(tail -2 /tmp/connect.log | tr '\n' ' ')"
		echo "nameserver $lan" >/run/masir-guest-test/resolv.conf
		su - "$u" -c "timeout 60 /usr/local/bin/masir connect --yes" >/tmp/connect.log 2>&1
		if nft --version >/dev/null 2>&1; then
			answered=""
			for proto in udp tcp; do ask_lan "$proto" && answered="$answered $proto"; done
			ip -br link | grep -qE '^(tun|utun)' && [ "$answered" = " udp tcp" ] &&
				ok "without systemd-resolved, lookups still go to Masir" ||
				bad "without systemd-resolved, lookups were answered over:${answered:- nothing}: $(tail -2 /tmp/connect.log | tr '\n' ' ')"
			nft delete table inet masir_dns
			sleep 5
			nft list table inet masir_dns >/dev/null 2>&1 && ok "a removed DNS rule comes back" ||
				bad "a removed DNS rule does not come back"
		else
			! ip -br link | grep -qE '^(tun|utun)' && grep -q nftables /tmp/connect.log &&
				ok "without systemd-resolved and nft, masir refuses and says why" ||
				bad "without systemd-resolved and nft: $(tail -2 /tmp/connect.log | tr '\n' ' ')"
		fi
		su - "$u" -c "/usr/local/bin/masir disconnect" >/dev/null 2>&1
		umount "$(readlink -f /etc/resolv.conf)"
		rm -rf /run/masir-guest-test
		systemctl unmask --runtime systemd-resolved >/dev/null 2>&1
		systemctl start systemd-resolved
		check_inbound
	fi
else
	note "no subscription server (python3 missing on the host); TUN not tested"
fi

if command -v getenforce >/dev/null 2>&1; then
	if [ "$(getenforce)" != Enforcing ]; then
		setenforce 1 >/dev/null 2>&1
	fi
	if [ "$(getenforce)" = Enforcing ]; then
		domain=$(ps -eZ 2>/dev/null | awk '$5=="masir" {print $1; exit}')
		case "$domain" in
		*unconfined_service_t*) ok "the daemon runs in unconfined_service_t" ;;
		*) bad "the daemon runs in ${domain:-an unknown domain}, want unconfined_service_t" ;;
		esac
		avc=$(journalctl _TRANSPORT=audit --since "$began" --no-pager 2>/dev/null | grep -c 'denied')
		[ "$avc" = 0 ] && ok "SELinux logged no denial" || bad "SELinux logged $avc denials"
		if command -v semanage >/dev/null 2>&1; then
			semanage fcontext -l 2>/dev/null | grep -q "/usr/local/lib/masir" &&
				ok "an fcontext rule keeps the label across a relabel" ||
				bad "no fcontext rule for /usr/local/lib/masir"
		else
			note "semanage is missing; the fcontext rule cannot be checked"
		fi
	else
		note "SELinux is present but not enforcing"
	fi
else
	note "no SELinux on this distro"
fi

if [ "${GEO:-0}" = 1 ]; then
	if su - "$u" -c "/usr/local/bin/masir update geo --force" >/tmp/geo.log 2>&1; then
		ok "update geo finished with the service running"
	else
		bad "update geo failed: $(tail -2 /tmp/geo.log | tr '\n' ' ')"
	fi
	[ "$(systemctl is-active masird 2>/dev/null)" = active ] &&
		ok "the service is still active after the update" ||
		bad "the service stopped during the update"
else
	note "geo update not requested (--geo)"
fi

finish

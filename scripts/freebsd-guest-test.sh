#!/bin/sh
# Runs inside a FreeBSD guest as root (docs/freebsd.md says how). Installs the binary as the
# service and checks what masir promises there: the tunnel takes what this machine opens,
# leaves alone the connections that others open to it, and cleans up after itself.
#
#   sh freebsd-guest-test.sh            # for the regular user
#   AS=root sh freebsd-guest-test.sh    # for a machine whose person is root
#
# It needs /tmp/masir, /tmp/geoip.dat and /tmp/geosite.dat, and no internet: two jails play
# the router and a client on another network. The machine's default route goes to that router
# until the script ends. Every check prints PASS or FAIL; the exit status says if any failed.
set -u

# Never on somebody's own machine.
[ "$(uname -s)" = FreeBSD ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
	exit 2
}

# All of it has a limit, too. In the foreground: otherwise FreeBSD's timeout would end the
# service with this script, as something it started.
[ -n "${LIMITED:-}" ] || LIMITED=1 exec timeout --foreground -k 60 900 /bin/sh "$0"

here=10.55.0.1 here6=2001:db8:55::1
client=10.66.0.2 client6=2001:db8:66::2
work=$(mktemp -d /tmp/masir-guest.XXXXXX)
failed=0
ok() { printf '   PASS  %s\n' "$*"; }
bad() {
	printf '   FAIL  %s\n' "$*"
	failed=$((failed + 1))
}

for f in masir geoip.dat geosite.dat; do
	[ -f "/tmp/$f" ] || { echo "FAIL: /tmp/$f is missing" && exit 2; }
done
[ ! -f /usr/local/etc/rc.d/masird ] || { echo "FAIL: a masir service is installed already" && exit 2; }
if pfctl -si 2>/dev/null | grep -q '^Status: Enabled'; then
	echo "FAIL: pf is on; the checks load rules of their own" && exit 2
fi
u=$(awk -F: '$3>=500 && $3<65534 && $6 ~ /^(\/usr)?\/home\// {print $1; exit}' /etc/passwd)
[ -n "$u" ] || { echo "FAIL: no regular user" && exit 2; }
uid=$(id -u "$u")
home=$(awk -F: -v u="$u" '$1 == u {print $6}' /etc/passwd)
if [ "${AS:-}" = root ]; then
	# A root login: no trace of sudo or doas.
	u=root uid=0 home=/root
	masir() { env -i HOME=/root PATH="$PATH" NO_COLOR=1 sh -c "$work/bin/masir $*" </dev/null 2>&1; }
else
	masir() { su -l "$u" -c "NO_COLOR=1 $work/bin/masir $*" </dev/null 2>&1; }
fi
[ ! -e "$home/.config/masir" ] || { echo "FAIL: $home/.config/masir is there already" && exit 2; }
in_client() { jexec masir_client "$@"; }

# The guest's own way out. Lima's ssh doesn't need it: that is on the guest's network.
nic=$(route -n get -inet default 2>/dev/null | awk '/interface:/ {print $2}')
gateway=$(route -n get -inet default 2>/dev/null | awk '/gateway:/ {print $2}')
gateway6=$(route -n get -inet6 default 2>/dev/null | awk '/gateway:/ {print $2}')

cleanup() {
	masir disconnect >/dev/null
	"$work/bin/masir" daemon disable --user "$uid" >/dev/null 2>&1
	rm -rf "$home/.config/masir" # its server would be a second one of that name next time
	pfctl -qd 2>/dev/null
	pfctl -qF all 2>/dev/null
	pkill -F "$work/inetd.pid" 2>/dev/null
	pkill -F "$work/sshd.pid" 2>/dev/null
	[ ! -f "$home/.ssh/authorized_keys" ] || sed -i '' '/masir-guest-test$/d' "$home/.ssh/authorized_keys"
	pkill -f '^inetd: echo' # a child with an open connection keeps the port
	jail -r masir_client masir_router 2>/dev/null
	sleep 1
	ifconfig "$lan" destroy 2>/dev/null
	ifconfig "$wan" destroy 2>/dev/null
	route -qn delete -inet default 2>/dev/null
	route -qn delete -inet6 default 2>/dev/null
	[ -z "$gateway" ] || route -qn add -inet default "$gateway"
	[ -z "$gateway6" ] || route -qn add -inet6 default "$gateway6"
	rm -rf "$work"
}
lan='' wan=''
trap cleanup EXIT
trap 'exit 1' INT TERM

mkdir "$work/bin"
install -m 0755 /tmp/masir "$work/bin/masir"
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat "$work/bin/"
chmod 755 "$work" "$work/bin"
echo "   host: $(freebsd-version) $(uname -m) · user: $u (uid $uid)"

# this machine -- lan -- router -- wan -- client
kldload -nq if_epair pf
lan=$(ifconfig epair create)
wan=$(ifconfig epair create)
for j in router client; do
	jail -c name="masir_$j" vnet persist path=/ allow.raw_sockets || exit 2
	jexec "masir_$j" ifconfig lo0 127.0.0.1/8 up
done
ifconfig "${lan%a}b" vnet masir_router
ifconfig "$wan" vnet masir_router
ifconfig "${wan%a}b" vnet masir_client
ifconfig "$lan" inet $here/24 up
ifconfig "$lan" inet6 $here6/64 no_dad
jexec masir_router sh -c "sysctl -q net.inet.ip.forwarding=1 net.inet6.ip6.forwarding=1
	ifconfig ${lan%a}b inet 10.55.0.2/24 up; ifconfig ${lan%a}b inet6 2001:db8:55::2/64 no_dad
	ifconfig ${lan%a}b inet6 fe80::2/64 no_dad
	ifconfig $wan inet 10.66.0.1/24 up; ifconfig $wan inet6 2001:db8:66::1/64 no_dad" >/dev/null
in_client sh -c "ifconfig ${wan%a}b inet $client/24 up; ifconfig ${wan%a}b inet6 $client6/64 no_dad
	route -qn add -inet default 10.66.0.1; route -qn add -inet6 default 2001:db8:66::1"
route -qn delete -inet default 2>/dev/null
route -qn delete -inet6 default 2>/dev/null
route -qn add -inet default 10.55.0.2
route -qn add -inet6 default "fe80::2%$lan" # as a router's advertisement would

# Services of this machine that answer with what they get.
printf '%s\n' 'echo stream tcp nowait root internal' 'echo dgram udp wait root internal' >"$work/inetd.conf"
inetd -a $here -p "$work/inetd.pid" "$work/inetd.conf"
sleep 1
[ "$(sockstat -4lq | grep -c "$here:7 ")" = 2 ] || { echo "FAIL: the echo service doesn't listen" && exit 2; }

"$work/bin/masir" daemon enable --user "$uid" >"$work/enable.log" 2>&1 || {
	bad "masir daemon enable: $(tail -1 "$work/enable.log")"
	exit 1
}

# hold NAME nc-flags: a connection from the client that sends a line every 0.2 s
hold() {
	: >"$work/$1.stop"
	in_client sh -c "(while [ -e $work/$1.stop ]; do echo x; sleep 0.2; done) | nc $2 -w 3 $here 7" >"$work/$1.out" 2>/dev/null &
}
lines() { wc -l <"$work/$1.out"; }
# goes_on NAME WHEN: lines still come back
goes_on() {
	before=$(lines "$1")
	sleep 1.5
	[ "$(lines "$1")" -gt $((before + 3)) ] && ok "the $1 connection from before goes on: $2" ||
		bad "the $1 connection from before stopped: $2"
}
answers() { # answers nc-flags
	[ "$( (echo hello; sleep 1) | in_client nc $1 -w 2 $here 7 2>/dev/null | head -1)" = hello ]
}
inbound() {
	goes_on tcp "$1"
	goes_on udp "$1"
	answers "-N" && ok "a new TCP connection works: $1" || bad "no new TCP connection: $1"
	answers "-u" && ok "a UDP service answers: $1" || bad "a UDP service doesn't answer: $1"
	in_client ping -qc1 -t2 $here >/dev/null && ok "ping works: $1" || bad "ping doesn't work: $1"
	in_client ping -6 -qc1 -t2 $here6 >/dev/null && ok "IPv6 ping works: $1" || bad "IPv6 ping doesn't work: $1"
}
through() { route -n get 1.1.1.1 | awk '/interface:/ {print $2}'; }
connect() {
	masir connect --yes --no-check >"$work/connect.log" # Lima's own login is a remote session too
	[ "$(through)" = masir0 ] && ok "connected" || bad "no tunnel: $(head -3 "$work/connect.log" | tr '\n' ' ')"
}
clean() { # clean WHEN
	left="$(ifconfig -l | grep -o 'masir[0-9]*') $(netstat -rn | grep masir) $(setfib 1 netstat -rn 2>/dev/null | grep -E ' (US|UGS) ') $(resolvconf -i 2>/dev/null | grep -o 'masir[^ ]*')"
	[ -z "$(echo "$left" | tr -d ' \n')" ] && ok "nothing is left: $1" || bad "left behind: $1: $left"
}

round() {
	hold tcp ""
	hold udp -u
	sleep 1
	connect
	inbound "connected, $1"
	[ -z "$2" ] || {
		eval "$2"
		inbound "after $3, $1"
	}
	masir disconnect >/dev/null
	goes_on tcp "disconnected, $1"
	clean "disconnected, $1"
	rm -f "$work/tcp.stop" "$work/udp.stop"
}
crash() {
	pkill -9 -f 'masir/masir daemon run'
	sleep 4
}
round "no firewall" crash "a crash"
masir connect --yes --no-check >/dev/null
masir doctor 2>&1 | grep -q 'Inbound connections.*outside the tunnel' && ok "doctor sees it" || bad "doctor doesn't see it"
masir disconnect >/dev/null

# Killed with its supervisor, so nobody starts it again. The kernel takes the interface and its
# routes away; the system's resolver still names the tunnel until masir disconnect.
masir connect --yes --no-check >/dev/null
pkill -9 -F /var/run/masird.pid
pkill -9 -f 'masir/masir daemon run'
sleep 1
grep -q '^nameserver 10.10.20.1' /etc/resolv.conf && ok "a killed daemon leaves the system's resolver" || bad "nothing was left, so this proves nothing: $(tr '\n' ' ' </etc/resolv.conf)"
masir status --no-check >"$work/status"
grep -q "names don't resolve" "$work/status" && ok "status says so" || bad "status: $(tail -4 "$work/status" | tr '\n' ' ')"
masir status --json | grep -q '"leftover":{"dns":true' && ok "status --json says so" || bad "status --json: $(masir status --json | head -c 300)"
masir doctor | sed 's/│//g' | tr -s ' \n' ' ' >"$work/doctor" # it wraps its lines
grep -q "names don't resolve" "$work/doctor" && grep -q 'masir disconnect' "$work/doctor" && ok "doctor says so, and how to repair it" || bad "doctor: $(tail -6 "$work/doctor" | tr '\n' ' ')"
masir disconnect >"$work/off"
grep -q "Name lookups use the network's own DNS again" "$work/off" && ! grep -q '^nameserver 10.10.20.1' /etc/resolv.conf && ok "disconnect repairs it" || bad "disconnect: $(tr '\n' ' ' <"$work/off")"
clean "after that"
[ "$u" != root ] || ! cat "$work/status" "$work/doctor" "$work/off" | grep -iE 'sudo|doas|password' || bad "root reads about sudo, doas or a password"
service masird onestart >/dev/null 2>&1
sleep 2

cat >"$work/pf.conf" <<EOF
set skip on lo0
block in all
pass out all keep state
pass in proto tcp to port { 7 22 } keep state
pass in proto udp to port 7 keep state
pass in inet proto icmp all
pass in inet6 proto icmp6 all
EOF
pfctl -qf "$work/pf.conf" && pfctl -qe
round "pf" "pfctl -qf $work/pf.conf" "a reload of its rules"

pfctl -qd
pfctl -qF all

# A latency test looks its server's name up and connects outside the tunnel. Nobody answers
# here; the questions are enough. The first one, through the system's resolver, shows that
# the capture on the tunnel's interface works.
masir connect --yes --no-check >/dev/null
masir sub add "'vless://b831381d-6324-4d53-ad4f-8cda48b30811@probe.masir-test.invalid:443?type=tcp#probe'" >/dev/null
tcpdump -lni masir0 udp port 53 >"$work/tunnel.cap" 2>/dev/null &
tcpdump -lni "$lan" udp port 53 >"$work/lan.cap" 2>/dev/null &
sleep 1
host -W 1 control.masir-test.invalid >/dev/null 2>&1
masir sub test >/dev/null
sleep 1
pkill -P $$ tcpdump
sleep 0.5
grep -q control.masir-test "$work/tunnel.cap" && ok "a program's lookup goes into the tunnel" || bad "a program's lookup wasn't seen in the tunnel"
grep -q probe.masir-test "$work/tunnel.cap" && bad "a latency test's lookup went into the tunnel" || ok "a latency test's lookup stays out of the tunnel"
grep -q probe.masir-test "$work/lan.cap" && ok "it goes out directly" || bad "a latency test's lookup wasn't seen on the network"
masir disconnect >/dev/null

# The tunnel's trial, over SSH from the client on the other network.
ssh-keygen -q -t ed25519 -N '' -C masir-guest-test -f "$work/key"
mkdir -p "$home/.ssh" && cat "$work/key.pub" >>"$home/.ssh/authorized_keys"
chown -R "$u" "$home/.ssh" && chmod 700 "$home/.ssh" && chmod 600 "$home/.ssh/authorized_keys"
# One of its own: root may log in, and it asks no resolver who the client is.
/usr/sbin/sshd -p 2222 -o PermitRootLogin=prohibit-password -o UseDNS=no -o PidFile="$work/sshd.pid"
login() { # login [ssh options] command
	jexec masir_client timeout 60 ssh -p 2222 -i "$work/key" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
		-o LogLevel=ERROR -o ServerAliveInterval=2 -o ServerAliveCountMax=3 "$@"
}
# typed answer command: the same on a terminal, where answer is "code" or "nothing".
typed() {
	: >"$work/screen"
	rm -f "$work/typed"
	(
		i=0
		while [ ! -e "$work/typed" ] && [ $i -lt 300 ]; do
			i=$((i + 1))
			code=$(sed -E 's/.\[[0-9;?]*[A-Za-z]//g' "$work/screen" | grep -oE 'Type [0-9]{3} to keep' | head -1 | tr -cd 0-9)
			[ "$1" != code ] || [ -z "$code" ] || { sleep 1; printf '%s' "$code"; sleep 1; printf '\r'; break; }
			sleep 0.2
		done
		while [ ! -e "$work/typed" ] && [ $i -lt 600 ]; do i=$((i + 1)); sleep 0.2; done
	) | {
		timeout --foreground -k 5 90 script -q -t 0 "$work/screen" jexec masir_client ssh -tt -p 2222 -i "$work/key" -o BatchMode=yes -o StrictHostKeyChecking=no \
			-o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$u@$here" "stty rows 40 columns 160; $2; echo exit=\$?" >/dev/null 2>&1
		touch "$work/typed"
	}
}
ended() { grep -oE 'exit=[0-9]+' "$work/screen" | tail -1; }
said() { sed -E 's/.\[[0-9;?]*[A-Za-z]//g' "$work/screen" | tr -s '\r\n ' ' ' | tail -c 300; }
saved_on() { grep -Eq '"power": *true' "$home/.config/masir/settings.json" && grep -Eq '"tun": *true' "$home/.config/masir/settings.json"; }
kept() { [ "$(through)" = masir0 ] && saved_on; }
gone() { # within $1 seconds
	i=0
	while [ "$(through)" = masir0 ] && [ $i -lt $(($1 * 5)) ]; do i=$((i + 1)); sleep 0.2; done
	[ "$(through)" != masir0 ] && ! saved_on
}
off() { masir disconnect >/dev/null; masir settings set tun false >/dev/null; }
m=$work/bin/masir
off
login "$u@$here" true && ok "$u logs in from another network" || bad "no login over SSH"
login "$u@$here" "$m connect --no-check" >"$work/screen" 2>&1 && kept && grep -q Confirmed "$work/screen" && login "$u@$here" true &&
	ok "the trial: without a terminal the tunnel is kept, as the session stays outside it" || bad "trial without a terminal: $(said)"
off
typed nothing "$m connect --no-check --confirm-within 6"
[ "$(ended)" = exit=31 ] && gone 5 && ok "the trial: nobody types the code, so the tunnel goes" || bad "trial, no answer: $(ended): $(said)"
off
typed code "$m connect --no-check"
[ "$(ended)" = exit=0 ] && kept && ok "the trial: the code keeps the tunnel" || bad "trial, code: $(ended): $(said)"
for command in start restart enable; do
	masir connect --no-check --yes >/dev/null
	masir daemon stop >/dev/null
	typed nothing "$m daemon $command --confirm-within 6"
	[ "$(ended)" = exit=31 ] && gone 5 && ok "daemon $command: nobody confirms the saved tunnel, so it goes" || bad "daemon $command, no answer: $(ended): $(said)"
	masir connect --no-check --yes >/dev/null
	masir daemon stop >/dev/null
	typed code "$m daemon $command"
	[ "$(ended)" = exit=0 ] && kept && ok "daemon $command: the code keeps it" || bad "daemon $command, code: $(ended): $(said)"
done
off
# su clears sshd's variables, so only the processes above tell.
if [ "$u" = root ]; then
	typed nothing "su -l root -c '$m connect --no-check --confirm-within 6'"
	[ "$(ended)" = exit=31 ] && gone 5 && ok "a shell from su is a remote session as well" || bad "su: $(ended): $(said)"
	off
fi
# pf states that are bound to an interface keep the replies in, so this tunnel does cut the session off.
cat >"$work/bound.conf" <<EOF
set state-policy if-bound
set skip on { lo0 $nic }
block all
pass in quick on $lan proto tcp to port { 7 22 2222 } keep state
pass out quick on $lan keep state
EOF
pfctl -qf "$work/bound.conf" && pfctl -qe
login "$u@$here" true || bad "setup: no login with bound states"
login "$u@$here" "$m connect --no-check" >"$work/screen" 2>&1 && bad "a tunnel that cuts the session off was kept"
gone 60 && login "$u@$here" true && ok "the trial: a tunnel that cuts the session off goes away by itself" || bad "cut off: $(said)"
pfctl -qd
pfctl -qF all

[ "$failed" = 0 ] && echo "   all passed" || echo "   $failed failed"
[ "$failed" = 0 ]

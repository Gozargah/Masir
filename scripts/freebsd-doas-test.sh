#!/bin/sh
# Runs inside a FreeBSD guest as root (docs/freebsd.md says how): masir for an account that has
# doas and can't run sudo, with the rc.d service and the tunnel. Then what masir says when sudo
# has to ask an account that has never used it, and there is no terminal.
#
#   sh freebsd-doas-test.sh
#
# Lima needs sudo for its own account, so sudo stays and only that account's group may run it
# while this runs. It needs /tmp/masir and the two geo files, and the internet for doas.
set -u

# Never on somebody's own machine.
[ "$(uname -s)" = FreeBSD ] && [ "$(id -u)" = 0 ] && [ -x /tmp/masir ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest that has /tmp/masir"
	exit 2
}

# All of it has a limit, too. In the foreground: otherwise FreeBSD's timeout would end the
# service with this script, as something it started.
[ -n "${LIMITED:-}" ] || LIMITED=1 exec timeout --foreground -k 60 900 /bin/sh "$0"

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
command -v doas >/dev/null || env ASSUME_ALWAYS_YES=yes pkg install -y doas >/tmp/doas-install.log 2>&1
command -v doas >/dev/null || {
	echo "   SKIP  doas can't be installed: $(tail -1 /tmp/doas-install.log)"
	exit 0
}
[ ! -f /usr/local/etc/rc.d/masird ] || { echo "FAIL: a masir service is installed already" && exit 2; }

u=masirdoas
new=masirsudo # its account for sudo
password=doas-pass
conf=/usr/local/etc/doas.conf
m=/usr/local/bin/masir
work=$(mktemp -d /tmp/masir-doas.XXXXXX)
chmod 755 "$work"
out=$work/out
sudo_bin=$(readlink -f "$(command -v sudo)")
sudo_was=$(stat -f '%u:%g %Mp%Lp' "$sudo_bin")
doas_bin=$(command -v doas)
[ ! -f $conf ] || cp -p $conf "$work/doas.conf"
pw useradd -n $u -m -s /bin/sh
echo $password | pw usermod -n $u -h 0
uid=$(id -u $u)
home=$(awk -F: -v u=$u '$1 == u {print $6}' /etc/passwd)
cleanup() {
	"$m" daemon disable --user "$uid" >/dev/null 2>&1
	pkill -U 0 -f 'masir daemon run --user'
	chown "${sudo_was% *}" "$sudo_bin" && chmod "${sudo_was#* }" "$sudo_bin"
	chmod 4755 "$doas_bin"
	if [ -f "$work/doas.conf" ]; then cp -p "$work/doas.conf" $conf; else rm -f $conf; fi
	rm -f /usr/local/etc/sudoers.d/zz-masir-doas
	rm -f "$m" /usr/local/bin/geoip.dat /usr/local/bin/geosite.dat
	pw userdel -n masirdoas -r
	pw userdel -n $new -r 2>/dev/null
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
install -m 0755 /tmp/masir "$m"
install -m 0644 /tmp/geoip.dat /tmp/geosite.dat /usr/local/bin/
lima=$(awk -F: -v u=$u '$3>=500 && $3<65534 && $6 ~ /^(\/usr)?\/home\// && $1 != u {print $4; exit}' /etc/passwd)
chgrp "$lima" "$sudo_bin" && chmod 4750 "$sudo_bin"
su -l $u -c 'sudo -n true' >/dev/null 2>&1 && bad "$u can still run sudo" || ok "the account has no sudo that it can run"
echo "   host: $(freebsd-version) · user: $u (uid $uid)"

# typed runs a command as the account on a terminal and types $typing at each password prompt;
# quiet runs it without one. Both leave what was said in $out and the exit status in $code.
typing=$password
typed() {
	: >"$out"
	rm -f "$work/done"
	(
		n=0 i=0
		while [ ! -e "$work/done" ] && [ $i -lt 400 ]; do
			i=$((i + 1))
			[ "$(prompts)" -le "$n" ] || { n=$((n + 1)); sleep 0.3; echo "$typing"; }
			sleep 0.2
		done
	) | {
		timeout --foreground -k 5 90 script -q -t 0 "$out" su -l $u -c "stty rows 40 columns 160; $1; echo exit=\$?" >/dev/null 2>&1
		touch "$work/done"
	}
	code=$(grep -oE 'exit=[0-9]+' "$out" | tail -1 | cut -d= -f2)
}
prompts() { grep -ciE '^[^a-z]*(doas \([^)]*\) )?password:' "$out"; }
quiet() {
	began=$(date +%s)
	daemon -f sh -c "su -l $u -c '$1' >$out 2>&1 </dev/null; echo \$? >$work/code"
	rm -f "$work/code.seen"
	i=0
	while [ ! -s "$work/code" ] && [ $i -lt 300 ]; do i=$((i + 1)); sleep 0.2; done
	code=$(cat "$work/code")
	rm -f "$work/code"
	took=$(($(date +%s) - began))
}
flat() { sed -E 's/.\[[0-9;?]*[A-Za-z]//g; s/│/ /g' "$out" | tr -s '\r\n ' ' '; }
said() { flat | tail -c 350; }
says() { flat | grep -qE -- "$1"; }
want() { # what exit prompts words
	if [ "$code" = "$2" ] && [ "$(prompts)" = "$3" ] && says "$4"; then ok "$rule: $1"; else
		bad "$rule: $1: exit $code (want $2), $(prompts) prompts (want $3): $(said)"
	fi
}
within() {
	end=$(($(date +%s) + $1))
	shift
	until "$@"; do
		[ "$(date +%s)" -lt "$end" ] || return 1
		sleep 0.2
	done
}
answers() { su -l $u -c 'masir status --no-check' 2>/dev/null </dev/null | grep -q 'privileged, service'; }
tun_up() { ifconfig masir0 >/dev/null 2>&1; }
tun_gone() { ! tun_up; }
none_root() { ! pgrep -U 0 -f 'masir daemon run --user' >/dev/null; }
none_left() { ! pgrep -f 'masir daemon run --user' >/dev/null; }

# What a killed daemon leaves is removed as root too, so by the same way. words, if any, are
# what masir says about the tool it uses.
leftovers() { # words
	typed 'masir connect --no-check --yes'
	within 5 tun_up || bad "$rule: no tunnel to kill: $(said)"
	pkill -9 -f 'masir daemon run'
	sleep 1
	if [ "$asks" = 1 ]; then
		quiet 'masir disconnect'
		[ "$code" = 1 ] && says "names don't resolve" && says 'only in a terminal' && says 'as root: *masir daemon cleanup' && ! says 'asks for your password' &&
			ok "$rule: a killed daemon's leftovers, without a terminal: masir says what to do" || bad "$rule: leftovers without a terminal: exit $code: $(said)"
	fi
	typed 'masir disconnect'
	[ "$code" = 0 ] && [ "$(prompts)" = "$asks" ] && says "Name lookups use the network's own DNS again" && { [ -z "${1:-}" ] || says "$1"; } && ! grep -q '^nameserver 10.10.20.1' /etc/resolv.conf &&
		ok "$rule: masir disconnect removes them" || bad "$rule: leftovers: exit $code, $(prompts) prompts: $(said)"
	typed 'masir daemon stop'
	within 10 none_left || bad "$rule: a daemon stays"
}
for rule in nopass password; do
	asks=1
	permit="permit $u"
	[ $rule = password ] || asks=0 permit="permit nopass $u"
	echo "$permit" >$conf
	chmod 600 $conf
	typed 'masir daemon enable --help'
	want "the help names doas" 0 0 'asks for doas'
	if [ $asks = 1 ]; then
		typing=wrong
		typed 'masir daemon enable'
		typing=$password
		want "a wrong password" 1 1 "doas didn't accept the password"
		quiet 'masir daemon enable'
		[ "$code" = 1 ] && [ "$took" -lt 10 ] && says 'only in a terminal' && says "masir daemon enable --user $uid" && [ ! -e /usr/local/etc/rc.d/masird ] &&
			ok "$rule: without a terminal it says what to do, at once" || bad "$rule: no terminal: exit $code after ${took}s: $(said)"
	else
		quiet 'masir daemon enable'
		[ "$code" = 0 ] && within 10 answers && ok "$rule: masir daemon enable without a terminal" || bad "$rule: enable without a terminal: exit $code: $(said)"
		typed 'masir daemon disable'
		want "and disable" 0 0 'service is removed'
	fi
	typed 'masir daemon enable'
	want "masir daemon enable" 0 $asks 'installed as a system service'
	within 10 answers && grep -q -- "--user $uid" /usr/local/etc/rc.d/masird && ok "$rule: status: the service serves uid $uid" || bad "$rule: no answer from the service"
	typed 'masir connect --no-check --yes'
	[ "$code" = 0 ] && [ "$(prompts)" = 0 ] && within 5 tun_up && ok "$rule: masir connect brings the tunnel up and asks nothing" || bad "$rule: connect: exit $code: $(said)"
	typed 'masir daemon restart'
	want "masir daemon restart" 0 $asks 'Service restarted'
	within 15 tun_up && answers && ok "$rule: and the tunnel is back" || bad "$rule: no tunnel after a restart"
	quiet 'masir daemon restart'
	if [ $asks = 0 ]; then
		[ "$code" = 0 ] && within 15 answers && ok "$rule: a restart without a terminal" || bad "$rule: restart without a terminal: exit $code: $(said)"
	else
		[ "$code" = 1 ] && says 'only in a terminal' && answers && ok "$rule: a restart without a terminal is refused, and the service runs on" || bad "$rule: restart without a terminal: exit $code: $(said)"
	fi
	typed 'masir disconnect'
	[ "$code" = 0 ] && within 10 tun_gone && ok "$rule: masir disconnect" || bad "$rule: disconnect: $(said)"
	typed 'doas masir status'
	want "doas masir status is refused" 1 $asks 'without doas: masir status'
	typed 'masir daemon stop'
	typed 'masir daemon start --yes'
	want "masir daemon start" 0 $asks 'service is running'
	typed 'masir daemon disable'
	want "masir daemon disable" 0 $asks 'service is removed'
	[ ! -e /usr/local/etc/rc.d/masird ] && [ ! -e /usr/local/lib/masir ] && within 5 none_left && ok "$rule: and nothing is left" || bad "$rule: left behind: $(pgrep -fl 'masir daemon')"
	# Without the service, a root daemon for the session.
	typed 'masir connect --no-check --yes'
	[ "$code" = 0 ] && [ "$(prompts)" = $asks ] && within 5 tun_up && ok "$rule: connect without a service starts a root daemon" || bad "$rule: session: exit $code, $(prompts) prompts: $(said) $(grep -v deprecated "$home/.config/masir/masird.log" | tail -5)"
	typed 'masir daemon stop'
	within 10 none_left && within 5 tun_gone && ok "$rule: and masir daemon stop ends it" || bad "$rule: the session's daemon stays: $(said)"
	leftovers
	rm -rf "$home/.config/masir"
done

rule=none
echo "permit nopass root" >$conf
typed 'masir daemon enable'
want "an account without a rule" 1 0 "doas doesn't allow this account.*masir daemon enable --user $uid"

# Both tools, and sudo itself decides: FreeBSD's is the port's classic one.
chown "${sudo_was% *}" "$sudo_bin" && chmod "${sudo_was#* }" "$sudo_bin"
echo "   -- $(sudo --version | head -1)"
sudoers() { # line, or nothing for an account that sudo doesn't know
	rm -f /usr/local/etc/sudoers.d/zz-masir-doas
	[ -z "${1:-}" ] || { umask 337; echo "$1" >/usr/local/etc/sudoers.d/zz-masir-doas; umask 022; }
	rm -rf /var/run/sudo/ts/* /var/db/sudo/ts/*
}
switched="sudo doesn't allow this account, so masir uses doas"
for asks in 0 1; do
	[ $asks = 1 ] && permit="permit $u" || permit="permit nopass $u"
	echo "$permit" >$conf
	rule="not in sudoers, doas asks $asks times"
	sudoers ''
	for step in enable restart disable; do
		typed "masir daemon $step"
		want "masir daemon $step" 0 $asks "$switched"
	done
	leftovers "$switched"
done
echo "permit nopass root" >$conf
rule="both refuse"
typed 'masir daemon enable'
want "both are named, with root's command" 1 0 "Neither sudo nor doas allows this account.*masir daemon enable --user $uid"
echo "permit nopass $u" >$conf
rule="both allow"
sudoers "$u ALL=(ALL) PASSWD: ALL"
typed 'masir daemon enable'
[ "$code" = 0 ] && [ "$(prompts)" = 1 ] && ! says 'uses doas' && ok "$rule: sudo wins" || bad "$rule: enable: exit $code, $(prompts) prompts: $(said)"
rm -rf /var/run/sudo/ts/* /var/db/sudo/ts/*
for step in restart disable; do
	quiet "masir daemon $step"
	[ "$code" = 1 ] && says 'sudo can ask for your password only in a terminal' && says "as root: *masir daemon $step" && ! says 'sudo: |asks for your password' && [ -e /usr/local/etc/rc.d/masird ] &&
		ok "$rule: without a terminal, masir daemon $step says what to do" || bad "$rule: no terminal, $step: exit $code: $(said)"
done
typed 'masir daemon disable'
quiet 'masir connect --no-check --yes'
[ "$code" = 1 ] && says 'sudo can ask for your password only in a terminal' && ! says 'asks for your password|sudo: ' && none_root && ok "$rule: nor does connect promise a prompt" || bad "$rule: connect without a terminal: exit $code: $(said)"
typed 'masir daemon stop'

# sudo's lecture comes before what it says about the terminal, until an account has given its
# password once. masir passes neither on.
pw useradd -n $new -m -s /bin/sh
echo $password | pw usermod -n $new -h 0
u=$new
uid=$(id -u $u)
home=$(awk -F: -v u=$u '$1 == u {print $6}' /etc/passwd)
sudoers "$u ALL=(ALL) ALL"
lectured() {
	quiet 'sudo true'
	[ "$code" = 1 ] && says 'great power.*sudo: a (terminal|password) is required'
}
explained() { # command, and the one for root
	quiet "$1"
	[ "$code" = 1 ] && [ "$took" -lt 15 ] && says 'sudo can ask for your password only in a terminal' && says "as root: *$2" && ! says 'great power|will not be visible|sudo: |asks for your password|doas' &&
		ok "$rule: $1 says what to do" || bad "$rule: $1: exit $code after ${took}s: $(said)"
}
for rule in "a new account, sudo alone" "a new account, doas is there"; do
	[ "$rule" != "a new account, sudo alone" ] || chmod 0700 "$doas_bin"
	lectured && ok "$rule: sudo lectures it without a terminal" || bad "$rule: no lecture, so this proves nothing: $(said)"
	explained 'masir daemon enable' "masir daemon enable --user $uid"
	[ ! -e /usr/local/etc/rc.d/masird ] && ok "$rule: and nothing is installed" || bad "$rule: installed"
	explained 'masir connect --no-check --yes' "masir daemon enable --user $uid"
	none_root && ok "$rule: and no root daemon runs" || bad "$rule: a root daemon runs"
	quiet 'masir daemon stop' # connect leaves the account's own daemon

	# The service, by root itself: sudo still doesn't know the account.
	timeout --foreground -k 5 60 env -i HOME=/root PATH="$PATH" "$m" daemon enable --user "$uid" --confirmed >"$out" 2>&1 </dev/null && within 10 answers || bad "$rule: no service: $(said)"
	explained 'masir daemon restart' 'masir daemon restart'
	explained 'masir daemon disable' 'masir daemon disable'
	answers && ok "$rule: and the service runs on" || bad "$rule: the service is gone"
	timeout --foreground -k 5 60 env -i HOME=/root PATH="$PATH" "$m" daemon disable --user "$uid" >"$out" 2>&1 </dev/null

	# And what a killed daemon leaves.
	daemon -f "$m" daemon run --user "$uid"
	within 10 sh -c "su -l $u -c 'masir status --no-check' </dev/null | grep -q privileged"
	quiet 'masir connect --no-check --yes'
	within 5 tun_up || bad "$rule: no tunnel to kill: $(said)"
	pkill -9 -f 'masir daemon run'
	sleep 1
	explained 'masir disconnect' 'masir daemon cleanup'
	explained 'masir daemon cleanup' 'masir daemon cleanup'
	quiet 'masir daemon stop'
	timeout --foreground -k 5 60 env -i HOME=/root PATH="$PATH" "$m" daemon cleanup >"$out" 2>&1 </dev/null
	grep -q '^nameserver 10.10.20.1' /etc/resolv.conf && bad "$rule: leftovers stay: $(said)" || ok "$rule: root's command removes them"
	lectured || bad "$rule: sudo has no lecture any more, so this proved nothing: $(said)"
	chmod 4755 "$doas_bin"
done

printf '   %d passed, %d failed\n' "$pass" "$fail"
[ "$fail" = 0 ]

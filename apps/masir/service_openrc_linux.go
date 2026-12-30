package main

import (
	"fmt"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// openrcTemplate is the init script for OpenRC, with what unitTemplate gives systemd as far
// as supervise-daemon can: a restart after a crash, a bounded stop, no new privileges and
// the same five capabilities (see there for why each is needed). It has nothing like
// ProtectSystem, PrivateTmp and ProtectControlGroups, so /usr, /etc and /tmp stay writable
// for a daemon that is root.
//
// Unlike systemd's Restart=on-failure, supervise-daemon starts its child again after a
// clean exit too. The daemon knows it runs under it from the variable, and asks OpenRC to
// stop the service when a client stops the daemon (service.StopSelf).
const openrcTemplate = `#!/sbin/openrc-run
# Written by "masir daemon enable". An update writes it again, so changes made here are lost.

name="masir"
description="masir daemon"

supervisor=supervise-daemon
command="%[1]s"
command_args="daemon run --user %[2]d"
supervise_daemon_args="--env %[3]s=%[4]s"
pidfile="/run/masird.pid"
output_log="%[5]s"
error_log="%[5]s"

# A crash brings it back; one that keeps crashing stays down after 5 times in a minute.
respawn_delay=1
respawn_max=5
respawn_period=60
# The daemon ends its streams and exits on SIGTERM; this only bounds a stop that can't
# finish (a wedged Xray, say).
retry="TERM/10/KILL/5"

no_new_privs=yes
# The kernel's own limit of 4096 open files is little for a proxy.
rc_ulimit="-n 524288"

depend() {
	want net
	after net-online firewall
}

start_pre() {
	# The daemon may not load kernel modules, and TUN needs this one.
	[ -c /dev/net/tun ] || modprobe -q tun

	# Drop every capability except CHOWN (0), DAC_OVERRIDE (1), NET_BIND_SERVICE (10),
	# NET_ADMIN (12) and SYS_PTRACE (19). By number, so that it holds for those that a newer
	# kernel adds.
	local cap=0 last drop=""
	last=$(cat /proc/sys/kernel/cap_last_cap) # not read, which gets only its first digit
	while [ "$cap" -le "$last" ]; do
		case $cap in
		0 | 1 | 10 | 12 | 19) ;;
		*) drop="$drop${drop:+,}!$cap" ;;
		esac
		cap=$((cap + 1))
	done
	# OpenRC can be built without them, and then refuses to start a service that names any.
	if supervise-daemon "$RC_SVCNAME" --capabilities "$drop" --help >/dev/null 2>&1; then
		capabilities="$drop"
	else
		ewarn "This OpenRC can't limit capabilities; masir runs with all of root's."
	fi
	return 0
}
`

func openrcScript(bin string, uid int) string {
	return fmt.Sprintf(openrcTemplate, bin, uid, service.SupervisorEnv, service.OpenRCSupervisor, service.OpenRCLog)
}

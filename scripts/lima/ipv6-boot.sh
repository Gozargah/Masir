#!/bin/bash
# Runs inside a Lima guest as root: IPV6=off makes its next boot use ipv6.disable=1, IPV6=on
# takes that back. It fails where the boot loader isn't one it knows.
set -eu

# Never on somebody's own machine.
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && [ -d /mnt/lima-cidata ] || {
	echo "FAIL: this only runs as root in a Lima guest"
	exit 2
}
case "${IPV6:-}" in on | off) ;; *) echo "usage: IPV6=on|off ipv6-boot.sh" >&2; exit 2 ;; esac

if command -v grubby >/dev/null 2>&1; then # Fedora
	if [ "$IPV6" = off ]; then
		grubby --update-kernel=ALL --args=ipv6.disable=1
	else
		grubby --update-kernel=ALL --remove-args=ipv6.disable
	fi
	sync
	exit
fi

if command -v update-grub >/dev/null 2>&1; then # Ubuntu, Debian
	update="update-grub"
elif command -v grub-mkconfig >/dev/null 2>&1 && [ -f /boot/grub/grub.cfg ]; then
	update="grub-mkconfig -o /boot/grub/grub.cfg"
else
	exit 1
fi
sed -i '/# masir-lima$/d' /etc/default/grub
[ "$IPV6" = on ] ||
	echo 'GRUB_CMDLINE_LINUX="$GRUB_CMDLINE_LINUX ipv6.disable=1" # masir-lima' >>/etc/default/grub
$update >/dev/null 2>&1
sync # the guest may be stopped the hard way

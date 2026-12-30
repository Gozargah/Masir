#!/bin/sh
# The scripts that run inside a guest replace services, firewalls and accounts. The first
# thing each does has to be to refuse any other machine.
set -eu
cd "$(dirname "$0")"
status=0
for script in lima/*.sh lima/cli/setup.sh freebsd-guest-test.sh; do
	[ -e "$script" ] || continue
	first=$(sed -e '/^[[:space:]]*#/d' -e '/^[[:space:]]*$/d' -e '/^set -/d' "$script" | head -1)
	case "$first" in
	'[ "$(uname -s)" = '*' || {') ;;
	*)
		echo "$script: its first command has to refuse a machine that isn't a guest, not: $first" >&2
		status=1
		;;
	esac
done
exit "$status"

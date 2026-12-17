#!/bin/sh
# Runs the desktop app from source against a patched MyGo, for the fast loop when the
# change depends on a patch in patches/. scripts/build-gui.sh does the same for the
# packaged apps; the headless tests and go vet still use the stock module.
#
# Ctrl+C stops the app; go.mod and go.sum are put back and the patched copy removed.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
if [ -z "${MASIR_XRAY_SOURCE:-}" ]; then
 exec sh "$root/scripts/with-xray.sh" sh "$root/scripts/dev-gui.sh" "$@"
fi
cd "$root"

work="$root/.mygo-patched"
go_mod="$root/apps/masir-gui/go.mod"
go_sum="$root/apps/masir-gui/go.sum"
go_mod_orig="$root/.mygo-patched.go.mod"
go_sum_orig="$root/.mygo-patched.go.sum"

cleanup() {
	if [ -f "$go_mod_orig" ]; then
		cp "$go_mod_orig" "$go_mod"
		rm -f "$go_mod_orig"
	fi
	if [ -f "$go_sum_orig" ]; then
		cp "$go_sum_orig" "$go_sum"
		rm -f "$go_sum_orig"
	fi
	rm -rf "$work"
}
# One build or dev session at a time: both patch a copy and edit go.mod.
lock="$root/.mygo-patched.lock"
# A lock without a usable pid is either an owner between mkdir and writing its pid
# or debris after a crash. Never reclaim one younger than this many seconds.
lock_grace=1
lock_mtime() {
	stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || printf '0'
}
lock_fresh() {
	lock_m=$(lock_mtime "$1")
	lock_now=$(date +%s)
	[ "$lock_m" -gt 0 ] 2>/dev/null && [ $((lock_now - lock_m)) -lt "$lock_grace" ]
}
lock_pid() {
	if [ -f "$1/pid" ]; then
		cat "$1/pid" 2>/dev/null || true
	fi
}
lock_valid_pid() {
	case "$1" in
	''|*[!0-9]*) return 1 ;;
	esac
	return 0
}
lock_held() {
	lock_p=$(lock_pid "$lock")
	if lock_valid_pid "$lock_p" && kill -0 "$lock_p" 2>/dev/null; then
		return 0
	fi
	return 1
}
lock_reclaim() {
	# Serialize stale cleanup so two waiters cannot move a lock the other just acquired.
	reclaim="$lock.reclaim"
	if ! mkdir "$reclaim" 2>/dev/null; then
		if [ -d "$reclaim" ] && ! lock_fresh "$reclaim"; then
			stale_reclaim="$reclaim.stale.$$"
			if mv "$reclaim" "$stale_reclaim" 2>/dev/null; then
				rm -rf "$stale_reclaim"
			fi
		fi
		sleep 1
		return 1
	fi
	p=$(lock_pid "$lock")
	if lock_valid_pid "$p"; then
		if kill -0 "$p" 2>/dev/null; then
			rmdir "$reclaim" 2>/dev/null || true
			return 2
		fi
	elif [ -d "$lock" ] && lock_fresh "$lock"; then
		rmdir "$reclaim" 2>/dev/null || true
		sleep 1
		return 1
	fi
	stale="$lock.stale.$$"
	if mv "$lock" "$stale" 2>/dev/null; then
		rm -rf "$stale"
	fi
	rmdir "$reclaim" 2>/dev/null || true
	return 0
}
acquire_lock() {
	while ! mkdir "$lock" 2>/dev/null; do
		if lock_held; then
			echo "dev-gui: another MyGo build or dev session is running (remove $lock if not)" >&2
			exit 1
		fi
		p=$(lock_pid "$lock")
		if ! lock_valid_pid "$p" && [ -d "$lock" ] && lock_fresh "$lock"; then
			sleep 1
			continue
		fi
		result=0
		lock_reclaim || result=$?
		if [ "$result" = 2 ]; then
			echo "dev-gui: another MyGo build or dev session is running (remove $lock if not)" >&2
			exit 1
		fi
	done
	if ! printf '%s\n' "$$" > "$lock/pid" 2>/dev/null; then
		rm -f "$lock/pid"
		rmdir "$lock" 2>/dev/null || true
		echo "dev-gui: cannot write $lock/pid" >&2
		exit 1
	fi
}
release_lock() {
	pid=$(lock_pid "$lock")
	if [ "$pid" = "$$" ]; then
		rm -f "$lock/pid"
		rmdir "$lock" 2>/dev/null || true
	fi
}
acquire_lock
trap 'cleanup; release_lock' EXIT INT TERM

# A run killed before its cleanup left the replace in go.mod.
if [ -f "$go_mod_orig" ]; then
	cp "$go_mod_orig" "$go_mod"
	rm -f "$go_mod_orig"
fi
if [ -f "$go_sum_orig" ]; then
	cp "$go_sum_orig" "$go_sum"
	rm -f "$go_sum_orig"
fi

mygo_dir=$(cd apps/masir-gui && go mod download -json github.com/egoist/mygo |
	sed -n 's/.*"Dir": "\(.*\)".*/\1/p')
if [ -z "$mygo_dir" ] || [ ! -d "$mygo_dir" ]; then
	echo "dev-gui: cannot find the MyGo module source" >&2
	exit 1
fi

rm -rf "$work"
cp -R "$mygo_dir" "$work"
chmod -R u+w "$work"
printf 'Patching MyGo...\n'
for patch in "$root"/patches/mygo-*.patch; do
	if ! git apply -p1 --directory=.mygo-patched --whitespace=nowarn "$patch"; then
		echo "dev-gui: $(basename "$patch") does not apply to mygo $(cd apps/masir-gui && go list -m -f '{{.Version}}' github.com/egoist/mygo)" >&2
		exit 1
	fi
done
cp "$go_mod" "$go_mod_orig"
cp "$go_sum" "$go_sum_orig"
(cd apps/masir-gui && go mod edit -replace github.com/egoist/mygo=../../.mygo-patched)

# mygo dev compiles with go build, which reads the tag from GOFLAGS.
(cd apps/masir-gui && GOFLAGS="${GOFLAGS:+$GOFLAGS }-tags=mygo_patched" \
	MASIR_BIN="$root/dist/masir" go tool mygo dev)

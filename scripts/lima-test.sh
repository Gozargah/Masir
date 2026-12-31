#!/bin/bash
# Linux checks in Lima VMs: the service under systemd and OpenRC, its capabilities, the TUN,
# the sandbox and SELinux. It is not part of `make test` because it boots virtual machines
# and downloads cloud images on the first run.
#
#   bash scripts/lima-test.sh                 # ubuntu, arch, fedora, alpine
#   bash scripts/lima-test.sh arch fedora     # only these
#   bash scripts/lima-test.sh --geo           # also update geo data in each guest
#   bash scripts/lima-test.sh --containers    # also masir in Docker, on ubuntu and alpine
#   bash scripts/lima-test.sh --no-reboot     # skip the part that boots without IPv6
#   bash scripts/lima-test.sh --recreate      # delete and boot the VMs again
#   bash scripts/lima-test.sh --keep          # leave the VMs running afterwards
#   bash scripts/lima-test.sh --clean         # remove the test VMs afterwards
#
# Needs limactl (brew install lima on macOS, https://lima-vm.io on Linux). On Apple
# Silicon the Arch image only boots with QEMU, so `brew install qemu` is needed there.
set -u

root=$(cd "$(dirname "$0")/.." && pwd)
if [ -z "${MASIR_XRAY_SOURCE:-}" ]; then
 exec sh "$root/scripts/with-xray.sh" bash "$root/scripts/lima-test.sh" "$@"
fi
conf="$root/scripts/lima/distros.conf"
port=${MASIR_LIMA_PORT:-8793}
prefix=${MASIR_LIMA_PREFIX:-masir-test-}
geo=0
containers=0
recreate=0
reboot=1
keep=0
clean=0
only=""
passed=""
failed=""
skipped=""

usage() {
	sed -n '2,18p' "$0" | sed 's/^# \{0,1\}//'
	exit "${1:-0}"
}

while [ $# -gt 0 ]; do
	case "$1" in
	--geo) geo=1 ;;
	--containers) containers=1 ;;
	--no-reboot) reboot=0 ;;
	--recreate) recreate=1 ;;
	--keep) keep=1 ;;
	--clean) clean=1 ;;
	--only) shift; only=${1:-} ;;
	-h | --help) usage 0 ;;
	-*) echo "unknown flag: $1" >&2; usage 2 ;;
	*) only=${only:+$only,}$1 ;;
	esac
	shift
done

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
die() {
	printf 'lima-test: %s\n' "$*" >&2
	exit 2
}

command -v limactl >/dev/null 2>&1 ||
	die "limactl is not installed. macOS: brew install lima; Linux: https://lima-vm.io"
[ -f "$conf" ] || die "missing $conf"

arch=$(go env GOARCH) || die "go is needed to cross-compile the Linux binary"
case "$arch" in
arm64) qemu_bin=qemu-system-aarch64 ;;
amd64) qemu_bin=qemu-system-x86_64 ;;
*) die "unsupported host architecture: $arch" ;;
esac

# The subscription server: the guests fetch one share link from the host, so they need
# no python, no pacman and no network of their own to test the TUN.
sub_dir=$(mktemp -d "${TMPDIR:-/tmp}/masir-lima.XXXXXX") || die "mktemp failed"
sub_url=""
server_pid=""
watchdog=""
cleanup() {
	[ -z "$server_pid$watchdog" ] || kill $server_pid $watchdog 2>/dev/null
	rm -rf "$sub_dir"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

# Nothing here may wait without end. Each script in a guest has a limit (see guest), and so has
# all of it, which stops what runs then, with everything it started.
stop_tree() {
	for child in $(pgrep -P "$1"); do stop_tree "$child"; done
	kill "$1" 2>/dev/null
}
main=$$
(
	end=$(($(date +%s) + ${MASIR_LIMA_LIMIT:-7200}))
	self=$(exec sh -c 'echo $PPID') # $BASHPID isn't in the bash of macOS
	while kill -0 "$main" 2>/dev/null; do
		if [ "$(date +%s)" -ge "$end" ]; then
			echo "lima-test: stopped, it took longer than ${MASIR_LIMA_LIMIT:-7200} seconds" >&2
			for child in $(pgrep -P "$main"); do [ "$child" = "$self" ] || stop_tree "$child"; done
			kill "$main"
			exit
		fi
		sleep 2
	done
) &
watchdog=$!

if command -v python3 >/dev/null 2>&1; then
	cat >"$sub_dir/sub" <<'EOF'
vless://b831381d-6324-4d53-ad4f-8cda48b30811@www.example.com:443?encryption=none&security=tls&sni=www.example.com&type=tcp#lima-test
EOF
	# It ends with this script, however that ends: it is open to the network.
	(cd "$sub_dir" && exec python3 -c '
import http.server, os, sys, threading, time
def follow(parent):
    while os.getppid() == parent: time.sleep(1)
    os._exit(0)
threading.Thread(target=follow, args=(os.getppid(),), daemon=True).start()
http.server.ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1])), http.server.SimpleHTTPRequestHandler).serve_forever()
' "$port" >/dev/null 2>&1) &
	server_pid=$!
	sleep 1
	kill -0 "$server_pid" 2>/dev/null || die "port $port is taken; MASIR_LIMA_PORT picks another"
	sub_url="http://host.lima.internal:$port/sub"
else
	say "note: no python3 on the host, so the TUN step will be skipped in every guest"
fi

bin="$sub_dir/masir"
step "building the Linux/$arch binary"
(cd "$root/apps/masir" && GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -o "$bin" .) ||
	die "go build failed"

# The service is installed with the geo data beside its binary.
geo_dir="$root/build/geo"
[ -f "$geo_dir/geoip.dat" ] && [ -f "$geo_dir/geosite.dat" ] ||
	(cd "$root" && sh scripts/fetch-geo.sh) || die "no geo data in $geo_dir"

logs="$root/dist/lima-logs"
mkdir -p "$logs" || die "cannot create $logs"

wanted() {
	[ -z "$only" ] && return 0
	case ",$only," in *",$1,"*) return 0 ;; esac
	return 1
}

# wait_ready waits until the guest answers over SSH, or gives up and says so.
wait_ready() {
	i=0
	while [ "$i" -lt 90 ]; do
		if limactl shell "$1" -- true </dev/null >/dev/null 2>&1; then return 0; fi
		i=$((i + 1))
		sleep 2
	done
	return 1
}

ensure_vm() {
	vm=$1
	template=$2
	vmtype=$3

	if [ "$recreate" = 1 ] && limactl list -q 2>/dev/null | grep -qx "$vm"; then
		limactl delete -f "$vm" </dev/null >/dev/null 2>&1
	fi

	if limactl list -q 2>/dev/null | grep -qx "$vm"; then
		limactl start --tty=false "$vm" </dev/null >/dev/null 2>&1 || return 1
	else
		set -- start --name "$vm" --tty=false --containerd none
		if [ "$vmtype" = "qemu" ]; then
			command -v "$qemu_bin" >/dev/null 2>&1 ||
				die "$qemu_bin is missing; the arch guest needs QEMU (macOS: brew install qemu)"
			set -- "$@" --vm-type qemu
		fi
		limactl "$@" "$template" </dev/null >"$logs/$vm.start.log" 2>&1 || {
			# A cloud image download can end early; one retry is usually enough.
			say "   start failed, retrying once: $(tail -1 "$logs/$vm.start.log")"
			limactl delete -f "$vm" </dev/null >/dev/null 2>&1
			limactl "$@" "$template" </dev/null >>"$logs/$vm.start.log" 2>&1 || return 1
		}
	fi
	wait_ready "$vm"
}

# guest vm script [NAME=value…] runs a script of scripts/lima as root in the guest: a copy of
# the file, never its text through a shell here, where a slip would run it on this machine.
guest() {
	vm=$1
	script=$2
	shift 2
	shell=bash
	[ "$(head -1 "$root/scripts/lima/$script")" = '#!/bin/sh' ] && shell=sh
	scp -q -F "$HOME/.lima/$vm/ssh.config" -o BatchMode=yes "$root/scripts/lima/$script" "lima-$vm:/tmp/$script" </dev/null || return 1
	vars=""
	[ $# = 0 ] || vars=$(printf '%q ' "$@")
	# Two to four times what each takes.
	case $script in
	guest-test.sh | trial-test.sh | doas-test.sh) limit=1200 ;;
	*) limit=600 ;;
	esac
	# bash runs its trap only once the command it waits for has ended, which can take that command's
	# own limit of 60 seconds. Killed before that, a script leaves the guest as it was in the middle.
	ssh -F "$HOME/.lima/$vm/ssh.config" -o BatchMode=yes -o ServerAliveInterval=15 "lima-$vm" \
		"sudo env $vars timeout -k 90 $limit $shell /tmp/$script" </dev/null
	ended=$?
	case $ended in 124 | 137 | 143) say "   FAIL  $script was stopped after $limit seconds" ;; esac
	return "$ended"
}

# reboot waits for another boot id: SSH still answers for a moment after the command.
reboot_guest() {
	boot_id() {
		ssh -F "$HOME/.lima/$1/ssh.config" -o BatchMode=yes -o ControlPath=none -o ConnectTimeout=3 "lima-$1" cat /proc/sys/kernel/random/boot_id </dev/null 2>/dev/null
	}
	before=$(boot_id "$1")
	limactl shell "$1" -- sudo reboot </dev/null >/dev/null 2>&1
	i=0
	while [ "$i" -lt 60 ]; do
		now=$(boot_id "$1")
		[ -n "$now" ] && [ "$now" != "$before" ] && return 0
		i=$((i + 1))
		sleep 2
	done
	return 1
}

# put_masir copies what every script starts from; a reboot can empty /tmp. scp, not limactl
# copy: the latter drives the guest's rsync, which some older images ship broken.
put_masir() {
	scp -q -F "$HOME/.lima/$1/ssh.config" -o BatchMode=yes "$bin" "$geo_dir/geoip.dat" "$geo_dir/geosite.dat" "$root/scripts/lima/typed.py" "lima-$1:/tmp/" </dev/null
}

run_guest() {
	vm=$1
	flags=$2
	cfg="$HOME/.lima/$vm/ssh.config"
	[ -f "$cfg" ] || {
		say "   no ssh config at $cfg"
		return 1
	}
	put_masir "$vm" || return 1
	bad=0
	if [ "$flags" = openrc ]; then
		for as in user root; do
			say "   -- for $as"
			guest "$vm" openrc-test.sh "AS=$as" "SUB_URL=$sub_url" || bad=1
			say "   -- after a reboot"
			reboot_guest "$vm" && guest "$vm" openrc-test.sh "AS=$as" PHASE=boot || bad=1
			say "   -- masir daemon disable"
			guest "$vm" openrc-test.sh "AS=$as" PHASE=remove || bad=1
		done
	else
		guest "$vm" guest-test.sh "SUB_URL=$sub_url" "GEO=$geo" "MASIR_LIMA_DISTRO=$vm" || bad=1
		guest "$vm" root-test.sh "SUB_URL=$sub_url" "GEO=$geo" || bad=1
	fi
	say "   -- what a killed daemon leaves"
	for as in user root; do
		guest "$vm" leftover-test.sh "AS=$as" || bad=1
	done
	for as in user root; do
		guest "$vm" setup-test.sh "AS=$as" || bad=1
	done
	guest "$vm" trial-test.sh || bad=1
	say "   -- doas instead of sudo"
	guest "$vm" doas-test.sh || bad=1
	[ "$containers" = 0 ] || run_containers "$vm" || bad=1
	return "$bad"
}

# run_containers tests masir in Docker, with the Dockerfile that docs/containers.md gives: the
# first one there. What follows it are lines to change in it, such as another CMD.
run_containers() {
	say "   -- containers"
	awk '/^```dockerfile$/ && !done {on=1; next} /^```$/ && on {on=0; done=1} on' "$root/docs/containers.md" >"$sub_dir/Dockerfile"
	scp -q -F "$HOME/.lima/$1/ssh.config" -o BatchMode=yes "$sub_dir/Dockerfile" "lima-$1:/tmp/" </dev/null || return 1
	guest "$1" docker-setup.sh
	case $? in
	0) guest "$1" container-test.sh ;;
	3) say "   SKIP  no Docker for this distribution here" ;;
	*) say "   FAIL  Docker isn't available in the guest" && return 1 ;;
	esac
}

# run_guest_without_ipv6 boots the guest with ipv6.disable=1 for the checks that need it, and
# back again, because the next run uses the same guest.
run_guest_without_ipv6() {
	vm=$1
	ipv6_boot() {
		guest "$vm" ipv6-boot.sh "IPV6=$1" || return 1
		# A guest that takes too long to shut down can't be started again until it is stopped.
		limactl stop "$vm" </dev/null >/dev/null 2>&1 || limactl stop -f "$vm" </dev/null >/dev/null 2>&1
		limactl start --tty=false "$vm" </dev/null >/dev/null 2>&1 && wait_ready "$vm"
	}
	if ! ipv6_boot off; then
		say "   SKIP  this guest can't be booted with ipv6.disable=1"
		return 0
	fi
	put_masir "$vm" && guest "$vm" guest-test.sh "SUB_URL=$sub_url" ONLY=no-ipv6 "MASIR_LIMA_DISTRO=$vm"
	result=$?
	ipv6_boot on || say "   note: $vm still boots without IPv6; --recreate replaces it"
	return "$result"
}

summary() {
	printf '\n===== summary =====\n'
	[ -n "$passed" ] && printf '  passed:  %s\n' "$passed"
	[ -n "$skipped" ] && printf '  skipped: %s\n' "$skipped"
	[ -n "$failed" ] && printf '  failed:  %s\n' "$failed"
	printf '  logs:    %s\n' "$logs"
	[ -z "$failed" ]
}

while IFS=$'\t' read -r distro template vmtype flags <&3; do
	case "$distro" in '' | '#'*) continue ;; esac
	wanted "$distro" || continue

	step "$distro ($template)"
	if [ "$flags" = "qemu-required" ] && ! command -v "$qemu_bin" >/dev/null 2>&1; then
		say "   skipped: $qemu_bin is missing"
		skipped="$skipped $distro"
		continue
	fi

	if ! ensure_vm "$prefix$distro" "$template" "$vmtype"; then
		say "   FAILED to start (log: $logs/$prefix$distro.start.log)"
		failed="$failed $distro"
		continue
	fi

	log="$logs/$distro.log"
	say "   log: $log (tail -f it to watch this guest)"
	run_guest "$prefix$distro" "$flags" 2>&1 | tee "$log"
	status=${PIPESTATUS[0]}
	if [ "$reboot" = 1 ] && [ -n "$sub_url" ] && [ "$flags" != openrc ]; then
		say "   again without IPv6 in the kernel"
		run_guest_without_ipv6 "$prefix$distro" 2>&1 | tee -a "$log"
		[ "${PIPESTATUS[0]}" = 0 ] || status=1
	fi
	[ "$status" = 0 ] && passed="$passed $distro" || failed="$failed $distro"

	if [ "$keep" = 0 ] && [ "$clean" = 1 ]; then
		limactl delete -f "$prefix$distro" </dev/null >/dev/null 2>&1
	elif [ "$keep" = 0 ]; then
		limactl stop "$prefix$distro" </dev/null >/dev/null 2>&1
	fi
done 3<"$conf"

summary

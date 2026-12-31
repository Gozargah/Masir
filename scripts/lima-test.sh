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
guest_script="$root/scripts/lima/guest-test.sh"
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
	sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'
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
cleanup() {
	[ -n "$server_pid" ] && kill "$server_pid" 2>/dev/null
	rm -rf "$sub_dir"
}
trap cleanup EXIT INT TERM

if command -v python3 >/dev/null 2>&1; then
	cat >"$sub_dir/sub" <<'EOF'
vless://b831381d-6324-4d53-ad4f-8cda48b30811@www.example.com:443?encryption=none&security=tls&sni=www.example.com&type=tcp#lima-test
EOF
	(cd "$sub_dir" && exec python3 -m http.server "$port" --bind 0.0.0.0 >/dev/null 2>&1) &
	server_pid=$!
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

# guest vm script [ENV=value…] runs a script as root in the guest.
guest() {
	vm=$1
	script=$2
	shift 2
	shell=bash
	[ "$(head -1 "$script")" = '#!/bin/sh' ] && shell=sh
	ssh -F "$HOME/.lima/$vm/ssh.config" -o BatchMode=yes "lima-$vm" "sudo env $* $shell -s" <"$script"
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
	scp -q -F "$HOME/.lima/$1/ssh.config" -o BatchMode=yes "$bin" "$geo_dir/geoip.dat" "$geo_dir/geosite.dat" "lima-$1:/tmp/" </dev/null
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
		script="$root/scripts/lima/openrc-test.sh"
		for as in user root; do
			say "   -- for $as"
			guest "$vm" "$script" "AS=$as" "SUB_URL='$sub_url'" || bad=1
			say "   -- after a reboot"
			reboot_guest "$vm" && guest "$vm" "$script" "AS=$as" PHASE=boot || bad=1
			say "   -- masir daemon disable"
			guest "$vm" "$script" "AS=$as" PHASE=remove || bad=1
		done
	else
		guest "$vm" "$guest_script" "SUB_URL='$sub_url'" "GEO='$geo'" "MASIR_LIMA_DISTRO='$vm'" || bad=1
		if [ -n "$sub_url" ]; then
			say "   -- what a killed daemon leaves"
			run_leftover "$vm" || bad=1
		fi
		say "   -- masir for root"
		run_root "$vm" || bad=1
		say "   -- the tunnel's trial"
		run_trial "$vm" || bad=1
	fi
	say "   -- doas instead of sudo"
	scp -q -F "$cfg" -o BatchMode=yes "$root/scripts/lima/doas-test.sh" "lima-$vm:/tmp/" </dev/null &&
		ssh -F "$cfg" -o BatchMode=yes "lima-$vm" "sudo timeout -k 90 600 sh /tmp/doas-test.sh" </dev/null || bad=1
	[ "$containers" = 0 ] || run_containers "$vm" || bad=1
	return "$bad"
}

# run_containers tests masir in Docker, with the Dockerfile that docs/containers.md gives: the
# first one there. What follows it are lines to change in it, such as another CMD.
run_containers() {
	cfg="$HOME/.lima/$1/ssh.config"
	say "   -- containers"
	awk '/^```dockerfile$/ && !done {on=1; next} /^```$/ && on {on=0; done=1} on' "$root/docs/containers.md" >"$sub_dir/Dockerfile"
	cat >"$sub_dir/docker.sh" <<'EOF'
#!/bin/sh
if command -v apk >/dev/null; then
	apk add -q docker tcpdump curl && { rc-service -q docker status || rc-service -q docker start; }
elif command -v apt-get >/dev/null; then
	apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker.io tcpdump curl
else
	exit 3
fi >/tmp/docker-install.log 2>&1 || { tail -3 /tmp/docker-install.log; exit 1; }
i=0
until docker info >/dev/null 2>&1; do
	i=$((i + 1))
	[ "$i" -lt 30 ] || { echo "Docker didn't start"; exit 1; }
	sleep 1
done
rm -rf /tmp/ctx && mkdir /tmp/ctx && install -m 0755 /tmp/masir /tmp/ctx/ && cp /tmp/geoip.dat /tmp/geosite.dat /tmp/Dockerfile /tmp/ctx/
EOF
	scp -q -F "$cfg" -o BatchMode=yes "$bin" "$geo_dir/geoip.dat" "$geo_dir/geosite.dat" "$sub_dir/Dockerfile" "lima-$1:/tmp/" </dev/null || return 1
	guest "$1" "$sub_dir/docker.sh"
	case $? in
	0) guest "$1" "$root/scripts/lima/container-test.sh" ;;
	3) say "   SKIP  no Docker for this distribution here" ;;
	*) say "   FAIL  Docker isn't available in the guest" && return 1 ;;
	esac
}

# run_leftover kills daemons in the guest that run_guest has set up.
run_leftover() {
	cfg="$HOME/.lima/$1/ssh.config"
	scp -q -F "$cfg" -o BatchMode=yes "$root/scripts/lima/leftover-test.sh" "lima-$1:/tmp/" </dev/null || return 1
	ssh -n -F "$cfg" -o BatchMode=yes "lima-$1" "sudo bash /tmp/leftover-test.sh"
}

# run_root is masir for a machine whose person is root. It removes the service of run_guest.
run_root() {
	cfg="$HOME/.lima/$1/ssh.config"
	# From a file, not stdin: it starts itself again where sudo can't run.
	scp -q -F "$cfg" -o BatchMode=yes "$root/scripts/lima/root-test.sh" "lima-$1:/tmp/" </dev/null || return 1
	ssh -n -F "$cfg" -o BatchMode=yes "lima-$1" "sudo env SUB_URL='$sub_url' GEO='$geo' bash /tmp/root-test.sh"
}

# run_trial is the tunnel's trial for root over SSH, with a service of its own.
run_trial() {
	cfg="$HOME/.lima/$1/ssh.config"
	scp -q -F "$cfg" -o BatchMode=yes "$root/scripts/lima/trial-test.sh" "lima-$1:/tmp/" </dev/null || return 1
	ssh -n -F "$cfg" -o BatchMode=yes "lima-$1" "sudo bash /tmp/trial-test.sh"
}

# run_guest_without_ipv6 boots the guest with ipv6.disable=1 for the checks that need it, and
# back again, because the next run uses the same guest.
run_guest_without_ipv6() {
	vm=$1
	cfg="$HOME/.lima/$vm/ssh.config"
	ipv6_boot() {
		ssh -F "$cfg" -o BatchMode=yes "lima-$vm" "sudo bash -s $1" <"$root/scripts/lima/ipv6-boot.sh" || return 1
		# A guest that takes too long to shut down can't be started again until it is stopped.
		limactl stop "$vm" </dev/null >/dev/null 2>&1 || limactl stop -f "$vm" </dev/null >/dev/null 2>&1
		limactl start --tty=false "$vm" </dev/null >/dev/null 2>&1 && wait_ready "$vm"
	}
	if ! ipv6_boot off; then
		say "   SKIP  this guest can't be booted with ipv6.disable=1"
		return 0
	fi
	put_masir "$vm" && guest "$vm" "$guest_script" "SUB_URL='$sub_url'" ONLY=no-ipv6 "MASIR_LIMA_DISTRO='$vm'"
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

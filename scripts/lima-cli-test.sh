#!/bin/bash
# The command line, used the way a person uses it: a Linux guest, a real terminal, and
# scripts/lima/cli/scenarios.py typing commands and pressing keys. docs/cli-e2e.md says what
# each scenario is for. Not part of `make test`: it boots a virtual machine.
#
#   bash scripts/lima-cli-test.sh                  # every scenario, about 4 minutes
#   bash scripts/lima-cli-test.sh --only service   # one group
#   bash scripts/lima-cli-test.sh --only S06,V03   # some scenarios
#   bash scripts/lima-cli-test.sh --list           # what there is
#   bash scripts/lima-cli-test.sh --no-build       # only the scenarios changed
#   bash scripts/lima-cli-test.sh --keep           # leave the guest running afterwards
#   bash scripts/lima-cli-test.sh --clean          # delete the guest afterwards
#
# Needs limactl, python3 and go. Nothing reaches a real provider or GitHub: subscriptions,
# proxies and releases are served locally, and the test binaries carry a throwaway update key.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
vm=${MASIR_LIMA_CLI_VM:-masir-cli-ubuntu}
work="$root/dist/lima-cli"
out="$work/transcripts"
port=18080
only="" build=1 keep=0 clean=0

while [ $# -gt 0 ]; do
	case "$1" in
	--only) shift; only=${1:?--only needs scenario ids or groups} ;;
	--list) exec python3 "$root/scripts/lima/cli/run.py" --list ;;
	--no-build) build=0 ;;
	--keep) keep=1 ;;
	--clean) clean=1 ;;
	*) sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
	esac
	shift
done
[[ "$only" =~ ^[A-Za-z0-9,]*$ ]] || { echo "lima-cli-test: --only takes ids or groups, like S03,V02" >&2; exit 2; }
for tool in limactl python3 go; do
	command -v "$tool" >/dev/null || { echo "lima-cli-test: $tool is not installed" >&2; exit 2; }
done
# A typo should fail now, not after a build and a boot.
python3 "$root/scripts/lima/cli/run.py" --list --only "$only" >/dev/null || exit 2
step() { printf '\n==> %s\n' "$*"; }

boot() {
	if [ -d "$HOME/.lima/$vm" ]; then
		limactl start --tty=false "$vm" </dev/null >"$work/boot.log" 2>&1
	else
		limactl start --name "$vm" --tty=false --containerd none --cpus 4 --memory 4 template:ubuntu-lts </dev/null >"$work/boot.log" 2>&1
	fi || { tail -5 "$work/boot.log" >&2; return 1; }
}

mkdir -p "$work"
step "building masir and booting $vm (the first time downloads an Ubuntu image; log: $work/boot.log)"
boot & booting=$!
if [ "$build" = 1 ] || [ ! -f "$work/bin/masir-0.99.0" ]; then bash "$root/scripts/lima/cli/build.sh" linux "$work"; fi
wait "$booting"

# On loopback, where Lima forwards the guest's host.lima.internal: never an open proxy.
python3 "$root/scripts/lima/cli/fixtures.py" host --port "$port" >"$work/fixtures.log" 2>&1 &
fixtures=$!
finish() {
	kill "$fixtures" 2>/dev/null || true
	if [ "$clean" = 1 ]; then
		limactl delete -f "$vm" </dev/null >/dev/null 2>&1
	elif [ "$keep" = 0 ]; then
		limactl stop "$vm" </dev/null >/dev/null 2>&1
	fi
}
trap finish EXIT
sleep 1
kill -0 "$fixtures" 2>/dev/null || { cat "$work/fixtures.log" >&2; exit 1; }

guest() { ssh -F "$HOME/.lima/$vm/ssh.config" -o BatchMode=yes "lima-$vm" "$@"; }
step "copying masir, its geo data and the scenarios"
guest 'sudo rm -rf /opt/e2e /tmp/e2e-out && sudo mkdir -p /opt/e2e'
COPYFILE_DISABLE=1 tar --exclude __pycache__ -cf - -C "$work" bin releases -C "$root/scripts/lima" cli -C "$root" build/geo |
	guest 'sudo tar -C /opt/e2e -xf - --no-same-owner 2>/dev/null; sudo bash /opt/e2e/cli/setup.sh'

step "running the scenarios"
status=0
guest "cd /tmp && sudo timeout -k 30 1800 python3 /opt/e2e/cli/run.py --out /tmp/e2e-out --only '$only'" || status=$?
rm -rf "$out" && mkdir -p "$out"
guest 'sudo tar -C /tmp/e2e-out -cf - .' | tar -C "$out" -xf -
printf '\nTranscripts of every screen: %s\n' "$out"
exit "$status"

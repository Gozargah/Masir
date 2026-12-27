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
arch=$(go env GOARCH)
if command -v sha256sum >/dev/null; then sha256() { sha256sum "$@"; }; else sha256() { shasum -a 256 "$@"; }; fi

# The masir that is tested (0.99.0), and a signed release of the next version to update to.
build_release() {
	rm -rf "$work/bin" "$work/releases"
	masir="$work/releases/Gozargah/Masir" geo="$work/releases/Loyalsoldier/v2ray-rules-dat"
	mkdir -p "$work/bin/new" "$masir" "$geo"
	[ -f "$root/build/geo/geosite.dat" ] || (cd "$root" && sh scripts/fetch-geo.sh)
	keys=$(cd "$root/libs/masir-daemon" && go run ./cmd/test-sign keygen)
	MASIR_UPDATE_PUBKEY=$(sed -n 's/^MASIR_UPDATE_PUBKEY=//p' <<<"$keys")
	MINISIGN_SECRET_KEY=$(sed -n 's/^MINISIGN_SECRET_KEY=//p' <<<"$keys")
	export MASIR_UPDATE_PUBKEY MINISIGN_SECRET_KEY root arch bin_dir="$work/bin"  # with-xray.sh has a $work too
	sh "$root/scripts/with-xray.sh" bash -euc '
		update=github.com/Gozargah/Masir/libs/masir-daemon/internal/update
		compile() {
			cd "$root/apps/masir" && GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -o "$2" \
				-ldflags "-X main.version=$1 -X $update.publicKeys=$MASIR_UPDATE_PUBKEY -X $update.apiBase=http://127.0.0.1:18090" .
		}
		compile 0.99.0 "$bin_dir/masir-0.99.0" & first=$!
		compile 0.99.1 "$bin_dir/new/masir"
		wait $first'
	for f in geoip.dat geosite.dat; do
		cp "$root/build/geo/$f" "$work/bin/new/"
		# Newer data that still parses: an unknown protobuf field at the end.
		{ cat "$root/build/geo/$f"; printf '\240\006\001'; } >"$geo/$f"
		(cd "$geo" && sha256 "$f" >"$f.sha256sum")
	done
	archive="masir-cli-linux-0.99.1-$arch.tar.gz"
	COPYFILE_DISABLE=1 tar -C "$work/bin/new" -czf "$masir/$archive" masir geoip.dat geosite.dat
	(cd "$masir" && sha256 "$archive" >checksums.txt)
	(cd "$root/libs/masir-daemon" && go run ./cmd/test-sign sign "$masir/checksums.txt")
	echo '{"tag_name":"v0.99.1","html_url":"https://github.com/Gozargah/Masir/releases/tag/v0.99.1","published_at":"2026-12-20T10:00:00Z"}' >"$masir/release.json"
	echo '{"tag_name":"202612260000","html_url":"https://example.com","published_at":"2026-12-26T00:00:00Z"}' >"$geo/release.json"
	rm -rf "$work/bin/new"
}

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
if [ "$build" = 1 ] || [ ! -f "$work/bin/masir-0.99.0" ]; then build_release; fi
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
guest "cd /tmp && sudo python3 /opt/e2e/cli/run.py --out /tmp/e2e-out --only '$only'" || status=$?
rm -rf "$out" && mkdir -p "$out"
guest 'sudo tar -C /tmp/e2e-out -cf - .' | tar -C "$out" -xf -
printf '\nTranscripts of every screen: %s\n' "$out"
exit "$status"

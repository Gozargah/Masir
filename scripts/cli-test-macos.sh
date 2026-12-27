#!/bin/bash
# The command-line scenarios of docs/cli-e2e.md on macOS itself. They create users, install
# and remove masir's service, kill its daemons and turn its tunnel on, so this runs only on a
# machine nobody uses: .github/workflows/cli-macos.yml runs it on a GitHub runner.
#
#   bash scripts/cli-test-macos.sh [S06,V03 | service]
#
# Elsewhere, on a virtual machine say, MASIR_E2E_DISPOSABLE=1 allows it.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
work="$root/dist/cli-macos"
only=${1:-}

[ "$(uname -s)" = Darwin ] || { echo "cli-test-macos: this is for macOS; use make lima-cli-test" >&2; exit 2; }
if [ "${GITHUB_ACTIONS:-}" != true ] && [ "${MASIR_E2E_DISPOSABLE:-}" != 1 ]; then
	echo "cli-test-macos: this takes over the machine's masir, users and network; it is for a disposable Mac" >&2
	exit 2
fi
for f in /Library/LaunchDaemons/com.masir.masird.plist /Library/PrivilegedHelperTools/masir /Applications/Masir.app \
	/usr/local/bin/{masir,geoip.dat,geosite.dat} /etc/sudoers.d/zz-masir-e2e; do
	[ ! -e "$f" ] || { echo "cli-test-macos: masir is installed here ($f); this would replace or remove it" >&2; exit 2; }
done
[[ "$only" =~ ^[A-Za-z0-9,]*$ ]] || { echo "cli-test-macos: pass ids or groups, like S03,V02" >&2; exit 2; }
command -v tmux >/dev/null || { echo "cli-test-macos: tmux is not installed" >&2; exit 2; }
python3 "$root/scripts/lima/cli/run.py" --list --only "$only" >/dev/null || exit 2
step() { printf '\n==> %s\n' "$*"; }

step "building masir"
mkdir -p "$work"
bash "$root/scripts/lima/cli/build.sh" darwin "$work"

step "installing it and starting the servers"
e2e=/opt/e2e
servers=()
finish() {
	[ ${#servers[@]} = 0 ] || kill "${servers[@]}" 2>/dev/null || true
	# Nothing that keeps running, or lets a user whose password is known use sudo, stays.
	sudo launchctl bootout system/com.masir.masird 2>/dev/null || true
	# A daemon without the service outlives its terminal. It gets time to take its tunnel down.
	sudo pkill -TERM -x masir 2>/dev/null || true
	for _ in {1..50}; do
		pgrep -x masir >/dev/null || break
		sleep 0.1
	done
	sudo pkill -KILL -x masir 2>/dev/null || true
	sudo rm -rf /etc/sudoers.d/zz-masir-e2e /Library/LaunchDaemons/com.masir.masird.plist \
		/Library/PrivilegedHelperTools/masir /usr/local/bin/{masir,geoip.dat,geosite.dat} "$e2e"
}
trap finish EXIT
sudo rm -rf "$e2e" /tmp/e2e-out
sudo mkdir -p "$e2e/build" /usr/local/bin
sudo cp -R "$work/bin" "$work/releases" "$root/scripts/lima/cli" "$e2e/"
sudo cp -R "$root/build/geo" "$e2e/build/"
sudo chown -R root:wheel "$e2e"
sudo chmod -R a+rX "$e2e"
sudo install -m 0755 "$e2e/bin/masir-0.99.0" /usr/local/bin/masir
sudo install -m 0644 "$e2e/build/geo/geoip.dat" "$e2e/build/geo/geosite.dat" /usr/local/bin/
interface=$(route -n get default | sed -n 's/.*interface: //p')
python3 "$e2e/cli/fixtures.py" host --port 18080 --node-host 127.0.0.1 --interface "$interface" >"$work/fixtures.log" 2>&1 &
servers+=($!)
python3 "$e2e/cli/fixtures.py" releases --port 18090 --dir "$e2e/releases" >"$work/releases.log" 2>&1 &
servers+=($!)
sleep 1
for p in "${servers[@]}"; do
	kill -0 "$p" 2>/dev/null || { cat "$work/fixtures.log" "$work/releases.log" >&2; exit 1; }
done

step "running the scenarios"
status=0
sudo E2E_SUBS=http://127.0.0.1:18080 PATH="$PATH" PYTHONDONTWRITEBYTECODE=1 \
	"$(command -v python3)" "$e2e/cli/run.py" --out /tmp/e2e-out --only "$only" || status=$?
rm -rf "$work/transcripts"
sudo cp -R /tmp/e2e-out "$work/transcripts"
sudo chown -R "$(id -u)" "$work/transcripts"
cat "$work/transcripts/report.md" >>"${GITHUB_STEP_SUMMARY:-/dev/null}" || true
printf '\nTranscripts of every screen: %s\n' "$work/transcripts"
exit "$status"

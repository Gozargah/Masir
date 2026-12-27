#!/bin/bash
# Builds what the command-line scenarios test, for this machine's architecture: masir 0.99.0
# in WORK/bin, and in WORK/releases a signed release of the next version to update to.
#   build.sh linux|darwin WORK
set -euo pipefail
goos=$1 work=$2
root=$(cd "$(dirname "$0")/../../.." && pwd)
arch=$(go env GOARCH)
if command -v sha256sum >/dev/null; then sha256() { sha256sum "$@"; }; else sha256() { shasum -a 256 "$@"; }; fi

rm -rf "$work/bin" "$work/releases"
masir="$work/releases/Gozargah/Masir" geo="$work/releases/Loyalsoldier/v2ray-rules-dat"
mkdir -p "$work/bin/new" "$masir" "$geo"
[ -f "$root/build/geo/geosite.dat" ] || (cd "$root" && sh scripts/fetch-geo.sh)
keys=$(cd "$root/libs/masir-daemon" && go run ./cmd/test-sign keygen)
MASIR_UPDATE_PUBKEY=$(sed -n 's/^MASIR_UPDATE_PUBKEY=//p' <<<"$keys")
MINISIGN_SECRET_KEY=$(sed -n 's/^MINISIGN_SECRET_KEY=//p' <<<"$keys")
export MASIR_UPDATE_PUBKEY MINISIGN_SECRET_KEY root goos arch bin_dir="$work/bin"  # with-xray.sh has a $work too
sh "$root/scripts/with-xray.sh" bash -euc '
	update=github.com/Gozargah/Masir/libs/masir-daemon/internal/update
	compile() {
		cd "$root/apps/masir" && GOOS=$goos GOARCH=$arch CGO_ENABLED=0 go build -o "$2" \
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
archive="masir-cli-$goos-0.99.1-$arch.tar.gz"
COPYFILE_DISABLE=1 tar -C "$work/bin/new" -czf "$masir/$archive" masir geoip.dat geosite.dat
(cd "$masir" && sha256 "$archive" >checksums.txt)
(cd "$root/libs/masir-daemon" && go run ./cmd/test-sign sign "$masir/checksums.txt")
echo '{"tag_name":"v0.99.1","html_url":"https://github.com/Gozargah/Masir/releases/tag/v0.99.1","published_at":"2026-12-20T10:00:00Z"}' >"$masir/release.json"
echo '{"tag_name":"202612260000","html_url":"https://example.com","published_at":"2026-12-26T00:00:00Z"}' >"$geo/release.json"
rm -rf "$work/bin/new"

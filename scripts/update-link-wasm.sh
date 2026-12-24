#!/bin/sh
# Refreshes the share-link parser and generator embedded in masir, in
# libs/masir-daemon/internal/sharelink. It is dist/link.wasm of the published
# @gozargah/xray-schema package, unmodified; its source is
# https://github.com/Gozargah/xray-schema (src/link), under LGPL-3.0. When moving to a new
# release, update version and sha256 (of link.wasm) below and run the package's tests.
set -eu

version=0.0.33
sha256=cecba5351f938ef032a5855832cb2fbb63e381043c9508722995dabc31882289
out=libs/masir-daemon/internal/sharelink

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/package.tgz" "https://registry.npmjs.org/@gozargah/xray-schema/-/xray-schema-$version.tgz"
tar -xzf "$tmp/package.tgz" -C "$tmp"
wasm="$tmp/package/dist/link.wasm"
if command -v sha256sum >/dev/null; then
	got=$(sha256sum "$wasm" | awk '{print $1}')
else
	got=$(shasum -a 256 "$wasm" | awk '{print $1}')
fi
if [ "$got" != "$sha256" ]; then
	echo "link.wasm $version: checksum mismatch (got $got)" >&2
	exit 1
fi
cp "$wasm" "$out/link.wasm"
cp "$tmp/package/LICENSE" "$out/LICENSE.txt"
echo "link.wasm $version ok"

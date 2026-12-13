#!/bin/sh
# Generate release packaging after both Linux debs have been built.
# Requires makepkg (Arch Linux); no package compilation or downloads occur.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
version=${1:?usage: build-arch.sh VERSION OUTPUT_DIRECTORY}
out=${2:?usage: build-arch.sh VERSION OUTPUT_DIRECTORY}
base=${version%%-*}
case "$base" in
    ''|*[!0-9.]*|.*|*.|*..*) echo 'build-arch: expected a semantic release version' >&2; exit 1 ;;
esac
if [ "$base" != "$version" ]; then
    pre=${version#*-}
    case "$pre" in
        ''|*[!0-9A-Za-z.-]*|.*|*.|-*|*-|*..*)
            echo 'build-arch: invalid prerelease version' >&2; exit 1 ;;
    esac
fi
# arch_version matches MyGo's Arch pkgver mapping (cmd/mygo/pkgbuild.go:archVersion):
# hyphens are forbidden in pkgver, and vercmp sorts e.g. 0.9.0beta.1 < 0.9.0.
arch_version() {
    v=${1#v}
    v=${v%%+*}
    case "$v" in
    *-*)
        b=${v%%-*}
        p=${v#*-}
        case "$p" in
        [0-9]*) p="pre$p" ;;
        esac
        v="${b}${p}"
        ;;
    esac
    v=$(printf '%s' "$v" | sed 's/[^A-Za-z0-9._]/_/g')
    [ -n "$v" ] || v=0
    printf '%s' "$v"
}
pkgver=$(arch_version "$version")
command -v makepkg >/dev/null
mkdir -p "$out"
sum() {
    sha256sum "$root/apps/masir-gui/dist/linux-$1/masir-desktop-linux-$version-$1.deb" | cut -d ' ' -f1
}
amd64=$(sum amd64)
arm64=$(sum arm64)
sed -e "s/@PKGVER@/$pkgver/g" \
    -e "s/@VERSION@/$version/g" \
    -e "s/@AMD64_SHA256@/$amd64/g" \
    -e "s/@ARM64_SHA256@/$arm64/g" \
    "$root/packaging/PKGBUILD.in" > "$out/PKGBUILD"
(cd "$out" && makepkg --printsrcinfo > .SRCINFO)

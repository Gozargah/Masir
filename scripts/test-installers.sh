#!/bin/sh
# Runs install.sh, piped to each shell here, against releases made up in a temporary folder,
# with a home of its own. The stub it installs only prints a version. No network.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
case $(uname -s) in
Darwin | Linux | FreeBSD) ;;
*)
	echo "test-installers: install.sh is for Unix, skipped"
	exit 0
	;;
esac
# A root that came through sudo is refused, as the installer should.
if [ "$(id -u)" = 0 ] && [ -n "${SUDO_USER:-}${DOAS_USER:-}" ]; then
	echo "test-installers: run through sudo, skipped"
	exit 0
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/masir-installers.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 130' INT TERM

sum() { # file
	if command -v sha256sum >/dev/null; then sha256sum <"$1"; else shasum -a 256 <"$1"; fi | awk '{print $1}'
}

# The installer sees only what it needs, so that this machine's masir and minisign don't count.
tools=$work/tools
mkdir -p "$tools"
for tool in sh bash dash cat curl tar gzip awk sed head tail grep uname id mktemp mkdir rmdir mv rm \
	chmod ln readlink sysctl sha256sum shasum sha256 perl; do
	found=$(command -v "$tool" 2>/dev/null) || continue
	case $found in
	/*) ln -s "$found" "$tools/$tool" ;;
	esac
done

case $(uname -s) in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) os=freebsd ;;
esac
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
*) arch=arm64 ;;
esac

releases=$work/releases
release() { # version
	dir=$releases/download/v$1
	mkdir -p "$dir" "$work/pack" "$releases/latest/download"
	printf '#!/bin/sh\necho "masir version %s"\n' "$1" >"$work/pack/masir"
	chmod 755 "$work/pack/masir"
	printf 'geoip %s\n' "$1" >"$work/pack/geoip.dat"
	printf 'geosite %s\n' "$1" >"$work/pack/geosite.dat"
	printf '{"version":1,"files":{"geoip.dat":{"size":1,"sha256":"%s"},"geosite.dat":{"size":1,"sha256":"%s"}}}' \
		"$(sum "$work/pack/geoip.dat")" "$(sum "$work/pack/geosite.dat")" >"$work/pack/installed-geo.json"
	: >"$work/pack/LICENSE"
	asset=masir-cli-$os-$1-$arch.tar.gz
	(cd "$work/pack" && tar -czf "$dir/$asset" masir geoip.dat geosite.dat installed-geo.json LICENSE)
	printf '%s  %s\n' "$(sum "$dir/$asset")" "$asset" >"$dir/checksums.txt"
	cp "$dir/checksums.txt" "$releases/latest/download/checksums.txt"
}
release 1.0.0
release 1.1.0

# The script under test, with the packaged app's path moved into the temporary folder.
script=$work/install.sh
sed "s|^packaged=.*|packaged=$work/opt/masir-desktop/bin/masir|" "$root/install.sh" >"$script"

home=$work/home
fresh() {
	rm -rf "$home" "$work/opt"
	mkdir -p "$home"
}

# install [NAME=value ...] [-- version] runs the script piped to $shell.
status=0
install() {
	vars=
	while [ $# -gt 0 ] && [ "$1" != -- ]; do
		vars="$vars $1"
		shift
	done
	[ $# -eq 0 ] || shift
	status=0
	# shellcheck disable=SC2086 # the variables are separate words
	env -i HOME="$home" PATH="$tools" SHELL=/bin/zsh TMPDIR="$work" MASIR_INSTALL_BASE_URL="file://$releases" $vars \
		"$tools/$shell" -s -- "$@" <"$script" >"$work/out" 2>&1 || status=$?
}

failed=
fail() {
	echo "test-installers: $shell: $name: $*" >&2
	sed 's/^/    /' "$work/out" >&2
	failed=1
}
succeeds() { [ "$status" = 0 ] || fail "exit $status"; }
fails() { [ "$status" != 0 ] || fail "should have failed"; }
says() { grep -qF "$1" "$work/out" || fail "doesn't say: $1"; }
version_is() {
	got=$("$home/.local/bin/masir" 2>/dev/null || true)
	[ "$got" = "masir version $1" ] || fail "installed '$got', want $1"
}
blocks() { # file count
	got=$(grep -c '>>> masir command line >>>' "$1" 2>/dev/null || true)
	[ "${got:-0}" = "$2" ] || fail "$1 has ${got:-0} PATH blocks, want $2"
}
nothing_installed() {
	[ ! -e "$home/.local/masir/masir" ] && [ ! -e "$home/.local/bin/masir" ] || fail "something was installed"
}
no_leftovers() {
	left=$(find "$work" -name 'masir-install.*' -o -name '.install.*')
	[ -z "$left" ] || fail "left behind: $left"
}

for shell in sh bash dash; do
	[ -e "$tools/$shell" ] || continue

	name='fresh install, then an update'
	fresh
	install -- v1.0.0
	succeeds
	version_is 1.0.0
	[ -L "$home/.local/bin/masir" ] || fail 'the command is not a link'
	blocks "$home/.zshrc" 1
	says 'minisign isn'
	says 'masir connect'
	install
	succeeds
	version_is 1.1.0
	says 'was updated'
	blocks "$home/.zshrc" 1
	grep -q 'geoip 1.1.0' "$home/.local/masir/geoip.dat" || fail 'the geo data was not updated'
	no_leftovers

	name='own geo data is kept'
	echo mine >"$home/.local/masir/geoip.dat"
	install -- 1.0.0
	succeeds
	version_is 1.0.0
	says 'Kept the geo data'
	grep -q mine "$home/.local/masir/geoip.dat" || fail 'replaced'

	name='a checksum that does not match'
	release 1.2.0
	echo tampered >>"$releases/download/v1.2.0/masir-cli-$os-1.2.0-$arch.tar.gz"
	install
	fails
	says 'checksum mismatch'
	version_is 1.0.0
	fresh
	install
	fails
	nothing_installed
	no_leftovers
	cp "$releases/download/v1.1.0/checksums.txt" "$releases/latest/download/checksums.txt"

	name='no such release, and no version'
	fresh
	install -- v9.9.9
	fails
	says "no release v9.9.9"
	install -- '1.0.0;id'
	fails
	says 'not a version'
	nothing_installed

	name='the PATH block is there already'
	fresh
	printf '# >>> masir command line >>>\n# <<< masir command line <<<\n' >"$home/.zshrc"
	install
	succeeds
	blocks "$home/.zshrc" 1

	name='a line of the person for the folder'
	fresh
	# shellcheck disable=SC2016
	echo 'export PATH="$HOME/.local/bin:$PATH"' >"$home/.zprofile"
	install
	succeeds
	blocks "$home/.zshrc" 0

	name='bash and fish'
	fresh
	install SHELL=/bin/bash
	succeeds
	blocks "$home/.bashrc" 1
	blocks "$home/.profile" 1
	fresh
	install SHELL=/usr/bin/fish
	succeeds
	blocks "$home/.config/fish/conf.d/masir.fish" 1

	name='the folder on the PATH already'
	fresh
	install "PATH=$tools:$home/.local/bin"
	succeeds
	blocks "$home/.zshrc" 0

	name='another folder'
	fresh
	install MASIR_INSTALL="$home/elsewhere"
	succeeds
	version_is 1.1.0
	[ -f "$home/elsewhere/geosite.dat" ] || fail 'not there'
	fresh
	install MASIR_INSTALL="$home/.local/bin"
	succeeds
	version_is 1.1.0
	[ ! -L "$home/.local/bin/masir" ] || fail 'a link to itself'

	name="the desktop app's masir"
	fresh
	mkdir -p "$home/Masir.app/Contents/Resources/bin" "$home/.local/bin"
	printf '#!/bin/sh\necho app\n' >"$home/Masir.app/Contents/Resources/bin/masir"
	chmod 755 "$home/Masir.app/Contents/Resources/bin/masir"
	ln -s "$home/Masir.app/Contents/Resources/bin/masir" "$home/.local/bin/masir"
	install
	succeeds
	says 'desktop app provides masir'
	[ "$(readlink "$home/.local/bin/masir")" = "$home/Masir.app/Contents/Resources/bin/masir" ] || fail 'the link changed'
	[ ! -e "$home/.local/masir" ] || fail 'installed anyway'
	fresh
	mkdir -p "$work/opt/masir-desktop/bin"
	printf '#!/bin/sh\n' >"$work/opt/masir-desktop/bin/masir"
	chmod 755 "$work/opt/masir-desktop/bin/masir"
	install
	succeeds
	says 'desktop app provides masir'
	nothing_installed

	name="a link to an app that is gone"
	fresh
	mkdir -p "$home/.local/bin"
	ln -s "$home/gone/Masir.app/Contents/Resources/bin/masir" "$home/.local/bin/masir"
	install
	succeeds
	version_is 1.1.0

	name='a file of another in the way'
	fresh
	mkdir -p "$home/.local/bin"
	echo theirs >"$home/.local/bin/masir"
	install
	fails
	says "didn't make"
	grep -q theirs "$home/.local/bin/masir" || fail 'replaced'

	name='an unsupported system'
	fresh
	mkdir -p "$work/fake"
	printf '#!/bin/sh\n[ "$1" = -s ] && echo Linux || echo riscv64\n' >"$work/fake/uname"
	chmod 755 "$work/fake/uname"
	install "PATH=$work/fake:$tools"
	fails
	says 'riscv64'
	printf '#!/bin/sh\necho SunOS\n' >"$work/fake/uname"
	install "PATH=$work/fake:$tools"
	fails
	says 'SunOS'
	nothing_installed

	name='Rosetta'
	fresh
	printf '#!/bin/sh\n[ "$1" = -s ] && echo Darwin || echo x86_64\n' >"$work/fake/uname"
	printf '#!/bin/sh\necho 1\n' >"$work/fake/sysctl"
	chmod 755 "$work/fake/sysctl"
	install "PATH=$work/fake:$tools"
	says "darwin-arm64"
	rm -rf "$work/fake"

	name='a missing tool'
	fresh
	mv "$tools/curl" "$work/curl"
	install
	fails
	says 'curl is needed'
	mv "$work/curl" "$tools/curl"

	name='a script cut short'
	fresh
	sed '$d' "$script" >"$work/cut.sh"
	env -i HOME="$home" PATH="$tools" "$tools/$shell" <"$work/cut.sh" >"$work/out" 2>&1 || true
	nothing_installed

	# Signatures, with a key made for the test in place of the project's.
	command -v minisign >/dev/null || continue
	name='signatures'
	minisign=$(command -v minisign)
	ln -sf "$minisign" "$tools/minisign"
	minisign -G -f -W -p "$work/key.pub" -s "$work/key.sec" >/dev/null
	sed "s|^keys=.*|keys='$(tail -n 1 "$work/key.pub")'|" "$script" >"$work/unsigned.sh"
	real=$script
	script=$work/unsigned.sh
	list=$releases/download/v1.1.0/checksums.txt
	fresh
	install
	fails
	says "isn't signed"
	nothing_installed
	minisign -S -s "$work/key.sec" -m "$list" >/dev/null
	install
	succeeds
	says "Verified the release's signature"
	version_is 1.1.0
	echo '# altered' >>"$list"
	fresh
	install
	fails
	says "doesn't match masir's key"
	nothing_installed
	script=$real
	release 1.1.0
	rm -f "$list.minisig" "$tools/minisign"
done

[ -z "$failed" ] || exit 1
echo 'test-installers: ok'

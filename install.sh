#!/bin/sh
# Installs or updates the masir command line for the account that runs it, on macOS, Linux
# and FreeBSD: no sudo, and no system service (that is `masir daemon enable`).
#
#   curl -fsSL <address of this file> | bash
#   curl -fsSL <address of this file> | bash -s -- v1.2.3     a version of your choice
#
#   MASIR_INSTALL   the folder for masir and its geo data (default ~/.local/masir); the
#                   command stays ~/.local/bin/masir
#
# It is plain POSIX sh, so `| sh` works where there is no bash. It runs from the braces on
# the last lines, so a copy of this script that was cut short does nothing.
set -eu

# MASIR_INSTALL_BASE_URL is for the tests of this script, which serve a release of their own.
releases=${MASIR_INSTALL_BASE_URL:-https://github.com/Gozargah/Masir/releases}
# The minisign public keys a release may be signed with (MASIR_UPDATE_PUBKEY), space separated.
keys='RWTZsqFUrG9b8HKgjHcKrTYW7ISgHH8oJT5NeKxSunKPaiRD8M/gT1rI'
# The masir of the desktop app's Linux package.
packaged=/opt/masir-desktop/bin/masir
# The same lines the desktop app writes and removes (apps/masir-gui/clitool_unix.go).
block_start='# >>> masir command line >>>'
block_end='# <<< masir command line <<<'

tmp=
stage=
added=
red='' green='' bold='' dim='' reset=''
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-}" != dumb ]; then
	red=$(printf '\033[31m') green=$(printf '\033[32m') bold=$(printf '\033[1m')
	dim=$(printf '\033[2m') reset=$(printf '\033[0m')
fi

info() { printf '%s%s%s\n' "$dim" "$*" "$reset"; }
warn() { printf '%swarning%s: %s\n' "$red" "$reset" "$*" >&2; }
die() {
	printf '%serror%s: %s\n' "$red" "$reset" "$*" >&2
	exit 1
}
have() { command -v "$1" >/dev/null 2>&1; }

cleanup() {
	[ -z "$tmp" ] || rm -rf "$tmp"
	[ -z "$stage" ] || rm -rf "$stage"
}

# tilde shortens a path under the home directory, for people to read.
tilde() {
	case $1 in
	"$HOME"/*) printf '~%s' "${1#"$HOME"}" ;;
	*) printf '%s' "$1" ;;
	esac
}

detect_platform() {
	kernel=$(uname -s)
	machine=$(uname -m)
	case $kernel in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	FreeBSD) os=freebsd ;;
	MINGW* | MSYS* | CYGWIN*) die "this is Windows: use the PowerShell installer, install.ps1 (see the README)" ;;
	*) die "there's no masir for $kernel, only for macOS, Linux, FreeBSD and Windows" ;;
	esac
	case $machine in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*) die "there's no masir for $kernel on $machine, only for x86-64 and ARM64" ;;
	esac
	# An Intel shell under Rosetta, on an Apple Silicon Mac, gets the native build.
	if [ "$os/$arch" = darwin/amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null)" = 1 ]; then
		arch=arm64
	fi
}

check_tools() {
	for tool in curl tar gzip awk; do
		have "$tool" || die "$tool is needed and isn't installed"
	done
	have sha256sum || have shasum || have sha256 ||
		die "sha256sum, shasum or sha256 is needed to check the download, and none is installed"
}

sha256_of() {
	if have sha256sum; then
		sha256sum <"$1" | awk '{print $1}'
	elif have shasum; then
		shasum -a 256 <"$1" | awk '{print $1}'
	else
		sha256 -q <"$1"
	fi
}

# fetch URL FILE [curl options] returns 44 when there is no such file, 1 for anything else,
# and leaves what curl said in $tmp/curl.log.
fetch() {
	url=$1 out=$2
	shift 2
	status=0
	http=$(curl --fail --location --proto "$proto" --retry 3 --connect-timeout 30 \
		--speed-limit 1 --speed-time 120 "$@" --write-out '%{http_code}' --output "$out" "$url") || status=$?
	[ "$status" -ne 0 ] || return 0
	# 37 is curl's "couldn't read the file", for a file:// address.
	if [ "$http" = 404 ] || [ "$status" -eq 37 ]; then
		return 44
	fi
	return 1
}

# get URL FILE MISSING: a quiet fetch that ends the script when it fails.
get() {
	status=0
	fetch "$1" "$2" --silent --show-error 2>"$tmp/curl.log" || status=$?
	case $status in
	0) ;;
	44) die "$3" ;;
	*)
		cat "$tmp/curl.log" >&2
		die "couldn't download $1"
		;;
	esac
}

# follow resolves the links a path goes through.
follow() {
	path=$1
	hops=0
	while [ -L "$path" ] && [ "$hops" -lt 20 ]; do
		to=$(readlink "$path")
		case $to in
		/*) path=$to ;;
		*) path=${path%/*}/$to ;;
		esac
		hops=$((hops + 1))
	done
	printf '%s\n' "$path"
}

# from_app reports whether a path is a masir the desktop app looks after.
from_app() {
	case $1 in
	"$packaged" | */Masir.app/* | *.app/Contents/Resources/* | */resources/bin/masir | */Resources/bin/masir) return 0 ;;
	/Library/PrivilegedHelperTools/masir/Masir | /usr/local/lib/masir/masir) return 0 ;;
	esac
	return 1
}

# app_command prints the desktop app's masir, when that is the one this account has.
app_command() {
	if [ -e "$link" ]; then
		if from_app "$(follow "$link")"; then
			printf '%s\n' "$link"
			return 0
		fi
		return 1
	fi
	# Without a command of the account's own, and without an earlier install here.
	[ ! -e "$dir/masir" ] || return 1
	found=$(command -v masir 2>/dev/null) || found=
	for candidate in "$found" "$packaged"; do
		if [ -n "$candidate" ] && [ -x "$candidate" ] && from_app "$(follow "$candidate")"; then
			printf '%s\n' "$candidate"
			return 0
		fi
	done
	return 1
}

# sets_path reports whether a shell file already puts ~/.local/bin on the PATH.
sets_path() {
	[ -f "$1" ] || return 1
	grep -qF "$block_start" "$1" && return 0
	awk '{
		line = $0
		sub(/^[ \t]+/, "", line)
		if (line == "" || substr(line, 1, 1) == "#") next
		if (index(line, ".local/bin") && (index(toupper(line), "PATH") || index(line, "fish_add_path"))) found = 1
	} END { exit !found }' "$1"
}

# The block is the desktop app's, byte for byte, so its $HOME and $PATH stay as written.
# shellcheck disable=SC2016
path_block() {
	printf '%s\n' "$block_start"
	if [ "$1" = fish ]; then
		printf '%s\n' 'if not contains $HOME/.local/bin $PATH' \
			'    set -gx PATH $PATH $HOME/.local/bin' \
			'end'
	else
		printf '%s\n' 'case ":$PATH:" in' \
			'  *":$HOME/.local/bin:"*) ;;' \
			'  *) export PATH="$PATH:$HOME/.local/bin" ;;' \
			'esac'
	fi
	printf '%s\n' "$block_end"
}

# write_block FILE [fish] appends the block, unless the file has it or a line of its own.
write_block() {
	! sets_path "$1" || return 0
	if mkdir -p "${1%/*}" 2>/dev/null && {
		if [ -s "$1" ] && [ -n "$(tail -c 1 "$1")" ]; then echo; fi
		path_block "${2:-sh}"
	} 2>/dev/null >>"$1"; then
		added="$added $(tilde "$1")"
	else
		warn "couldn't write $(tilde "$1"): add ~/.local/bin to your PATH there"
	fi
}

# add_to_path does what the desktop app does, in the files of the login shell.
add_to_path() {
	case $shell_name in
	zsh)
		zdot=${ZDOTDIR:-$HOME}
		for file in "$zdot/.zshenv" "$zdot/.zprofile" "$zdot/.zshrc"; do
			! sets_path "$file" || return 0
		done
		write_block "$zdot/.zshrc"
		;;
	bash)
		login=$HOME/.profile
		if [ -f "$HOME/.bash_profile" ]; then
			login=$HOME/.bash_profile
		elif [ -f "$HOME/.bash_login" ]; then
			login=$HOME/.bash_login
		fi
		! sets_path "$login" || return 0
		if sets_path "$HOME/.bashrc" && grep -qF .bashrc "$login" 2>/dev/null; then
			return 0
		fi
		write_block "$HOME/.bashrc"
		write_block "$login"
		;;
	fish)
		for file in "$HOME/.config/fish/config.fish" "$HOME"/.config/fish/conf.d/*.fish; do
			! sets_path "$file" || return 0
		done
		write_block "$HOME/.config/fish/conf.d/masir.fish" fish
		;;
	csh | tcsh) ;; # their syntax is another: the next steps say what to do
	*) write_block "$HOME/.profile" ;;
	esac
}

# geo_unchanged reports whether both geo files in the folder are the ones masir put there
# (installed-geo.json records them). Anything else is the person's own data.
geo_unchanged() {
	for name in geoip.dat geosite.dat; do
		[ -f "$dir/$name" ] && [ -f "$dir/installed-geo.json" ] || return 1
		sum=$(sha256_of "$dir/$name")
		grep -q "\"$name\":{[^}]*\"sha256\":\"$sum\"" "$dir/installed-geo.json" || return 1
	done
}

main() {
	[ $# -le 1 ] || die "only a version can be given, such as v1.2.3"
	requested=${1:-}
	[ "$requested" != latest ] || requested=
	version=${requested#v}
	case $version in
	'') [ -z "$requested" ] || die "not a version: $requested" ;;
	[!0-9]* | *[!A-Za-z0-9.+-]*) die "not a version: $requested (give one such as v1.2.3)" ;;
	esac

	[ -n "${HOME:-}" ] || die "HOME isn't set, so there is nowhere to install to"
	if [ "$(id -u)" = 0 ]; then
		account=${SUDO_USER:-${DOAS_USER:-root}}
		[ "$account" = root ] || die "run this as $account, without sudo or doas: masir is installed for one account"
	fi
	case $releases in
	https://*) proto='=https' ;;
	file://*) proto='=file' ;;
	http://127.0.0.1[:/]* | http://localhost[:/]*) proto='=http' ;;
	*) die "MASIR_INSTALL_BASE_URL has to be an https address" ;;
	esac
	detect_platform
	check_tools

	bin=$HOME/.local/bin
	link=$bin/masir
	dir=${MASIR_INSTALL:-$HOME/.local/masir}
	case $dir in
	/*) ;;
	*) dir=$PWD/$dir ;;
	esac
	dir=${dir%/}

	if app=$(app_command); then
		printf 'The Masir desktop app provides masir (%s), so nothing was installed.\n' "$(tilde "$app")"
		printf 'Update the app to update it. If a terminal can'\''t find masir, open the app once.\n'
		return 0
	fi
	# The command is a link to the folder's masir, unless the folder is the command's own.
	linked=1
	if [ "$dir" = "$bin" ] || { [ -d "$dir" ] && [ -d "$bin" ] && [ "$(cd "$dir" && pwd -P)" = "$(cd "$bin" && pwd -P)" ]; }; then
		linked=
	fi
	if [ -n "$linked" ] && [ -e "$link" ] && [ ! -L "$link" ]; then
		die "$(tilde "$link") is a file this installer didn't make. Move it away and run this again, or update it where it is with MASIR_INSTALL=$bin"
	fi

	trap cleanup EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/masir-install.XXXXXX") || die "couldn't make a temporary folder"

	if [ -z "$version" ]; then
		get "$releases/latest/download/checksums.txt" "$tmp/latest.txt" "no release found at $releases"
		version=$(sed -n "s/^[0-9a-f]*  masir-cli-$os-\(.*\)-$arch\.tar\.gz\$/\1/p" "$tmp/latest.txt" | head -n 1)
		case $version in
		'' | *[!A-Za-z0-9.+-]*) die "the latest release has no masir for $os-$arch" ;;
		esac
	fi
	base=$releases/download/v$version
	asset=masir-cli-$os-$version-$arch.tar.gz
	get "$base/checksums.txt" "$tmp/checksums.txt" "there's no release v$version at $releases"
	want=$(awk -v name="$asset" '$2 == name { print $1; exit }' "$tmp/checksums.txt")
	[ "${#want}" -eq 64 ] || die "release v$version has no $asset"

	signed=
	if have minisign; then
		get "$base/checksums.txt.minisig" "$tmp/checksums.txt.minisig" \
			"release v$version isn't signed (no checksums.txt.minisig): not installing it"
		for key in $keys; do
			if minisign -V -P "$key" -m "$tmp/checksums.txt" -x "$tmp/checksums.txt.minisig" >/dev/null 2>&1; then
				signed=1
				break
			fi
		done
		[ -n "$signed" ] || die "the signature of release v$version doesn't match masir's key: not installing it"
	fi

	printf 'Downloading masir v%s for %s-%s\n' "$version" "$os" "$arch"
	progress='--silent --show-error'
	[ ! -t 2 ] || progress=--progress-bar
	# shellcheck disable=SC2086 # two options in one word
	fetch "$base/$asset" "$tmp/$asset" $progress || die "couldn't download $base/$asset"
	got=$(sha256_of "$tmp/$asset")
	[ "$got" = "$want" ] || die "checksum mismatch for $asset: expected $want, got $got. Nothing was installed"
	if [ -n "$signed" ]; then
		info "Verified the release's signature and the download's SHA-256."
	else
		info "Checked the SHA-256 only, not the release's signature: minisign isn't installed."
	fi

	# Everything is unpacked beside its final place, so that each file is put there whole.
	mkdir -p "$dir" || die "couldn't make $dir"
	stage=$(mktemp -d "$dir/.install.XXXXXX") || die "can't write to $dir"
	# -o: a root that is the person must not take over the owner named in the archive.
	tar -xzof "$tmp/$asset" -C "$stage" || die "couldn't unpack $asset"
	for name in masir geoip.dat geosite.dat; do
		[ -f "$stage/$name" ] || die "$asset has no $name"
	done
	chmod 755 "$stage/masir"
	"$stage/masir" --version </dev/null >/dev/null 2>&1 ||
		die "the downloaded masir doesn't run on this system. Nothing was installed"
	[ ! -d "$dir/masir" ] || die "$dir/masir is a folder"

	keep_geo=
	if { [ -e "$dir/geoip.dat" ] || [ -e "$dir/geosite.dat" ]; } && ! geo_unchanged; then
		keep_geo=1
	fi
	replaced=
	[ ! -e "$dir/masir" ] || replaced=1
	# masir goes last: it is what says the install is there.
	for name in LICENSE THIRD_PARTY_NOTICES.txt geoip.dat geosite.dat installed-geo.json masir; do
		[ -f "$stage/$name" ] || continue
		if [ -n "$keep_geo" ]; then
			case $name in
			geoip.dat | geosite.dat) [ ! -e "$dir/$name" ] || continue ;;
			installed-geo.json) continue ;;
			esac
		fi
		mv -f "$stage/$name" "$dir/$name" || die "couldn't put $name into $dir"
	done
	[ -z "$keep_geo" ] || info "Kept the geo data in $(tilde "$dir"): it isn't what masir installed."

	if [ -n "$linked" ]; then
		mkdir -p "$bin" || die "couldn't make $bin"
		before=
		[ ! -L "$link" ] || before=$(readlink "$link")
		if [ "$before" != "$dir/masir" ]; then
			ln -sfn "$dir/masir" "$link" || die "couldn't link $link"
			[ -z "$before" ] || info "$(tilde "$link") pointed at $(tilde "$before") until now."
		fi
	fi

	command_file=$link
	[ -n "$linked" ] || command_file=$dir/masir
	verb=installed
	[ -z "$replaced" ] || verb=updated
	printf '%smasir v%s was %s%s: %s%s%s\n' "$green" "$version" "$verb" "$reset" "$bold" "$(tilde "$command_file")" "$reset"

	shell_name=${SHELL:-}
	if [ -z "$shell_name" ]; then
		shell_name=sh
		[ "$os" != darwin ] || shell_name=zsh
	fi
	shell_name=${shell_name##*/}
	on_path=
	case ":$PATH:" in
	*":$bin:"*) on_path=1 ;;
	*) add_to_path ;;
	esac
	[ -z "$added" ] || info "Added ~/.local/bin to your PATH in$added"

	hash -r
	other=$(command -v masir 2>/dev/null) || other=
	if [ -n "$other" ] && [ "$other" != "$link" ] && [ "$(follow "$other")" != "$dir/masir" ]; then
		warn "another masir comes first on your PATH: $other"
	fi
	# The service runs a copy of its own, which this didn't touch.
	for definition in /Library/LaunchDaemons/com.masir.masird.plist /etc/systemd/system/masird.service \
		/etc/init.d/masird /usr/local/etc/rc.d/masird; do
		if [ -e "$definition" ] && [ -z "$requested" ]; then
			info "The background service has its own copy: \`masir update\` brings it up to date."
			break
		fi
	done

	printf '\n'
	if [ -z "$on_path" ]; then
		printf 'To find masir in this terminal, run this (or open a new one):\n\n'
		# The line is for the person's shell to expand.
		# shellcheck disable=SC2016
		case $shell_name in
		fish) printf '  %sset -gx PATH $PATH $HOME/.local/bin%s\n\n' "$bold" "$reset" ;;
		csh | tcsh) printf '  %sset path = ($path $HOME/.local/bin)%s\n\n' "$bold" "$reset" ;;
		*) printf '  %sexport PATH="$PATH:$HOME/.local/bin"%s\n\n' "$bold" "$reset" ;;
		esac
		printf 'Then:\n\n'
	else
		printf 'Next:\n\n'
	fi
	printf '  %smasir sub add <url>%s   add your subscription\n' "$bold" "$reset"
	printf '  %smasir connect%s         turn masir on\n' "$bold" "$reset"
	printf '  %smasir --help%s          everything else\n' "$bold" "$reset"
}

{
	main "$@"
	exit 0
}

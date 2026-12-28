#!/bin/sh
# Run a command with the pinned Xray source patched, in a private workspace.
# Like the MyGo build, patch a downloaded copy, never the module cache. Unlike
# temporary go.mod edits, the workspace also permits independent concurrent runs.
# The patched copy is kept for later runs; the workspace is removed.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
[ "$#" -gt 0 ] || { echo 'usage: with-xray.sh command [args...]' >&2; exit 2; }
if [ -n "${MASIR_XRAY_SOURCE:-}" ] && [ -f "$MASIR_XRAY_SOURCE/go.mod" ]; then
 exec "$@"
fi
# Keep preparation and standalone dependency tests on the repository toolchain.
GOTOOLCHAIN=${GOTOOLCHAIN:-$(cd "$root" && go env GOVERSION)+auto}
export GOTOOLCHAIN
# This run's own directory: its go.work, and the staging area for a new source copy.
# The process id in the name lets a later run remove what a killed one left behind.
work=$(mktemp -d "$root/.xray-patched.run.$$.XXXXXX")
# Prepared copies are read-only, and rm needs to write to the directories it empties.
# Another run may be removing the same leftovers, so a failure is not this run's problem.
discard() {
 chmod -R u+w "$1" 2>/dev/null || true
 rm -rf "$1" 2>/dev/null || true
}
cleanup() { discard "$work"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
# The source path is part of Go's build and test cache keys, so runs share one copy, named
# after everything that decides its content.
# Resolve the repository's pinned version, without an inherited workspace override.
xray_version=$(cd "$root/libs/masir-daemon" && GOWORK=off go list -m -f '{{.Version}}' github.com/xtls/xray-core)
[ -n "$xray_version" ] || { echo 'with-xray: cannot find the pinned Xray version' >&2; exit 1; }
key=$({
 printf '%s\n' "$xray_version"
 for file in "$root/scripts/with-xray.sh" "$root"/patches/xray-*.patch; do
  printf '%s\n' "$(basename "$file")"
  cat "$file"
 done
} | git hash-object --stdin | cut -c 1-16)
[ "${#key}" = 16 ] || { echo 'with-xray: cannot hash the Xray patches' >&2; exit 1; }
copy=".xray-patched.$key"
# Claim the copy before looking for it, so that a concurrent run doesn't prune it.
printf '%s\n' "$copy" > "$work/copy"
if [ ! -d "$root/$copy/module" ]; then
 xray_dir=$(cd "$root/libs/masir-daemon" && GOWORK=off go mod download github.com/xtls/xray-core && GOWORK=off go list -m -f '{{.Dir}}' github.com/xtls/xray-core)
 [ -d "$xray_dir" ] || { echo 'with-xray: cannot find Xray source' >&2; exit 1; }
 staged="$(basename "$work")/staged.$$"
 mkdir "$root/$staged"
 cp -R "$xray_dir" "$root/$staged/module"
 chmod -R u+w "$root/$staged/module"
 for patch in "$root"/patches/xray-*.patch; do
  (cd "$root" && git apply --directory="$staged/module" --whitespace=nowarn "$patch") || {
   echo "with-xray: $(basename "$patch") does not apply to the pinned Xray version" >&2
   exit 1
  }
 done
 [ -f "$root/$staged/module/transport/internet/finalmask/xicmp/client_control_test.go" ] || {
  echo 'with-xray: XICMP patch was not applied' >&2
  exit 1
 }
 # Later runs trust the copy, so nothing may edit it, as in the module cache.
 chmod -R a-w "$root/$staged/module"
 # The rename publishes a complete copy or nothing. When a concurrent run was first, mv
 # puts this one inside that directory, beside its module, and it is dropped again.
 mv "$root/$staged" "$root/$copy" 2>/dev/null || true
 if [ -d "$root/$copy/staged.$$" ]; then discard "$root/$copy/staged.$$"; fi
 # A rename can fail, as on Windows while a scanner reads the files: use the staged copy.
 [ -d "$root/$copy/module" ] || copy=$staged
fi
# Remove what killed runs left, then the copies no running command uses. A copy is moved
# away first: a removal cut short must not leave part of one under a name a run would trust.
for old in "$root"/.xray-patched.run.*; do
 pid=${old##*/.xray-patched.run.}
 kill -0 "${pid%%.*}" 2>/dev/null || discard "$old"
done
for old in "$root"/.xray-patched.*; do
 case "${old##*/}" in "$copy" | .xray-patched.run.*) continue ;; esac
 cat "$root"/.xray-patched.run.*/copy 2>/dev/null | grep -Fqx "${old##*/}" && continue
 mv "$old" "$work/pruned" 2>/dev/null || true
 discard "$work/pruned"
done
# Go emits native paths here, including on Windows under Git Bash.
(cd "$work" && GOWORK=off go work init "$root/apps/masir" "$root/apps/masir-gui" "$root/libs/masir-core" "$root/libs/masir-daemon" "$root/libs/masir-proto")
GOWORK=$(cd "$work" && GOWORK=auto go env GOWORK)
# MSYS dirname needs slash separators even when Go reports native Windows paths.
if [ "$(go env GOHOSTOS)" = windows ]; then
 GOWORK=$(printf '%s' "$GOWORK" | tr '\\' '/')
fi
export GOWORK
native_root=$(dirname "$(dirname "$GOWORK")")
MASIR_XRAY_SOURCE="$native_root/$copy/module"
go work edit -replace="github.com/xtls/xray-core=$MASIR_XRAY_SOURCE"
export MASIR_XRAY_SOURCE
"$@"

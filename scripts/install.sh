#!/bin/sh
set -eu

REPOSITORY=liyw0205/fls-go
action=install
version=latest
data_dir=
confirmed=false
work=

fail() { printf '%s\n' "fls-go: $*" >&2; exit 1; }
usage() {
  printf '%s\n' 'Usage: sh install.sh [install|update|uninstall] [--version vVERSION|latest] [--data-dir ABSOLUTE_PATH] [--yes]' \
    'Linux amd64/arm64 user installation only. Services stay stopped and data is retained.' \
    'Stop fls-go before updating or uninstalling. --yes is required for these actions.' \
    'latest includes prereleases. Use --version to select a specific release.'
}
cleanup() { if [ -n "$work" ]; then rm -rf -- "$work"; fi; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [ "$#" -gt 0 ]; then
  case "$1" in install|update|uninstall) action=$1; shift ;; esac
fi
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version) [ "$#" -ge 2 ] || fail 'Missing --version value'; version=$2; shift 2 ;;
    --data-dir) [ "$#" -ge 2 ] || fail 'Missing --data-dir value'; data_dir=$2; shift 2 ;;
    --yes) confirmed=true; shift ;;
    --help|-h) usage; exit 0 ;;
    *) usage >&2; fail "Unknown argument: $1" ;;
  esac
done
[ "$action" = install ] || [ "$confirmed" = true ] || fail 'Use --yes to confirm update/uninstall; stop the service first'
case "$data_dir" in ''|/*) ;; *) fail '--data-dir must be an absolute path' ;; esac
[ -n "${HOME:-}" ] || fail 'HOME is not set'
case "$HOME" in /*) ;; *) fail 'HOME must be an absolute path' ;; esac
[ "$(uname -s)" = Linux ] || fail 'This script supports Linux only; use the Windows release manager on Windows'
if [ "$(uname -o 2>/dev/null || true)" = Android ]; then
  fail 'Android/Termux native packages are not available; Linux packages cannot run as Android native binaries'
fi
case "$(uname -m)" in
  x86_64|amd64) target=linux_amd64 ;;
  aarch64|arm64) target=linux_arm64 ;;
  *) fail 'Unsupported CPU; Linux amd64 and arm64 are available' ;;
esac
work=$(mktemp -d "${TMPDIR:-/tmp}/fls-go-install.XXXXXXXX") || fail 'Cannot create a private temporary directory'
chmod 700 "$work"
work=$(cd "$work" && pwd -P)
cd "$work"

if [ "$action" = uninstall ]; then
  manager=$HOME/.local/bin/fls-goctl
  [ -x "$manager" ] || fail 'Installed fls-goctl was not found'
  set -- uninstall --user --no-start --yes --json
  if [ -n "$data_dir" ]; then set -- "$@" --data-dir "$data_dir"; fi
  "$manager" "$@"
  exit 0
fi

for program in curl sha256sum tar awk; do command -v "$program" >/dev/null 2>&1 || fail "Required command is missing: $program"; done
download() {
  curl --fail --show-error --silent --location --proto '=https' --proto-redir '=https' \
    --connect-timeout 15 --max-time 180 --retry 2 --output "$2" "$1"
}
if [ "$version" = latest ]; then
  command -v jq >/dev/null 2>&1 || fail 'jq is required for latest; alternatively supply --version vVERSION'
  download "https://api.github.com/repos/$REPOSITORY/releases?per_page=1" "$work/release.json"
  version=$(jq -er '.[0] | select(.draft == false) | .tag_name | select(type == "string")' "$work/release.json") || fail 'No public release was found'
fi
case "$version" in v*) version=${version#v} ;; esac
printf '%s\n' "$version" | LC_ALL=C awk '
  /^[0-9]+\.[0-9]+\.[0-9]+(-[a-z][a-z0-9]*\.[0-9]+)?$/ { valid=1 }
  END { exit !(NR == 1 && valid) }
' || fail 'Invalid version; expected vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-dev.NUMBER'
archive=fls-go_${version}_${target}.tar.gz
base=https://github.com/$REPOSITORY/releases/download/v$version
download "$base/$archive" "$work/$archive"
download "$base/SHA256SUMS" "$work/SHA256SUMS"
expected=$(LC_ALL=C awk -v name="$archive" '
  { sub(/\r$/, ""); if ($2 == name) { count++; if (NF == 2 && length($1) == 64 && $1 !~ /[^0-9a-f]/) hash=$1 } }
  END { if (count != 1 || hash == "") exit 1; print hash }
' "$work/SHA256SUMS") || fail 'SHA256SUMS must contain exactly one valid checksum for this archive'
actual=$(sha256sum "$work/$archive")
[ "${actual%% *}" = "$expected" ] || fail 'Archive SHA256 mismatch; nothing was installed'

# Extract only the manager into the private directory; it validates the full archive.
member=fls-go_${version}_${target}/fls-goctl
tar -xzf "$work/$archive" --no-same-owner --no-same-permissions -C "$work" -- "$member"
manager=$work/$member
[ -f "$manager" ] && [ ! -L "$manager" ] || fail 'The release manager must be a regular file'
chmod 700 "$manager"
set -- "$action" --user --archive "$work/$archive" --checksums "$work/SHA256SUMS" --no-start --json
if [ "$confirmed" = true ]; then set -- "$@" --yes; fi
if [ -n "$data_dir" ]; then set -- "$@" --data-dir "$data_dir"; fi
"$manager" "$@"
printf '%s\n' 'Service remains stopped. Start with: "$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700'

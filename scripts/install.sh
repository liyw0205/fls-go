#!/bin/sh
set -eu
umask 077

REPOSITORY=liyw0205/fls-go
action=install
version=latest
data_dir=
confirmed=false
work=
termux=false
path_profile=false
termux_prefix=${TERMUX_PREFIX:-${PREFIX:-}}
termux_home=${TERMUX_HOME:-${HOME:-}}
[ -z "${TERMUX_HOME:-}" ] || export HOME=$TERMUX_HOME
[ -z "$termux_prefix" ] || export PREFIX=$termux_prefix

fail() { printf '%s\n' "fls-go: $*" >&2; exit 1; }
usage() {
  printf '%s\n' 'Usage: sh install.sh [install|update|uninstall] [--version vVERSION|latest] [--data-dir ABSOLUTE_PATH] [--yes]' \
    'Linux amd64/arm64 and native Termux arm64. Binary: fls-go; default data: $HOME/fls-data.' \
    'Missing curl, tar, gzip, sha256sum, awk and jq are installed with the system package manager.' \
    'Services stay stopped and existing installation paths/data are retained.' \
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
[ -n "$termux_home" ] || termux_home=$HOME
case "$termux_home" in /*) ;; *) fail 'TERMUX_HOME must be an absolute path' ;; esac
[ "$(uname -s)" = Linux ] || fail 'This script supports Linux and Termux; use the release manager on Windows'
environment_os=$(uname -o 2>/dev/null || true)
if [ "$environment_os" = Android ] || { [ -z "$environment_os" ] && [ -n "${TERMUX_VERSION:-}" ]; }; then
  termux=true
  case "$termux_prefix" in /*) ;; *) fail 'Termux requires an absolute TERMUX_PREFIX or PREFIX' ;; esac
  [ -d "$termux_prefix/bin" ] && [ -w "$termux_prefix/bin" ] || fail 'Termux PREFIX/bin is not writable'
fi
case "$(uname -m)" in
  x86_64|amd64) [ "$termux" = false ] || fail 'Only Termux arm64 is available'; target=linux_amd64 ;;
  aarch64|arm64) target=linux_arm64; if [ "$termux" = true ]; then target=termux_arm64; fi ;;
  *) fail 'Unsupported CPU; Linux amd64/arm64 and Termux arm64 are available' ;;
esac

as_root() {
  if [ "$(id -u)" = 0 ]; then "$@"
  elif command -v sudo >/dev/null 2>&1; then sudo "$@"
  else fail 'Installing missing dependencies requires root or sudo'; fi
}
ensure_dependencies() {
  packages=
  for program in curl tar gzip sha256sum awk jq; do
    if ! command -v "$program" >/dev/null 2>&1; then
      case "$program" in
        curl) package='curl ca-certificates' ;;
        sha256sum) package=coreutils ;;
        awk) package=gawk ;;
        *) package=$program ;;
      esac
      packages="$packages $package"
    fi
  done
  if [ -n "$packages" ]; then
    printf '%s\n' "Installing missing dependencies:$packages" >&2
    # Package names are fixed above, never supplied by the caller.
    set -f
    set -- $packages
    set +f
    if [ "$termux" = true ]; then
      command -v pkg >/dev/null 2>&1 || fail 'Termux pkg was not found'
      pkg install -y "$@" || fail 'Termux dependency installation failed'
    elif command -v apt-get >/dev/null 2>&1; then
      as_root apt-get update || fail 'apt package index refresh failed'
      as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y "$@" || fail 'apt dependency installation failed'
    elif command -v dnf >/dev/null 2>&1; then
      as_root dnf install -y "$@" || fail 'dnf dependency installation failed'
    elif command -v yum >/dev/null 2>&1; then
      as_root yum install -y "$@" || fail 'yum dependency installation failed'
    elif command -v apk >/dev/null 2>&1; then
      as_root apk add --no-cache "$@" || fail 'apk dependency installation failed'
    elif command -v pacman >/dev/null 2>&1; then
      as_root pacman -S --needed --noconfirm "$@" || fail 'pacman dependency installation failed'
    elif command -v zypper >/dev/null 2>&1; then
      as_root zypper --non-interactive install "$@" || fail 'zypper dependency installation failed'
    else fail "No supported package manager; install these packages manually:$packages"; fi
  fi
  for program in curl tar gzip sha256sum awk jq; do
    command -v "$program" >/dev/null 2>&1 || fail "Dependency installation did not provide $program"
  done
}

installation_root=$HOME/.local/lib/fls-go
select_bin() {
  if [ -e "$installation_root" ]; then
    bin_dir=$(jq -er '.bin_dir | select(type == "string" and startswith("/"))' "$installation_root/installation.json") || fail 'Invalid existing installation state'
    [ -z "${FLS_GO_BIN_DIR:-}" ] || [ "$FLS_GO_BIN_DIR" = "$bin_dir" ] || fail 'FLS_GO_BIN_DIR differs from the installed bin_dir'
  elif [ -n "${FLS_GO_BIN_DIR:-}" ]; then
    bin_dir=$FLS_GO_BIN_DIR
  elif [ "$termux" = true ]; then
    bin_dir=$PREFIX/bin
  else
    bin_dir=
    if [ "$(id -u)" = 0 ] && [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then bin_dir=/usr/local/bin; fi
    if [ -z "$bin_dir" ]; then
      remaining=${PATH:-}
      while [ -n "$remaining" ]; do
        entry=${remaining%%:*}
        case "$remaining" in *:*) remaining=${remaining#*:} ;; *) remaining= ;; esac
        case "$entry" in "$HOME"/*)
          if [ -d "$entry" ] && [ -w "$entry" ]; then bin_dir=$entry; break; fi ;;
        esac
      done
    fi
    if [ -z "$bin_dir" ]; then bin_dir=$HOME/.local/bin; fi
  fi
  case "$bin_dir" in /*) ;; *) fail 'Binary directory must be absolute' ;; esac
  case "$bin_dir" in *'
'*) fail 'Binary directory must not contain a newline' ;; esac
  case "$bin_dir" in *:*) fail 'Binary directory must not contain a PATH separator' ;; esac
  case ":${PATH:-}:" in *:"$bin_dir":*) ;; *) path_profile=true ;; esac
  if [ "$path_profile" = true ]; then
    for profile in "$HOME/.profile" "$HOME/.bashrc" "$HOME/.zshrc" "$HOME/.bash_profile" "$HOME/.bash_login"; do
      [ ! -L "$profile" ] || fail "Refusing to change linked shell profile: $profile"
      if [ -e "$profile" ]; then
        [ -f "$profile" ] && [ -w "$profile" ] || fail "Shell profile is not a writable regular file: $profile"
      fi
    done
  fi
  FLS_GO_BIN_DIR=$bin_dir
  export FLS_GO_BIN_DIR
}
shell_quote() {
  rest=$1
  printf "'"
  while :; do
    case "$rest" in *"'"*)
      printf "%s'\\\\''" "${rest%%\'*}"
      rest=${rest#*\'} ;;
      *) printf "%s'" "$rest"; break ;;
    esac
  done
}
configure_path() {
  [ "$path_profile" = true ] || return 0
  if [ "$bin_dir" = "$HOME/.local/bin" ]; then
    path_value='$HOME/.local/bin'
    path_statement='case ":$PATH:" in *":$HOME/.local/bin:"*) ;; *) export PATH="$HOME/.local/bin:$PATH" ;; esac'
  elif [ "$bin_dir" = /usr/local/bin ]; then
    path_value=/usr/local/bin
    path_statement='case ":$PATH:" in *":/usr/local/bin:"*) ;; *) export PATH="/usr/local/bin:$PATH" ;; esac'
  else
    path_value=$(shell_quote "$bin_dir")
    path_statement='case ":$PATH:" in *":"'"$path_value"'":"*) ;; *) export PATH='"$path_value"':"$PATH" ;; esac'
  fi
  set -- "$HOME/.profile" "$HOME/.bashrc" "$HOME/.zshrc"
  if [ -f "$HOME/.bash_profile" ]; then set -- "$@" "$HOME/.bash_profile"
  elif [ -f "$HOME/.bash_login" ]; then set -- "$@" "$HOME/.bash_login"; fi
  for profile in "$@"; do
    [ ! -L "$profile" ] || fail "Refusing to change linked shell profile: $profile"
    found=false
    if [ -f "$profile" ]; then
      while IFS= read -r line || [ -n "$line" ]; do
        if [ "$line" = "# fls-go PATH: $path_value" ]; then found=true; break; fi
      done < "$profile"
    fi
    if [ "$found" = false ]; then
      printf '\n# fls-go PATH: %s\n%s\n' "$path_value" "$path_statement" >> "$profile"
    fi
  done
  printf '%s\n' 'PATH configured for new shells. In this shell run:' "export PATH=$(shell_quote "$bin_dir"):\"\$PATH\""
}

if [ "$action" != uninstall ]; then ensure_dependencies; select_bin; fi
work=$(mktemp -d "${TMPDIR:-/tmp}/fls-go-install.XXXXXXXX") || fail 'Cannot create a private temporary directory'
chmod 700 "$work"
work=$(cd "$work" && pwd -P)
cd "$work"

if [ "$action" = uninstall ]; then
  manager=$installation_root/current/fls-goctl
  if [ ! -x "$manager" ]; then
    if [ "$termux" = true ]; then manager=$PREFIX/bin/fls-goctl; else manager=$HOME/.local/bin/fls-goctl; fi
  fi
  [ -x "$manager" ] || fail 'Installed fls-goctl was not found'
  set -- uninstall --user --no-start --yes --json
  if [ -n "$data_dir" ]; then set -- "$@" --data-dir "$data_dir"; fi
  "$manager" "$@"
  exit 0
fi

download() {
  curl --fail --show-error --silent --location --proto '=https' --proto-redir '=https' \
    --connect-timeout 15 --max-time 180 --retry 2 --output "$2" "$1"
}
if [ "$version" = latest ]; then
  download "https://api.github.com/repos/$REPOSITORY/releases?per_page=100" "$work/release.json"
  version=$(jq -er '[.[] | select(.draft == false)][0].tag_name | select(type == "string")' "$work/release.json") || fail 'No public release was found'
fi
case "$version" in v*) version=${version#v} ;; esac
printf '%s\n' "$version" | LC_ALL=C awk '
  /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(dev|rc)\.[1-9][0-9]*)?$/ { valid=1 }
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
tar -xzf "$work/$archive" --no-same-owner -C "$work" -- "$member"
manager=$work/$member
[ -f "$manager" ] && [ ! -L "$manager" ] || fail 'The release manager must be a regular file'
chmod 700 "$manager"
set -- "$action" --user --archive "$work/$archive" --checksums "$work/SHA256SUMS" --no-start --json
if [ "$confirmed" = true ]; then set -- "$@" --yes; fi
if [ -n "$data_dir" ]; then set -- "$@" --data-dir "$data_dir"; fi
"$manager" "$@"
configure_path
printf '%s\n' 'Service remains stopped. Start with: fls-go serve --listen 127.0.0.1:5700' "Binary: $bin_dir/fls-go" 'New installations use $HOME/fls-data; updates retain the recorded data directory.'

#!/bin/sh
set -eu
umask 077

REPOSITORY=liyw0205/fls-go
action=install
version=latest
data_dir=
confirmed=false
start_mode=auto
variant=
listen_override=
listen_given=false
local_only=false
work=
rollback_dir=
rollback_pending=false
termux=false
path_profile=false
termux_prefix=${TERMUX_PREFIX:-${PREFIX:-}}
termux_home=${TERMUX_HOME:-${HOME:-}}
[ -z "${TERMUX_HOME:-}" ] || export HOME=$TERMUX_HOME
[ -z "$termux_prefix" ] || export PREFIX=$termux_prefix

fail() { printf '%s\n' "fls-go: $*" >&2; exit 1; }
usage() {
  printf '%s\n' 'Usage: sh install.sh [install|update|uninstall] [--version vVERSION|latest] [--variant full|lite]' \
    '       [--data-dir ABSOLUTE_PATH] [--local | --listen HOST:PORT] [--start | --no-start] [--yes]' \
    'Linux amd64/arm64 and native Termux arm64. Default data: $HOME/fls-data.' \
    'New installs listen on all IPv4 interfaces. Use --local to limit access to this device.' \
    'Root with systemd starts new installs automatically. Elsewhere, use --start or run the printed command.' \
    'Update keeps the installed variant and prior service settings. Update/uninstall require --yes and keep data.' \
    'latest selects a stable release. Select a prerelease by its exact version.'
}
cleanup() {
  status=$?
  trap - EXIT INT TERM
  if [ "$rollback_pending" = true ]; then rollback || printf '%s\n' "Automatic recovery could not finish. Recovery files, if any: $rollback_dir" >&2; fi
  if [ "$rollback_pending" = false ] && [ -n "$rollback_dir" ]; then rm -rf -- "$rollback_dir"; fi
  if [ -n "$work" ]; then rm -rf -- "$work"; fi
  exit "$status"
}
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
    --listen) [ "$#" -ge 2 ] || fail 'Missing --listen value'; listen_override=$2; listen_given=true; shift 2 ;;
    --local) local_only=true; shift ;;
    --start) [ "$start_mode" != no ] || fail 'Choose --start or --no-start'; start_mode=yes; shift ;;
    --no-start) [ "$start_mode" != yes ] || fail 'Choose --start or --no-start'; start_mode=no; shift ;;
    --variant) [ "$#" -ge 2 ] || fail 'Missing --variant value'; variant=$2; shift 2 ;;
    --help|-h) usage; exit 0 ;;
    *) usage >&2; fail "Unknown argument: $1" ;;
  esac
done
case "$variant" in ''|full|lite) ;; *) fail 'Invalid variant; expected full or lite' ;; esac
[ "$action" = install ] || [ "$confirmed" = true ] || fail 'Use --yes to confirm update or uninstall'
[ "$local_only" = false ] || [ "$listen_given" = false ] || fail 'Choose --local or --listen'
if [ "$action" = uninstall ]; then
  [ "$local_only" = false ] && [ "$listen_given" = false ] && [ "$start_mode" != yes ] || fail 'Uninstall does not accept listen or start options'
fi
case "$data_dir" in ''|/*) ;; *) fail '--data-dir must be an absolute path' ;; esac
[ -n "${HOME:-}" ] || fail 'HOME is not set'
case "$HOME" in /*) ;; *) fail 'HOME must be an absolute path' ;; esac
valid_address() {
  case "$1" in *:*) ;; *) return 1 ;; esac
  host=${1%:*}; port=${1##*:}
  case "$host" in
    \[*\]) ipv6=${host#\[}; ipv6=${ipv6%\]}; case "$ipv6" in *:*) ;; *) return 1 ;; esac
          case "$ipv6" in *[!A-Za-z0-9.:_%~-]*) return 1 ;; esac ;;
    *[!A-Za-z0-9._-]*) return 1 ;;
  esac
  case "$port" in ''|*[!0-9]*) return 1 ;; esac
  [ "${#port}" -le 5 ] && [ "$port" -gt 0 ] && [ "$port" -le 65535 ]
}
if [ "$listen_given" = true ]; then valid_address "$listen_override" || fail '--listen must be HOST:PORT with port 1–65535'; fi
[ -n "$termux_home" ] || termux_home=$HOME
case "$termux_home" in /*) ;; *) fail 'TERMUX_HOME must be an absolute path' ;; esac
[ "$(uname -s)" = Linux ] || fail 'This script supports Linux and Termux only'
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
  programs='awk jq flock'
  if [ "$action" != uninstall ]; then programs="$programs curl sha256sum"; fi
  if [ "$action" != uninstall ] && [ "$variant" = full ]; then programs="$programs tar gzip"; fi
  for program in $programs; do
    if ! command -v "$program" >/dev/null 2>&1; then
      case "$program" in
        curl) package='curl ca-certificates' ;;
        sha256sum) package=coreutils ;;
        awk) package=gawk ;;
        flock) package=util-linux ;;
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
  for program in $programs; do
    command -v "$program" >/dev/null 2>&1 || fail "Dependency installation did not provide $program"
  done
}

installation_root=$HOME/.local/lib/fls-go
select_bin() {
  if [ -n "$state_file" ]; then
    bin_dir=$(jq -er '.bin_dir | select(type == "string" and startswith("/"))' "$state_file") || fail 'Invalid existing installation state'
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

systemd_system_available() {
  [ "$termux" = false ] || return 1
  [ -d "$systemd_runtime_dir" ] || return 1
  command -v systemctl >/dev/null 2>&1 || return 1
  [ "$(id -u)" = 0 ]
}
unit_dir=${FLS_GO_SYSTEMD_DIR:-/etc/systemd/system}
unit_file=$unit_dir/fls-go.service
systemd_runtime_dir=${FLS_GO_SYSTEMD_RUNTIME_DIR:-/run/systemd/system}

unit_quote() {
  printf '%s\n' "$1" | awk '{ gsub(/"/,"\\&"); gsub(/%/,"%%"); printf "\"%s\"",$0 }'
}
write_unit() {
  mkdir -p "$unit_dir"
  unit_tmp=$(mktemp "$unit_dir/.fls-go-service.XXXXXXXX")
  launch_args=
  [ "$reads_config" = true ] || launch_args=" --listen $listen_addr"
  cat > "$unit_tmp" <<UNIT
[Unit]
Description=FLS Go Panel
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
UMask=0077
WorkingDirectory=$(printf '%s' "$installation_root" | awk '{ gsub(/%/,"%%"); printf "%s",$0 }')
Environment=$(unit_quote "HOME=$HOME")
Environment=FLS_GO_SERVICE_MODE=systemd
ExecStart=$(unit_quote "$installed") serve --data-dir $(unit_quote "$resolved_data")$launch_args
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
UNIT
  chmod 644 "$unit_tmp"
  mv -f -- "$unit_tmp" "$unit_file"
  unit_created=true
  systemctl daemon-reload && systemctl enable fls-go.service
}

property() { systemctl show --property="$1" --value fls-go.service 2>/dev/null || :; }
systemd_show_escape() {
  printf '%s' "$1" | LC_ALL=C awk '{
    for (i=1; i<=length($0); i++) {
      c=substr($0,i,1)
      if (c==" ") printf "\\x20"
      else if (c=="\\") printf "\\x5c"
      else if (c=="\t") printf "\\x09"
      else if (c==";") printf "\\x3b"
      else if (c=="{") printf "\\x7b"
      else if (c=="}") printf "\\x7d"
      else if (c=="\"") printf "\\x22"
      else printf "%s", c
    }
  }'
}
verified_unit_command() {
  expected_path=$(systemd_show_escape "$installed")
  expected_data=$(systemd_show_escape "$resolved_data")
  printf '%s\n' "$unit_exec" | RAW_PATH="$installed" RAW_DATA="$resolved_data" EXPECTED_PATH="$expected_path" EXPECTED_DATA="$expected_data" awk '
    function matches(path,data, rest) {
      if (got_path != path || index(got_argv,path " serve ") != 1) return 0
      rest=substr(got_argv,length(path)+8)
      # Accept both orders used by historical installers and listen drop-ins.
      sub(/^--?listen[= ]+[][A-Za-z0-9.:_%~-]+ /,"",rest)
      sub(/ --?listen[= ]+[][A-Za-z0-9.:_%~-]+$/,"",rest)
      sub(/^--local /,"",rest); sub(/ --local$/,"",rest)
      return rest=="--data-dir " data || rest=="--data-dir=" data
    }
    { line=$0; sub(/^\{ /,"",line); sub(/ \}$/,"",line); n=split(line, fields, / ; /)
      for(i=1;i<=n;i++) {
        if (fields[i] ~ /^path=/) { sub(/^path=/,"",fields[i]); got_path=fields[i] }
        if (fields[i] ~ /^argv\[\]=/) { sub(/^argv\[\]=/,"",fields[i]); got_argv=fields[i] }
      }
    }
    END { exit !(NR==1 && (matches(ENVIRON["EXPECTED_PATH"], ENVIRON["EXPECTED_DATA"]) || matches(ENVIRON["RAW_PATH"], ENVIRON["RAW_DATA"]))) }'
}
arg_listen() {
  awk 'match($0, /[[:space:]]--?listen[=[:space:]]+"?[][A-Za-z0-9.:_%~-]+/) {
    a=substr($0,RSTART,RLENGTH); sub(/^[[:space:]]--?listen[=[:space:]]+"?/, "", a); print a; exit }'
}
systemd_address() {
  # The running process includes effective drop-ins and EnvironmentFile.
  pid=$(property MainPID)
  case "$pid" in ''|*[!0-9]*|0) ;; *)
    if [ -r "/proc/$pid/cmdline" ]; then
      address=$(tr '\000' '\n' < "/proc/$pid/cmdline" | awk '
        want { value=$0; want=0; next } $0=="--listen" || $0=="-listen" { want=1; next }
        /^--?listen=/ { sub(/^--?listen=/,"",$0); value=$0 } END { print value }')
      if [ -n "$address" ]; then printf '%s\n' "$address"; return; fi
    fi
    if [ -r "/proc/$pid/environ" ]; then
      address=$(tr '\000' '\n' < "/proc/$pid/environ" | awk '/^FLS_GO_LISTEN=/{ sub(/^FLS_GO_LISTEN=/, ""); print; exit }')
      if [ -n "$address" ]; then printf '%s\n' "$address"; return; fi
    fi ;;
  esac
  address=$(property ExecStart | arg_listen)
  if [ -z "$address" ]; then
    address=$(property Environment | awk 'match($0, /(^|[[:space:]])"?FLS_GO_LISTEN=[][A-Za-z0-9.:_%~-]+/) {
      a=substr($0,RSTART,RLENGTH); sub(/^[[:space:]]*"?FLS_GO_LISTEN=/,"",a); print a; exit }')
  fi
  printf '%s\n' "$address"
}
health_url() {
  valid_address "$1" || return 1
  case "$host" in ''|0.0.0.0) host=127.0.0.1 ;; '[::]') host='[::1]' ;; esac
  printf 'http://%s:%s/' "$host" "$port"
}
wait_for_health() {
  for delay in 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1; do
    effective=$listen_addr
    if [ "$managed_systemd" = true ]; then address=$(systemd_address); effective=${address:-$effective}; fi
    url=$(health_url "$effective") || return 1
    if { [ "$managed_systemd" = false ] || systemctl is-active --quiet fls-go.service; } &&
       { [ "$managed_systemd" = true ] || kill -0 "$started_pid" 2>/dev/null; } &&
       curl -q --fail --silent --noproxy '*' --connect-timeout 1 --max-time 1 --max-filesize 8192 "${url}healthz" > "$work/health.json" &&
       jq -e --arg version "$version" --arg commit "$candidate_commit" '
         .ok == true and .data.status == "ok" and .data.version == $version and
         (.data.instance_id|type == "string" and length == 32) and .data.commit == $commit' "$work/health.json" >/dev/null 2>&1; then
      printf '%s\n' "fls-go is healthy. Open $url" 'Only allow access from trusted networks.'
      return
    fi
    if [ "$managed_systemd" = false ]; then kill -0 "$started_pid" 2>/dev/null || return 1; fi
    sleep "$delay"
  done
  return 1
}

user_pid() {
  [ -f "$pid_file" ] && [ ! -L "$pid_file" ] || return 1
  IFS= read -r running_pid < "$pid_file" || return 1
  case "$running_pid" in ''|0|1|*[!0-9]*) return 1 ;; esac
  [ "$(readlink "/proc/$running_pid/exe" 2>/dev/null)" = "$installed" ] || return 1
  tr '\000' '\n' < "/proc/$running_pid/cmdline" | awk -v dir="$resolved_data" '
    want && $0==dir { found=1 } { want=($0=="--data-dir") } END { exit !found }'
}
stop_user() {
  if user_pid; then
    kill "$running_pid" 2>/dev/null || return 1
    for delay in 1 1 1 1 1 1 1 1 1 1; do user_pid || break; sleep "$delay"; done
    ! user_pid || return 1
  fi
  rm -f -- "$pid_file"
}
start_user() {
  set -- serve --data-dir "$resolved_data"
  [ "$reads_config" = true ] || set -- "$@" --listen "$listen_addr"
  (unset FLS_GO_LISTEN; exec nohup "$installed" "$@") </dev/null >/dev/null 2>&1 9>&- &
  started_pid=$!
  temp=$(mktemp "$resolved_data/.installer-server.XXXXXXXX")
  printf '%s\n' "$started_pid" > "$temp"
  mv -f -- "$temp" "$pid_file"
}
stop_existing() {
  if [ "$managed_systemd" = true ]; then systemctl stop fls-go.service
  elif [ "$was_active" = true ]; then stop_user; fi
}

rollback() {
  # The Go manager owns incomplete transactions. Never overwrite its journal.
  if [ "$applied" = true ]; then
    if [ "$managed_systemd" = true ]; then
      if [ "$existing_unit" = true ] || [ "$unit_created" = true ]; then systemctl stop fls-go.service || return 1; fi
    elif [ -n "$started_pid" ]; then
      kill "$started_pid" 2>/dev/null || :
      wait "$started_pid" 2>/dev/null || :
      stop_user || return 1
    fi
    if [ "$unit_created" = true ]; then
      systemctl disable fls-go.service && rm -f -- "$unit_file" && systemctl daemon-reload || return 1
    fi
    if [ "$variant" = full ] && [ "$action" = install ]; then
      "$manager" uninstall --user --no-start --yes --json > "$work/undo.json" || return 1
    else
      if [ "$variant" = full ]; then
        mv -- "$installation_root/current" "$rollback_dir/failed-current" &&
          mv -- "$rollback_dir/current" "$installation_root/current" || return 1
      elif [ -f "$rollback_dir/fls-go" ]; then
        mv -f -- "$rollback_dir/fls-go" "$installed" || return 1
      else
        rm -f -- "$installed" "$bin_dir/fls-go" || return 1
      fi
      if [ -f "$rollback_dir/state" ]; then
        mv -f -- "$rollback_dir/state" "$state_path" || return 1
      else rm -f -- "$state_path" || return 1; fi
    fi
    if [ "$listen_written" = true ]; then
      if [ -f "$rollback_dir/listen-address" ]; then
        temp=$(mktemp "$resolved_data/.listen-address.XXXXXXXX") || return 1
        cp -p -- "$rollback_dir/listen-address" "$temp" && mv -f -- "$temp" "$config" || return 1
      else rm -f -- "$config" || return 1; fi
    fi
    printf '%s\n' 'Previous program/configuration restored. Data was not deleted.' >&2
  fi
  if [ "$was_active" = true ]; then
    [ ! -e "$installation_root/journal.json" ] || return 1
    if [ "$managed_systemd" = true ]; then systemctl start fls-go.service || return 1
    else listen_addr=$old_listen; reads_config=$old_reads_config; start_user || return 1; fi
    printf '%s\n' 'Previous service startup requested.' >&2
  fi
  rollback_pending=false
}

full_exe=$installation_root/current/fls-go
lite_exe=$installation_root/lite/fls-go
full_state=$installation_root/installation.json
lite_state=$installation_root/lite-installation.json
installed_variant=
if [ -x "$lite_exe" ] || [ -f "$lite_state" ]; then installed_variant=lite; fi
if [ -x "$full_exe" ]; then
  [ -z "$installed_variant" ] || fail 'Both variants exist; inspect the installations before updating'
  installed_variant=full
fi
if [ -n "$variant" ] && [ -n "$installed_variant" ] && [ "$variant" != "$installed_variant" ]; then
  fail 'Another variant is installed; update that variant or uninstall it first'
fi
variant=${variant:-${installed_variant:-full}}
if [ "$variant" = full ]; then installed=$full_exe; state_path=$full_state; else installed=$lite_exe; state_path=$lite_state; fi
state_file=
if [ -e "$state_path" ] || [ -L "$state_path" ]; then
  [ -f "$state_path" ] && [ ! -L "$state_path" ] || fail 'Unsafe installation state file'
  state_file=$state_path
fi
if [ "$action" != install ]; then
  [ -x "$installed" ] || fail 'No fls-go installation was found; install it first'
else [ ! -x "$installed" ] || fail 'fls-go is already installed; use update --yes'; fi

ensure_dependencies
select_bin
work=$(mktemp -d "${TMPDIR:-/tmp}/fls-go-install.XXXXXXXX") || fail 'Cannot create a private temporary directory'
work=$(cd "$work" && pwd -P)
cd "$work"
mkdir -p "$HOME/.local/lib"
installer_lock=$HOME/.local/lib/.fls-go-script.lock
[ ! -L "$installer_lock" ] || fail 'Unsafe installer lock'
exec 9>>"$installer_lock"
flock -n 9 || fail 'Another installer is running; wait and try again'

recorded_data=
if [ -n "$state_file" ]; then
  recorded_data=$(jq -er '.data_dir | select(type == "string" and startswith("/"))' "$state_file") || fail 'Existing installation has an invalid data directory'
fi
resolved_data=${recorded_data:-${data_dir:-$HOME/fls-data}}
[ -z "$data_dir" ] || [ "$data_dir" = "$resolved_data" ] || fail 'Use the existing data directory for this action'
case "$resolved_data$installation_root" in *'
'*|*'\'*|*'$'*) fail 'Install/data paths cannot contain newlines, backslashes or $' ;; esac
case "$resolved_data/" in /|//|*'/../'*|*'/./'*) fail 'Specify a normal absolute data directory' ;; esac
case "$resolved_data/" in "$HOME/"|"$installation_root/"*|"$bin_dir/"*) fail 'The data directory must be separate from the program and home' ;; esac
case "$installation_root/$bin_dir/" in *'/../'*|*'/./'*) fail 'Use normal absolute installation paths' ;; esac
[ ! -L "$resolved_data" ] && [ ! -L "$resolved_data/instance.lock" ] && [ ! -L "$installation_root" ] && [ ! -L "$installation_root/lite" ] && [ ! -L "$bin_dir" ] || fail 'Unsafe linked installation, binary or data directory'

pid_file=$resolved_data/.installer-server.pid
managed_systemd=false
existing_unit=false
unit_created=false
was_active=false
applied=false
listen_written=false
started_pid=
if systemd_system_available; then
  if [ -e "$unit_file" ] || [ -L "$unit_file" ]; then
    [ -f "$unit_file" ] && [ ! -L "$unit_file" ] || fail 'The existing systemd service file is not a regular file'
    unit_loaded=$(property FragmentPath)
    unit_exec=$(property ExecStart)
    [ "$unit_loaded" = "$unit_file" ] || fail 'The active fls-go.service fragment is elsewhere or could not be verified; it was not changed'
    [ -n "$unit_exec" ] || fail 'Could not verify the effective fls-go.service command'
    verified_unit_command || fail 'The effective fls-go.service command or data directory does not match this installation'
    grep -F -e "ExecStart=$installed serve " -e "ExecStart=$(unit_quote "$installed") serve " "$unit_file" >/dev/null ||
      fail 'The existing fls-go.service belongs to another installation'
    existing_unit=true
    managed_systemd=true
    if systemctl is-active --quiet fls-go.service; then was_active=true; fi
  elif [ "$start_mode" = yes ] || { [ "$start_mode" = auto ] && [ "$action" = install ]; }; then
    case "$(property LoadState)" in ''|not-found) ;; *) fail 'A separate fls-go.service already exists; it was not changed' ;; esac
    managed_systemd=true
  fi
fi
if [ "$managed_systemd" = false ] && user_pid; then was_active=true; fi
lite_entry_owned() { [ -L "$bin_dir/fls-go" ] && [ "$(readlink "$bin_dir/fls-go")" = "$lite_exe" ]; }
if [ "$variant" = lite ] && { [ -e "$bin_dir/fls-go" ] || [ -L "$bin_dir/fls-go" ]; }; then
  lite_entry_owned || fail 'The fls-go command is not owned by this Lite installation'
fi

if [ "$action" = uninstall ]; then
  stop_existing || fail 'Could not stop the installed service; no program removed'
  if [ "$variant" = full ]; then
    "$installed" uninstall --user --no-start --yes --json || fail 'Could not remove the program; data was not deleted'
  else
    mkdir -p "$resolved_data"
    exec 8>>"$resolved_data/instance.lock"
    flock -n 8 || fail 'fls-go is still running; stop it and retry uninstall'
    if lite_entry_owned; then rm -f -- "$bin_dir/fls-go"; fi
    rm -f -- "$lite_exe" "$lite_state"
    # Remove only empty directories created/owned by the Lite install. Full
    # installs and unrelated files keep their parent directories intact.
    rmdir -- "$installation_root/lite" 2>/dev/null || :
    rmdir -- "$installation_root" 2>/dev/null || :
  fi
  if [ "$existing_unit" = true ]; then
    systemctl disable fls-go.service && rm -f -- "$unit_file" && systemctl daemon-reload || fail 'Program removed, but systemd cleanup failed'
  fi
  printf '%s\n' "fls-go removed. Data kept in: $resolved_data"
  exit 0
fi

# BEGIN github-accel (与 scripts/lib/github-accel.sh 及模块 customize.sh 内嵌副本保持字节一致，tests/installer.test.mjs 校验)
# fls-go GitHub 下载加速（POSIX sh 库，被 scripts/install.sh 与模块 customize.sh 内嵌使用）
# 内置 2026-12-30 本机实测可用且吞吐最优的 5 个前缀型加速源（候选 16 个，实测筛选，
# 默认排序 = 当日实测吞吐降序；见 docs/RUNNING.md「容器下载与加速源」）。
# 仅用于脚本内部的 GitHub 下载；拉取本脚本自身的外层命令不套加速。
# FLS_GO_ACCEL=off 跳过镜像直接回源；FLS_GO_ACCEL_MIRRORS 可临时覆盖镜像清单。

FLS_GO_ACCEL_MIRRORS_DEFAULT='https://gh.monlor.com/ https://gh-proxy.com/ https://edgeone.gh-proxy.org/ https://gh-proxy.org/ https://ghproxy.net/'

fls_accel_is_github() {
  case "$1" in
    https://github.com/*|https://raw.githubusercontent.com/*|https://codeload.github.com/*) return 0 ;;
    *) return 1 ;;
  esac
}

fls_accel_sha() {
  sha256sum "$1" 2>/dev/null | LC_ALL=C awk 'NR==1{print $1}'
}

# 单次真实下载：$1=url $2=dest $3=timeout 秒
fls_accel_curl() {
  curl -q --fail --show-error --silent --location --proto '=https' --proto-redir '=https' \
    --connect-timeout 15 --max-time "$3" --retry 2 --output "$2" "$1"
}

# 测延迟排序：对目标 URL 取 16KiB 探测，成功的镜像按 time_total 升序逐行输出；
# 探测拿不到数字（自定义 curl 包装）时原序输出，探测失败不影响主流程。
fls_accel_ranked() {
  _fr_url=$1; _fr_probe=$2; _fr_ranked=
  for _fr_mirror in $FLS_GO_ACCEL_MIRRORS; do
    _fr_stats=$(curl -q --fail --silent --location --proto '=https' --proto-redir '=https' \
      --range 0-16383 --connect-timeout 4 --max-time 10 \
      --output "$_fr_probe" --write-out '%{time_total} %{size_download}' "$_fr_mirror$_fr_url" 2>/dev/null) || continue
    set -- $_fr_stats
    [ "${2:-0}" -gt 0 ] 2>/dev/null || continue
    _fr_ranked="$_fr_ranked${1:-9999} $_fr_mirror
"
  done
  rm -f "$_fr_probe"
  if [ -n "$_fr_ranked" ]; then
    printf '%s' "$_fr_ranked" | LC_ALL=C sort -g -k1,1 | LC_ALL=C awk 'NF>1{$1="";print substr($0,2)}'
  else
    printf '%s\n' $FLS_GO_ACCEL_MIRRORS
  fi
}

# $1 github url $2 dest $3 期望 sha256（可空） $4 单源超时秒（默认 180）
fls_accel_download() {
  _fd_url=$1; _fd_dest=$2; _fd_expected=${3:-}; _fd_limit=${4:-180}
  FLS_GO_ACCEL_MIRRORS=${FLS_GO_ACCEL_MIRRORS:-$FLS_GO_ACCEL_MIRRORS_DEFAULT}
  if [ "${FLS_GO_ACCEL:-on}" = off ] || ! fls_accel_is_github "$_fd_url"; then
    fls_accel_curl "$_fd_url" "$_fd_dest" "$_fd_limit" || return 1
    [ -s "$_fd_dest" ] || return 1
    [ -z "$_fd_expected" ] || [ "$(fls_accel_sha "$_fd_dest")" = "$_fd_expected" ] || return 1
    return 0
  fi
  _fd_tmp=${_fd_dest}.accel
  rm -f "$_fd_tmp"
  for _fd_mirror in $(fls_accel_ranked "$_fd_url" "${_fd_dest}.probe"); do
    fls_accel_curl "$_fd_mirror$_fd_url" "$_fd_tmp" "$_fd_limit" || continue
    [ -s "$_fd_tmp" ] || continue
    if [ -z "$_fd_expected" ] || [ "$(fls_accel_sha "$_fd_tmp")" = "$_fd_expected" ]; then
      rm -f "$_fd_tmp.probe" 2>/dev/null
      mv -- "$_fd_tmp" "$_fd_dest"
      return 0
    fi
  done
  # 全部镜像失败或被校验拒绝：回退直连（保持旧行为）。
  if fls_accel_curl "$_fd_url" "$_fd_tmp" "$_fd_limit" && [ -s "$_fd_tmp" ] &&
    { [ -z "$_fd_expected" ] || [ "$(fls_accel_sha "$_fd_tmp")" = "$_fd_expected" ]; }; then
    mv -- "$_fd_tmp" "$_fd_dest"
    return 0
  fi
  rm -f "$_fd_tmp"
  return 1
}
# END github-accel

download() { fls_accel_download "$1" "$2" "${3:-}" "${4:-180}"; }
if [ "$version" = latest ]; then
  download "https://api.github.com/repos/$REPOSITORY/releases/latest" "$work/release.json"
  version=$(jq -er 'select(.draft == false and .prerelease == false).tag_name | select(type == "string" and test("^v[0-9]+\\.[0-9]+\\.[0-9]+$"))' "$work/release.json") ||
    fail 'No stable release was found; choose a specific published tag with --version'
fi
version=${version#v}
printf '%s\n' "$version" | LC_ALL=C awk '
  /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(dev|rc)\.[1-9][0-9]*)?$/ { valid=1 }
  END { exit !(NR==1 && valid) }' || fail 'Invalid version; expected vMAJOR.MINOR.PATCH or an exact -dev.N/-rc.N tag'
package=fls-go_${version}_${target}
if [ "$variant" = lite ]; then asset=${package}_lite; sums=SHA256SUMS-lite
else asset=$package.tar.gz; sums=SHA256SUMS; fi
base=https://github.com/$REPOSITORY/releases/download/v$version
download "$base/$sums" "$work/$sums" "" 60 || fail 'Could not download the release checksums'
parse_sums() { LC_ALL=C awk -v name="$asset" '
  { sub(/\r$/, ""); if ($2==name) { count++; if (NF==2 && length($1)==64 && $1!~/[^0-9a-f]/) hash=$1 } }
  END { if (count!=1 || hash=="") exit 1; print hash }' "$work/$sums"; }
expected=$(parse_sums) || {
  # 个别镜像会返回 200 但内容损坏；校验文件本身先直连重试一次再判失败。
  fls_accel_curl "$base/$sums" "$work/$sums" 180 || fail 'Could not download the release checksums'
  expected=$(parse_sums) || fail 'The release must list exactly one valid checksum for this package'
}
download "$base/$asset" "$work/$asset" "$expected" 300
actual=$(sha256sum "$work/$asset")
[ "${actual%% *}" = "$expected" ] || fail 'Download checksum mismatch; nothing installed'

manager=$work/candidate
if [ "$variant" = full ]; then
  member=$package/fls-go
  listing=$(tar -tzvf "$work/$asset" -- "$member") || fail 'Archive is missing its installer binary'
  case "$listing" in -*) ;; *) fail 'The archive installer must be a regular file' ;; esac
  case "$listing" in *'
'*) fail 'The archive lists its installer more than once' ;; esac
  tar -xzOf "$work/$asset" -- "$member" > "$manager"
else cp -- "$work/$asset" "$manager"; fi
chmod 700 "$manager"
binary_platform=$target
if [ "$termux" = true ]; then binary_platform=android_arm64; fi
candidate_commit=$("$manager" version --json | jq -er --arg version "$version" --arg target "$binary_platform" '
  select(.version==$version and .platform==$target).commit | select(type=="string" and test("^[0-9a-f]{40}$"))') ||
  fail 'The download does not match the requested version and platform'
reads_config=false
if "$manager" help | awk '/--local/{found=1} END{exit !found}'; then reads_config=true; fi
old_reads_config=false
if [ "$was_active" = true ] && [ "$managed_systemd" = false ] && "$installed" help | awk '/--local/{found=1} END{exit !found}'; then old_reads_config=true; fi

should_start=false
if [ "$start_mode" = yes ] || { [ "$start_mode" = auto ] && { [ "$was_active" = true ] || { [ "$managed_systemd" = true ] && [ "$action" = install ]; }; }; }; then
  should_start=true
fi
config=$resolved_data/listen-address
[ ! -L "$config" ] || fail 'The listen-address file must not be a symbolic link'
old_listen=0.0.0.0:5700
if [ -f "$config" ]; then old_listen=$(awk 'NF{if(++n>1 || NF!=1)exit 1; print $1}' "$config") || fail 'Invalid listen-address file'; fi
if [ "$existing_unit" = true ]; then
  overridden=$(systemd_address)
  if [ -z "$overridden" ]; then overridden=$(arg_listen < "$unit_file"); fi
  if [ -n "$overridden" ]; then
    old_listen=$overridden
    if [ "$listen_given" = true ] || [ "$local_only" = true ]; then
      fail 'This service sets its listener in systemd. Change its unit or drop-in and update without --local/--listen.'
    fi
  elif [ ! -e "$config" ]; then
    # Historical service units passed only --data-dir; those binaries listened
    # on loopback. Persist that binding before updating them.
    old_listen=127.0.0.1:5700
  fi
elif [ "$action" = update ] && [ ! -e "$config" ]; then
  # Historical unmanaged installations defaulted to loopback.
  old_listen=${FLS_GO_LISTEN:-127.0.0.1:5700}
fi
if [ "$action" = install ] && [ "$reads_config" = false ] && [ ! -e "$config" ] &&
   [ "$listen_given" = false ] && [ "$local_only" = false ] && [ -z "${FLS_GO_LISTEN:-}" ]; then
  # Do not advertise all-interface access for releases predating the option.
  old_listen=127.0.0.1:5700
fi
if [ "$action" = install ] && [ ! -e "$config" ] && [ -n "${FLS_GO_LISTEN:-}" ]; then old_listen=$FLS_GO_LISTEN; fi
if [ "$listen_given" = true ]; then listen_addr=$listen_override
elif [ "$local_only" = true ]; then base_addr=${FLS_GO_LISTEN:-$old_listen}; listen_addr=127.0.0.1:${base_addr##*:}
else listen_addr=$old_listen; fi
valid_address "$listen_addr" || fail 'Selected listen address must be HOST:PORT with port 1–65535'

if [ "$variant" = full ]; then
  set -- "$action" --user --archive "$work/$asset" --checksums "$work/$sums" --no-start --json
  if [ "$confirmed" = true ]; then set -- "$@" --yes; fi
  if [ -n "$data_dir" ]; then set -- "$@" --data-dir "$resolved_data"; fi
  "$manager" "$@" --dry-run > "$work/preflight.json"
elif [ "$action" = update ]; then
  previous=$("$installed" version)
  LC_ALL=C awk -v next_v="$version" -v previous_v="$previous" 'BEGIN {
    split(next_v,n,/[.-]/); split(previous_v,p,/[.-]/)
    for(i=1;i<=3;i++) if(n[i]+0!=p[i]+0) exit !(n[i]+0>p[i]+0)
    rank["dev"]=1; rank["rc"]=2; rank[""]=3
    if(rank[n[4]]!=rank[p[4]]) exit !(rank[n[4]]>rank[p[4]])
    exit !(n[5]+0>p[5]+0)
  }' || fail 'Update needs a newer version of Lite'
fi

# Keep the previous program and config until the new service passes health.
rollback_dir=$(mktemp -d "$HOME/.local/lib/.fls-go-recovery.XXXXXXXX")
if [ -f "$config" ]; then cp -p -- "$config" "$rollback_dir/listen-address"; fi
if [ -n "$state_file" ]; then cp -p -- "$state_file" "$rollback_dir/state"; fi
if [ "$action" = update ]; then
  if [ "$variant" = full ]; then cp -pR -- "$installation_root/current" "$rollback_dir/current"
  else cp -p -- "$installed" "$rollback_dir/fls-go"; fi
fi
rollback_pending=true
if [ "$existing_unit" = true ] || [ "$was_active" = true ]; then stop_existing || fail 'Could not stop the existing service'; fi

if [ "$variant" = full ]; then
  "$manager" "$@" > "$work/result.json"
  applied=true
else
  mkdir -p "$resolved_data" "$installation_root/lite" "$bin_dir"
  exec 8>>"$resolved_data/instance.lock"
  flock -n 8 || fail 'fls-go is still running; stop it and retry update'
  image=$(mktemp "$installation_root/lite/.fls-go.XXXXXXXX")
  cp -- "$manager" "$image"
  chmod 755 "$image"
  mv -f -- "$image" "$installed"
  applied=true
  if ! lite_entry_owned; then ln -s -- "$lite_exe" "$bin_dir/fls-go"; fi
  temp=$(mktemp "$installation_root/.lite-installation.XXXXXXXX")
  jq -n --arg dir "$resolved_data" --arg bin "$bin_dir" --arg version "$version" \
    '{data_dir:$dir,bin_dir:$bin,version:$version}' > "$temp"
  mv -f -- "$temp" "$lite_state"
  exec 8>&-
fi

if [ ! -e "$config" ] || [ "$listen_given" = true ] || [ "$local_only" = true ]; then
  temp=$(mktemp "$resolved_data/.listen-address.XXXXXXXX")
  printf '%s\n' "$listen_addr" > "$temp"
  mv -f -- "$temp" "$config"
  listen_written=true
fi
if [ "$should_start" = true ]; then
  if [ "$managed_systemd" = true ]; then
    if [ "$existing_unit" = false ]; then write_unit || fail 'Could not register the systemd service'; fi
    systemctl start fls-go.service || fail 'Could not start the systemd service; restoring the previous program'
  else start_user; fi
  wait_for_health || fail 'The new service did not pass its health check; restoring the previous program'
else
  extra=
  if [ "$reads_config" = false ]; then extra=" --listen $listen_addr"; fi
  printf '%s\n' 'Service remains stopped. Start with:' "$(shell_quote "$bin_dir/fls-go") serve --data-dir $(shell_quote "$resolved_data")$extra"
fi
rollback_pending=false
configure_path
printf '%s\n' "fls-go $version ($variant) $action complete." "Data directory: $resolved_data" \
  "For a new account, read the initial password on this device from: $resolved_data/initial-credentials.json"

# Termux 首次安装补 proot 容器：检测到已有就绪容器则跳过；下载失败只提示，不影响安装结果。
# FLS_GO_CONTAINER=python|full|skip 选择层级（默认 python，完整版可后续在面板内安装）；
# FLS_GO_PROOT_ROOT 覆盖容器根（默认 $HOME/.fls-go/proot）；FLS_GO_RUNTIME_TAG 覆盖容器发布标签。
if [ "$termux" = true ] && [ -x "$bin_dir/fls-go" ]; then
  container_want=${FLS_GO_CONTAINER:-python}
  case "$container_want" in python|full)
    container_root=${FLS_GO_PROOT_ROOT:-$HOME/.fls-go/proot}
    container_state=$("$bin_dir/fls-go" proot runtime-status --root "$container_root" --json 2>/dev/null | jq -r '.state // empty' 2>/dev/null) || container_state=
    if [ "$container_state" = ready ]; then
      printf '%s\n' "proot 运行环境已就绪：$container_root（未重复下载）。"
    else
      container_tag=${FLS_GO_RUNTIME_TAG:-runtime-v1}
      container_base=https://github.com/$REPOSITORY/releases/download/$container_tag
      container_asset=fls-go-proot_${container_want}_arm64.tar.gz
      if download "$container_base/container-manifest.json" "$work/container.json" "" 60 &&
        container_sha=$(jq -er --arg name "$container_asset" '.assets[] | select(.name==$name) | .sha256 | select(type=="string" and test("^[0-9a-f]{64}$"))' "$work/container.json" 2>/dev/null) &&
        download "$container_base/$container_asset" "$work/$container_asset" "$container_sha" 1200 &&
        mkdir -p "$container_root" &&
        "$bin_dir/fls-go" proot unpack-runtime --archive "$work/$container_asset" --destination "$container_root/.incoming.$$" --architecture aarch64 --archive-sha256 "$container_sha" --json >"$work/unpack.json" 2>&1 &&
        "$bin_dir/fls-go" proot install-runtime --root "$container_root" --source-dir "$container_root/.incoming.$$" --json >"$work/install.json" 2>&1; then
        rm -rf -- "$container_root/.incoming.$$" "$work/$container_asset"
        printf '%s\n' "proot 运行环境已安装（$container_want 档）：$container_root。Linux 侧任务可用 fls-go proot 受管入口启动。"
      else
        rm -rf -- "$container_root/.incoming.$$" "$work/$container_asset"
        printf '%s\n' "容器下载或安装未完成（网络或镜像问题），面板与原生功能不受影响；可重试 FLS_GO_CONTAINER=$container_want 再跑本脚本，或稍后在面板内安装。" >&2
      fi
    fi
  ;; esac
fi

#!/system/bin/sh

MODDIR=$(cd "${0%/*}" && pwd -P) || exit 1
BIN="$MODDIR/fls-go"
DATA=/data/adb/fls-go-native
CONFIG="$DATA/listen-address"
umask 077

# Never act on a saved PID: confirm the executable and full service command.
service_pids() {
  for exe in /proc/[0-9]*/exe; do
    [ "$(readlink "$exe" 2>/dev/null)" = "$BIN" ] || continue
    process=${exe%/exe}
    if tr '\000' '\n' <"$process/cmdline" 2>/dev/null | {
      IFS= read -r executable && IFS= read -r command && IFS= read -r flag &&
      [ "$executable" = "$BIN" ] && [ "$command" = serve ] || exit 1
      if [ "$flag" = --listen ]; then
        IFS= read -r listen && [ "$listen" = 127.0.0.1:5700 ] && IFS= read -r flag || exit 1
      fi
      [ "$flag" = --data-dir ] && IFS= read -r data && [ "$data" = "$DATA" ] && ! IFS= read -r extra
    }; then
      printf '%s\n' "${process##*/}"
    fi
  done
}

start() {
  [ ! -e "$MODDIR/disable" ] && [ ! -e "$MODDIR/remove" ] || { echo 'Enable the module in its manager before starting.' >&2; return 1; }
  [ -z "$(service_pids)" ] || return 0
  sh "$MODDIR/service.sh" </dev/null >/dev/null 2>&1 &
  echo "Starting FLS Go. Run status to check the process."
}

stop() {
  for pid in $(service_pids); do
    case " $(service_pids | tr '\n' ' ')" in *" $pid "*) kill -TERM "$pid" || return 1 ;; esac
  done
  attempts=0
  while [ -n "$(service_pids)" ]; do
    attempts=$((attempts+1))
    [ "$attempts" -lt 15 ] || { echo 'FLS Go is still stopping. Check status before trying again.' >&2; return 1; }
    sleep 1
  done
}

address() {
  value=127.0.0.1:5700
  if [ -f "$CONFIG" ]; then IFS= read -r value <"$CONFIG" || return 1
  elif [ ! -f "$DATA/data/panel.sqlite" ]; then value=0.0.0.0:5700; fi
  printf '%s\n' "$value"
}

# Report the chroot script runtime provisioned by the panel from the locked
# rootfs that ships inside this module. The panel is the only component that
# unpacks it, and it always verifies the pinned sha256 first.
runtime_status() {
  rootfs="$DATA/rootfs"
  state="$rootfs/fls-chroot-state.json"
  if [ ! -f "$state" ]; then
    echo 'Linux runtime: not installed. Open the panel Dependencies page to install it from the bundled rootfs.'
    return 0
  fi
  if grep -q '"state":"ready"' "$state" 2>/dev/null; then
    python=not-installed
    if chroot "$rootfs" /usr/bin/env -i PATH=/usr/local/bin:/usr/bin:/bin command -v python3 >/dev/null 2>&1; then
      python=installed
    fi
    echo "Linux runtime: ready (python $python). Task scripts run through chroot $rootfs."
  else
    echo 'Linux runtime: present but not ready. Use the panel Dependencies page to repair or rebuild it.'
  fi
}

case "${1:-status}" in
  status)
    value=$(address) || exit 1
    if [ -n "$(service_pids)" ]; then
      echo "FLS Go process is running. On this device: http://127.0.0.1:${value##*:}/"
    else
      echo 'FLS Go is stopped. See /data/adb/fls-go-native/service.log for diagnostics.'
    fi
    case "$value" in 127.*:*|'[::1]:'*) echo 'Saved access: this device only.';; *) echo 'Saved access: other devices may connect. Use only a trusted network.';; esac
    runtime_status ;;
  start) start ;;
  stop) stop ;;
  restart) stop && start ;;
  runtime) runtime_status ;;
  local|lan)
    value=$(address) || exit 1
    port=${value##*:}
    case "$port" in ''|*[!0-9]*) echo 'Invalid port in listen-address.' >&2; exit 1 ;; esac
    [ "$port" -gt 0 ] && [ "$port" -le 65535 ] || exit 1
    running=$(service_pids)
    if [ -n "$running" ]; then stop || exit 1; fi
    if [ "$1" = local ]; then host=127.0.0.1; else host=0.0.0.0; fi
    mkdir -p "$DATA" || exit 1
    tmp=$(mktemp "$DATA/.listen-address.XXXXXX") || exit 1
    trap 'rm -f -- "$tmp"' EXIT
    printf '%s:%s\n' "$host" "$port" >"$tmp" && mv -f -- "$tmp" "$CONFIG" || { [ -z "$running" ] || start; exit 1; }
    if [ -n "$running" ]; then start; else echo 'Access saved. It will take effect at the next start.'; fi ;;
  *) echo 'Usage: action.sh [status|start|stop|restart|runtime|local|lan]' >&2; exit 2 ;;
esac

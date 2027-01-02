#!/bin/sh
# Run on the test host. Writes only the private baseline requested by capture.
set -eu
umask 077
fail() { printf '%s\n' "$1" >&2; exit 1; }
usage() {
  fail 'usage: sh platform-acceptance.sh host TARGET | health PLATFORM VERSION COMMIT [PORT] | capture DATA BASELINE | retained DATA BASELINE'
}

case ${1-} in
  host)
    [ "$#" = 2 ] || usage
    machine=$(uname -m)
    kernel=$(uname -r)
    printf 'machine=%s kernel=%s target=%s\n' "$machine" "$kernel" "$2"
    case "$2:$machine" in
      linux_amd64:x86_64|linux_arm64:aarch64)
        case "$kernel" in *android*) fail 'Android kernel; use a native Linux test host' ;; esac
        [ -d /run/systemd/system ] && command -v systemctl >/dev/null || fail 'systemd required for system lifecycle'
        [ "$(id -u)" != 0 ] || fail 'Use an ordinary account with sudo for system installation'
        ;;
      termux_arm64:aarch64|android_module_arm64:aarch64|d13_arm64:aarch64)
        [ -x /system/bin/getprop ] && [ -n "$(/system/bin/getprop ro.build.version.sdk)" ] || fail 'Native Android required'
        if [ "$2" = termux_arm64 ]; then
          [ "$(id -u)" != 0 ] && [ -x "${PREFIX:-}/bin/pkg" ] || fail 'Use the unprivileged Termux shell'
        else
          [ "$(id -u)" = 0 ] && [ -d /data/adb/modules ] || fail 'Authorized Magisk or KernelSU test device required'
        fi
        ;;
      *) fail 'Unknown target or architecture mismatch' ;;
    esac
    echo 'Host prerequisites only. Confirm the clean device and manager separately.'
    ;;
  health)
    [ "$#" = 4 ] || [ "$#" = 5 ] || usage
    port=${5:-5700}
    case "$port" in *[!0-9]*) usage ;; esac
    response=$(curl -q --noproxy '*' -fsS --max-time 5 "http://127.0.0.1:$port/healthz")
    printf '%s' "$response" | jq -e --arg platform "$2" --arg version "$3" --arg commit "$4" '
      .data | select(.status == "ok" and .platform == $platform and .version == $version and
        .commit == $commit and (.instance_id | test("^[a-f0-9]{32}$"))) |
      {platform, version, commit, instance_id, started_at, schema_max}'
    ;;
  capture|retained)
    [ "$#" = 3 ] || usage
    key=$2/secrets/instance.key
    db=$2/data/panel.sqlite
    [ -s "$db" ] && [ -f "$key" ] && [ "$(wc -c < "$key")" -eq 32 ] || fail 'Missing database or invalid key'
    [ "$(dd if="$db" bs=1 count=15 2>/dev/null)" = 'SQLite format 3' ] || fail 'Invalid SQLite header'
    digest=$(sha256sum < "$key")
    if [ "$1" = capture ]; then
      (set -C; printf '%s\n' "$digest" > "$3") || fail 'Cannot create a new baseline'
      echo 'Private key fingerprint captured'
    else
      IFS= read -r baseline < "$3" || fail 'Cannot read baseline'
      [ "$digest" = "$baseline" ] || fail 'Instance key changed'
      echo 'Key preserved and SQLite header present. Check the synthetic record in the panel.'
    fi
    ;;
  *) usage ;;
esac

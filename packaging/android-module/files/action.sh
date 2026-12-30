#!/system/bin/sh

MODDIR=$(cd "${0%/*}" && pwd -P) || exit 1
BIN="$MODDIR/fls-go"
DATA=${FLS_GO_MODULE_DATA:-/data/adb/fls-go-native}
ROOTFS=${FLS_GO_MODULE_ROOTFS:-/data/linux/fls-go}
CONFIG="$DATA/listen-address"
umask 077

# 不依赖保存的 PID：确认进程可执行文件与完整服务命令后再操作。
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
  [ ! -e "$MODDIR/disable" ] && [ ! -e "$MODDIR/remove" ] || { echo '请先在模块管理器里启用本模块再启动。' >&2; return 1; }
  [ -z "$(service_pids)" ] || return 0
  sh "$MODDIR/service.sh" </dev/null >/dev/null 2>&1 &
  echo "FLS Go 正在启动，可用 status 查看进程。"
}

stop() {
  for pid in $(service_pids); do
    case " $(service_pids | tr '\n' ' ')" in *" $pid "*) kill -TERM "$pid" || return 1 ;; esac
  done
  attempts=0
  while [ -n "$(service_pids)" ]; do
    attempts=$((attempts+1))
    [ "$attempts" -lt 15 ] || { echo 'FLS Go 仍在停止中，请先用 status 确认后再试。' >&2; return 1; }
    sleep 1
  done
}

address() {
  value=127.0.0.1:5700
  if [ -f "$CONFIG" ]; then IFS= read -r value <"$CONFIG" || return 1
  elif [ ! -f "$DATA/data/panel.sqlite" ]; then value=0.0.0.0:5700; fi
  printf '%s\n' "$value"
}

# 报告面板从模块随包锁定 rootfs 解包出来的 chroot 脚本运行环境。
# 解包只由面板完成，且始终先校验发布锁固定的 SHA-256。
runtime_status() {
  if [ ! -f "$ROOTFS/fls-chroot-state.json" ]; then
    echo 'Linux 运行环境：未安装。可在面板「运行环境」页从模块自带 rootfs 一键安装。'
    return 0
  fi
  if grep -q '"state":"ready"' "$ROOTFS/fls-chroot-state.json" 2>/dev/null; then
    python=未安装
    if chroot "$ROOTFS" /usr/bin/env -i PATH=/usr/local/bin:/usr/bin:/bin command -v python3 >/dev/null 2>&1; then
      python=已安装
    fi
    echo "Linux 运行环境：就绪（Python ${python}）。任务脚本经 chroot $ROOTFS 运行。"
  else
    echo 'Linux 运行环境：已有状态标记但未就绪，请在面板「运行环境」页修复或重建。'
  fi
}

case "${1:-status}" in
  status)
    value=$(address) || exit 1
    if [ -n "$(service_pids)" ]; then
      echo "FLS Go 进程运行中。本机访问：http://127.0.0.1:${value##*:}/"
    else
      echo 'FLS Go 已停止。诊断日志见 /data/adb/fls-go-native/service.log。'
    fi
    case "$value" in 127.*:*|'[::1]:'*) echo '当前访问范围：仅本机。';; *) echo '当前访问范围：其他设备也可连接，请仅在可信网络使用。';; esac
    runtime_status ;;
  start) start ;;
  stop) stop ;;
  restart) stop && start ;;
  runtime) runtime_status ;;
  local|lan)
    value=$(address) || exit 1
    port=${value##*:}
    case "$port" in ''|*[!0-9]*) echo 'listen-address 里的端口无效。' >&2; exit 1 ;; esac
    [ "$port" -gt 0 ] && [ "$port" -le 65535 ] || exit 1
    running=$(service_pids)
    if [ -n "$running" ]; then stop || exit 1; fi
    if [ "$1" = local ]; then host=127.0.0.1; else host=0.0.0.0; fi
    mkdir -p "$DATA" || exit 1
    tmp=$(mktemp "$DATA/.listen-address.XXXXXX") || exit 1
    trap 'rm -f -- "$tmp"' EXIT
    printf '%s:%s\n' "$host" "$port" >"$tmp" && mv -f -- "$tmp" "$CONFIG" || { [ -z "$running" ] || start; exit 1; }
    if [ -n "$running" ]; then start; else echo '访问范围已保存，将在下次启动时生效。'; fi ;;
  container)
    case "${2:-status}" in
      python|full) exec sh "$MODDIR/container-install.sh" "$2" ;;
      status)
        if [ -f "$DATA/container-runtime.proot" ]; then
          echo "proot 容器：$(cat "$DATA/container-runtime.proot")"
        else
          echo 'proot 容器：未安装。可用 action.sh container full 下载完整档（刷入时音量上键也会触发）。'
        fi ;;
      *) echo '用法：action.sh container [status|python|full]' >&2; exit 2 ;;
    esac ;;
  *) echo '用法：action.sh [status|start|stop|restart|runtime|local|lan|container]' >&2; exit 2 ;;
esac

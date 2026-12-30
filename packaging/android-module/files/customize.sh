#!/system/bin/sh

SKIPUNZIP=1
[ "$BOOTMODE" = true ] || abort "请在 Magisk 或 KernelSU 管理器内安装本模块"
[ "$ARCH" = arm64 ] || abort "FLS Go 仅支持 64 位 ARM（arm64）Android"

# 管理器已解压并正在执行本脚本，不要替换它自身。
set_perm "$MODPATH" 0 0 0755 || abort "无法保护模块目录权限"
for file in module.prop service.sh action.sh uninstall.sh fls-go rootfs.tar.gz rootfs.json container.json container-install.sh ANDROID.md RUNNING.md LICENSE THIRD_PARTY_NOTICES; do
  unzip -p "$ZIPFILE" "$file" >"$MODPATH/$file" || abort "无法解压 $file"
  case "$file" in
    *.sh|fls-go) mode=0755 ;;
    *) mode=0644 ;;
  esac
  set_perm "$MODPATH/$file" 0 0 "$mode" || abort "无法设置 $file 的权限"
done
"$MODPATH/fls-go" version >/dev/null || abort "原生 FLS Go 程序无法在这台设备上运行"
ui_print "FLS Go 已安装，重启后原生服务自动启动。"
ui_print "本机访问地址：http://127.0.0.1:5700/（未另行设置端口时）。"
ui_print "全新安装默认允许其他设备连接，请仅在可信网络下使用。"
ui_print "如需收紧为仅本机访问，可在授权的 root shell 里运行 action.sh local。"
ui_print "模块已随包附带校验锁定的 Debian rootfs（无需联网下载）。"
ui_print "重启后在面板「运行环境」页点「安装 Linux 运行环境」即可启用 Python 等解释器。"

# 容器下载与加速源（库体与仓内 scripts/lib/github-accel.sh 字节一致，tests/installer.test.mjs 校验同步）
# BEGIN github-accel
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

# chroot 容器兜底：ZIP 自带 rootfs.tar.gz 缺失或校验不过时，按 rootfs.json 锁定摘要
# 从容器发布（runtime Release）重新拉取；镜像链全失败回退直连；仍失败只提示，
# 不中断刷入——面板「运行环境」入口与重新刷写均可恢复。
if command -v sha256sum >/dev/null 2>&1 && command -v curl >/dev/null 2>&1 && [ -f "$MODPATH/rootfs.json" ] && [ -f "$MODPATH/container.json" ]; then
  rootfs_expected=$(grep -o '"sha256":"[0-9a-f]{64}"' "$MODPATH/rootfs.json" 2>/dev/null | head -n 1 | cut -d'"' -f4)
  rootfs_actual=
  if [ -f "$MODPATH/rootfs.tar.gz" ]; then
    rootfs_actual=$(sha256sum "$MODPATH/rootfs.tar.gz" 2>/dev/null | LC_ALL=C awk 'NR==1{print $1}')
  fi
  if [ -n "$rootfs_expected" ] && [ "$rootfs_actual" != "$rootfs_expected" ]; then
    container_repo=$(grep -o '"repository":"[^"]*"' "$MODPATH/container.json" | head -n 1 | cut -d'"' -f4)
    container_tag=$(grep -o '"tag":"[^"]*"' "$MODPATH/container.json" | head -n 1 | cut -d'"' -f4)
    container_asset=$(grep -o '"chroot_rootfs":"[^"]*"' "$MODPATH/container.json" | head -n 1 | cut -d'"' -f4)
    if [ -n "$container_repo" ] && [ -n "$container_tag" ] && [ -n "$container_asset" ]; then
      ui_print "自带 rootfs 缺失或校验未过，尝试从容器发布拉取兜底副本..."
      container_url="https://github.com/$container_repo/releases/download/$container_tag/$container_asset"
      if fls_accel_download "$container_url" "$MODPATH/rootfs.fallback" "$rootfs_expected" 600; then
        mv -f -- "$MODPATH/rootfs.fallback" "$MODPATH/rootfs.tar.gz" || abort "无法写入 rootfs 兜底副本"
        set_perm "$MODPATH/rootfs.tar.gz" 0 0 0644 || abort "无法设置 rootfs 权限"
        ui_print "容器兜底副本下载完成（加速源失败时已自动回退直连）。"
      else
        rm -f -- "$MODPATH/rootfs.fallback"
        ui_print "容器下载未完成（全部源失败）；面板与原生功能不受影响，可在「运行环境」重试或重新刷入。"
      fi
    fi
  fi
fi

# 首次安装的容器档选择（音量键交互，参考 AdGuardHomeForRoot 模块安装实践：
# getevent 轮询 KEY_VOLUME，上=确认、下=否定、30 秒无输入取默认）。
# 下载动作在首次开机由 service.sh 后台执行，避免刷入流程被网络阻塞。
container_choice=skip
if command -v getevent >/dev/null 2>&1 && { [ -d /dev/input ] || [ "${FLS_GO_TEST_INPUT:-}" = 1 ]; }; then
  ui_print " "
  ui_print "音量键选择（10 秒内可按，超时取默认）："
  ui_print "  音量上 = 首次开机后台下载 proot 完整档容器（Node/Java 等完整 Linux 环境）"
  ui_print "  音量下 / 不按键 = 不下载（默认；chroot 基础环境与 Python 等可按需在面板安装）"
  choice_deadline=$(( $(date +%s) + 30 ))
  choice_events="$TMPDIR/fls-go-keys.$$"
  rm -f "$choice_events"
  while :; do
    timeout 1 getevent -lc 1 2>&1 | grep KEY_VOLUME >"$choice_events" 2>/dev/null
    if grep -q KEY_VOLUMEUP "$choice_events" 2>/dev/null; then container_choice=full; break; fi
    if grep -q KEY_VOLUMEDOWN "$choice_events" 2>/dev/null; then container_choice=skip; break; fi
    [ "$(date +%s)" -lt "$choice_deadline" ] || { ui_print "无按键输入：默认不下载完整档容器。"; break; }
  done
  rm -f "$choice_events"
  if [ "$container_choice" = full ]; then
    ui_print "已选择：首次开机后台下载完整档容器（日志见 /data/adb/fls-go-native/container-install.log）。"
    printf 'full\n' >"$MODPATH/container-choice" || abort "无法记录音量键选择"
    set_perm "$MODPATH/container-choice" 0 0 0644 || abort "无法设置选择文件权限"
  fi
else
  ui_print "（本环境未提供 getevent，跳过音量键选择；默认不下载完整档容器。）"
fi

#!/system/bin/sh

MODDIR=$(cd "${0%/*}" && pwd -P) || exit 1
[ ! -e "$MODDIR/disable" ] && [ ! -e "$MODDIR/remove" ] || exit 0

umask 077
DATA=${FLS_GO_MODULE_DATA:-/data/adb/fls-go-native}
ROOTFS=${FLS_GO_MODULE_ROOTFS:-/data/linux/fls-go}
export HOME="$DATA/home" TMPDIR="$DATA/tmp" FLS_GO_RUNTIME=android-module
unset FLS_GO_LISTEN
mkdir -p "$HOME" "$TMPDIR" && chmod 700 "$DATA" "$HOME" "$TMPDIR" || exit 1
cd "$DATA" || exit 1

# 脚本运行环境：面板把模块随包的锁定 rootfs 解包到 /data/linux/fls-go。
# 旧版本曾把它放在模块数据目录内，检测到旧位置时一次性迁移（同一 /data 分区）。
export FLS_GO_CHROOT="$ROOTFS" FLS_GO_MODULE_DIR="$MODDIR"
if [ ! -e "$ROOTFS" ] && [ -d "$DATA/rootfs" ]; then
  mkdir -p /data/linux 2>/dev/null && mv "$DATA/rootfs" "$ROOTFS" 2>/dev/null || :
fi
# 开机重新挂上 rootfs 需要的入口（面板运行时也会按需补挂）。
if [ -f "$ROOTFS/etc/debian_version" ]; then
  mkdir -p "$ROOTFS$DATA" "$ROOTFS/proc" "$ROOTFS/sys" 2>/dev/null
  grep -q " $ROOTFS$DATA " /proc/mounts 2>/dev/null || mount --bind "$DATA" "$ROOTFS$DATA" 2>/dev/null || :
  grep -q " $ROOTFS/proc " /proc/mounts 2>/dev/null || mount -t proc proc "$ROOTFS/proc" 2>/dev/null || :
  grep -q " $ROOTFS/sys " /proc/mounts 2>/dev/null || mount -t sysfs sysfs "$ROOTFS/sys" 2>/dev/null || :
fi

# 音量键选择了完整档：首次开机后台安装 proot 容器（加速源回退+直连），不阻塞面板启动。
if [ ! -f "$DATA/container-runtime.proot" ] && [ -f "$MODDIR/container-choice" ] && [ "$(cat "$MODDIR/container-choice" 2>/dev/null)" = full ]; then
  mv -f "$MODDIR/container-choice" "$DATA/container-choice.done" 2>/dev/null || rm -f "$MODDIR/container-choice"
  sh "$MODDIR/container-install.sh" full </dev/null >/dev/null 2>&1 &
fi

if [ ! -e listen-address ]; then
  # 旧版本模块只监听本机；升级后保持原有设置，避免放宽访问面。
  if [ -f data/panel.sqlite ]; then default=127.0.0.1:5700; else default=0.0.0.0:5700; fi
  (set -C; printf '%s\n' "$default" >listen-address) 2>/dev/null || [ -f listen-address ] || exit 1
fi
exec "$MODDIR/fls-go" serve --data-dir "$DATA" >>"$DATA/service.log" 2>&1

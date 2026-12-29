#!/system/bin/sh

MODDIR=$(cd "${0%/*}" && pwd -P) || exit 1
[ ! -e "$MODDIR/disable" ] && [ ! -e "$MODDIR/remove" ] || exit 0

umask 077
DATA=/data/adb/fls-go-native
export HOME="$DATA/home" TMPDIR="$DATA/tmp" FLS_GO_RUNTIME=android-module
unset FLS_GO_LISTEN
mkdir -p "$HOME" "$TMPDIR" && chmod 700 "$DATA" "$HOME" "$TMPDIR" || exit 1
cd "$DATA" || exit 1

# Script runtime environment: the panel provisions "$DATA/rootfs" from the
# locked rootfs.tar.gz shipped in this module. Re-attach its mounts after each
# boot when it already exists; the panel repairs mounts on demand as well.
export FLS_GO_CHROOT="$DATA/rootfs" FLS_GO_MODULE_DIR="$MODDIR"
ROOTFS="$DATA/rootfs"
if [ -f "$ROOTFS/etc/debian_version" ]; then
  mkdir -p "$ROOTFS$DATA" "$ROOTFS/proc" "$ROOTFS/sys" 2>/dev/null
  grep -q " $ROOTFS$DATA " /proc/mounts 2>/dev/null || mount --bind "$DATA" "$ROOTFS$DATA" 2>/dev/null || :
  grep -q " $ROOTFS/proc " /proc/mounts 2>/dev/null || mount -t proc proc "$ROOTFS/proc" 2>/dev/null || :
  grep -q " $ROOTFS/sys " /proc/mounts 2>/dev/null || mount -t sysfs sysfs "$ROOTFS/sys" 2>/dev/null || :
fi

if [ ! -e listen-address ]; then
  # Older module releases listened only on this device. Keep that after an update.
  if [ -f data/panel.sqlite ]; then default=127.0.0.1:5700; else default=0.0.0.0:5700; fi
  (set -C; printf '%s\n' "$default" >listen-address) 2>/dev/null || [ -f listen-address ] || exit 1
fi
exec "$MODDIR/fls-go" serve --data-dir "$DATA" >>"$DATA/service.log" 2>&1

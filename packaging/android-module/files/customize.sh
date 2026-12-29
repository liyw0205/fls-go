#!/system/bin/sh

SKIPUNZIP=1
[ "$BOOTMODE" = true ] || abort "Install from the Magisk or KernelSU app"
[ "$ARCH" = arm64 ] || abort "FLS Go requires 64-bit ARM Android"

# The manager already extracted and is sourcing customize.sh; do not replace it.
set_perm "$MODPATH" 0 0 0755 || abort "Cannot protect module directory"
for file in module.prop service.sh action.sh uninstall.sh fls-go rootfs.tar.gz rootfs.json ANDROID.md RUNNING.md LICENSE THIRD_PARTY_NOTICES; do
  unzip -p "$ZIPFILE" "$file" >"$MODPATH/$file" || abort "Cannot extract $file"
  case "$file" in
    *.sh|fls-go) mode=0755 ;;
    *) mode=0644 ;;
  esac
  set_perm "$MODPATH/$file" 0 0 "$mode" || abort "Cannot set permissions for $file"
done
"$MODPATH/fls-go" version >/dev/null || abort "The native FLS Go executable could not run on this device"
ui_print "FLS Go installed. Reboot to start the native service."
ui_print "On this device: http://127.0.0.1:5700/ (unless you set a different port)."
ui_print "New installs allow other devices to connect. Use only on a trusted network."
ui_print "To restrict access, run action.sh local in an authorized root shell."
ui_print "A locked Debian rootfs is bundled for the chroot script runtime."
ui_print "Install it after boot from the panel Dependencies page (no download needed)."

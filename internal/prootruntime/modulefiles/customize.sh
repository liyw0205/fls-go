SKIPUNZIP=1

[ "$BOOTMODE" = true ] || abort "Install from the Magisk or KernelSU app"
[ "$ARCH" = arm64 ] || abort "FLS Go module requires arm64"
umask 077
mkdir -p "$MODPATH" || abort "Cannot create module directory"
chmod 700 "$MODPATH" || abort "Cannot protect module directory"
# The bootstrap, like customize.sh itself, is trusted as part of the input ZIP.
unzip -p "$ZIPFILE" fls-goctl > "$MODPATH/fls-goctl" || abort "Cannot extract bootstrap"
chmod 700 "$MODPATH/fls-goctl" || abort "Cannot prepare bootstrap"
"$MODPATH/fls-goctl" proot install-module --archive "$ZIPFILE" --module-dir "$MODPATH" --expected-deployment-sha256 current --json || abort "Installation not confirmed; preserve the original deployment for explicit recovery"
ui_print "FLS Go installed and stopped. Reboot to start."

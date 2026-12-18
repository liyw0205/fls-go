#!/system/bin/sh
MODDIR=${0%/*}
[ ! -e "$MODDIR/disable" ] && [ ! -e "$MODDIR/remove" ] || exit 0
exec "$MODDIR/fls-goctl" proot module-supervise --module-dir "$MODDIR" --json

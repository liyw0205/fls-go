#!/system/bin/sh
MODDIR=${0%/*}
[ ! -e "$MODDIR/disable" ] && [ ! -e "$MODDIR/remove" ] || exit 0
exec "$MODDIR/fls-go" proot module-supervise --module-dir "$MODDIR" --json

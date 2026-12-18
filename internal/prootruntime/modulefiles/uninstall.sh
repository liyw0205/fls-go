#!/system/bin/sh
MODDIR=${0%/*}
# Independent runtime, rollback evidence and user data are intentionally retained.
exec "$MODDIR/fls-goctl" proot module-stop --module-dir "$MODDIR" --json

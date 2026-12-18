#!/system/bin/sh
MODDIR=${0%/*}
case "${1:-status}" in
  status) exec "$MODDIR/fls-goctl" proot module-status --module-dir "$MODDIR" --json ;;
  start) exec "$MODDIR/fls-goctl" proot module-supervise --module-dir "$MODDIR" --json ;;
  stop) exec "$MODDIR/fls-goctl" proot module-stop --module-dir "$MODDIR" --json ;;
  *) exit 2 ;;
esac

#!/system/bin/sh

MODDIR=${0%/*}
# The root manager removes the module files; keep business data for reinstall.
exec sh "$MODDIR/action.sh" stop

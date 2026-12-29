#!/bin/sh
set -eu

runtime=/data/runtime
set --
while IFS= read -r pkg; do
  [ -n "$pkg" ] || continue
  case "$pkg" in -*) exit 1 ;; esac
  set -- "$@" "$pkg"
done < "$runtime/apk-world"

if ! /sbin/apk --no-network --cache-dir "$runtime/apk-cache" add "$@"; then
  echo 'fls-go: some cached packages are missing; trying the Alpine repositories.' >&2
  /sbin/apk --cache-dir "$runtime/apk-cache" --timeout 20 add "$@"
fi

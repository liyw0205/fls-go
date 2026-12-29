#!/bin/sh
set -eu

# Cache signed packages and indexes used by runtime installations for rebuilds.
case "${1:-}" in
  add|del)
    action=$1
    shift
    runtime=/data/runtime
    [ "${1:-}" != --no-cache ] || shift
    umask 077
    mkdir -p "$runtime/apk-cache"
    /sbin/apk --cache-dir "$runtime/apk-cache" --timeout 20 "$action" "$@"
    tmp=$(mktemp "$runtime/apk-world.XXXXXXXX")
    trap 'rm -f -- "$tmp"' EXIT
    cp /etc/apk/world "$tmp"
    mv -f -- "$tmp" "$runtime/apk-world"
    /usr/local/libexec/fls-go/python-env
    ;;
  *) exec /sbin/apk "$@" ;;
esac

#!/bin/sh
set -eu

if [ "${1:-}" = serve ]; then
  umask 077
  runtime=/data/runtime
  mkdir -p "$runtime/apk-cache" "$runtime/npm"
  if [ -s "$runtime/apk-world" ] && ! cmp -s "$runtime/apk-world" /etc/apk/world; then
    if ! /usr/local/libexec/fls-go/restore-runtime; then
      echo 'fls-go: could not restore saved container runtimes; check the runtime cache and image version.' >&2
      exit 1
    fi
  fi
  /usr/local/libexec/fls-go/python-env
fi

exec /usr/local/bin/fls-go "$@"

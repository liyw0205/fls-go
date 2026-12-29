#!/bin/sh
set -eu

[ -x /usr/bin/python3 ] || exit 0
venv=/data/runtime/python
if [ ! -x "$venv/bin/python3" ] || ! "$venv/bin/python3" -m pip --version >/dev/null 2>&1; then
  /usr/bin/python3 -m venv "$venv"
fi

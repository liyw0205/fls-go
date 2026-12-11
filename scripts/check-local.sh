#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
GO=${GO:-go}
GOFMT=${GOFMT:-gofmt}

if [ ! -x web/node_modules/.bin/vue-tsc ]; then
  printf '%s\n' 'Web dependencies are missing; run npm --prefix web ci once.' >&2
  exit 2
fi

printf '%s\n' 'Checking whitespace and Go formatting...'
git diff --check
git diff --cached --check
unformatted=$(git ls-files -co --exclude-standard --deduplicate -z -- '*.go' | xargs -0 sh -ec '
  formatter=$1
  shift
  for file do
    if [ -f "$file" ]; then
      "$formatter" -l "$file"
    fi
  done
' sh "$GOFMT")
if [ -n "$unformatted" ]; then
  printf '%s\n' "$unformatted" >&2
  exit 1
fi

printf '%s\n' 'Checking Web types and unit tests...'
npm --prefix web run typecheck
npm --prefix web run test
npm --prefix web run build

printf '%s\n' 'Checking workflow contracts...'
node --test tests/workflows.test.mjs

if [ "$#" -eq 0 ]; then
  set -- ./...
fi
printf 'Running Go tests for: %s\n' "$*"
"$GO" test -p 1 "$@"

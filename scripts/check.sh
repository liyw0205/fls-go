#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
GO=${GO:-go}

npm --prefix web ci
npm --prefix web run typecheck
npm --prefix web run test
npm --prefix web run build
"$GO" test -count=1 ./...
"$GO" vet ./...
node --test tests/workflows.test.mjs tests/release.test.mjs tests/publisher.test.mjs tests/smoke.test.mjs tests/installer.test.mjs

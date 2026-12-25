#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT/web"

# Read-only frontend checks, independent of Go check.sh; requires Node.js 22.22+.
# Reuse locked dependencies when package-lock.json matches the last successful install;
# do not rewrite source, generated types, or files other than build output.
if [ ! -x node_modules/.bin/tsc ] || ! cmp -s package-lock.json node_modules/.check-package-lock.json; then
  npm ci --no-audit --no-fund
  cp package-lock.json node_modules/.check-package-lock.json
fi
npm run api:check
npm test
npm run build

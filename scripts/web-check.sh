#!/usr/bin/env bash
set -euo pipefail

MODE="all"
case "${1:-}" in
  "")
    [ "$#" -eq 0 ] || { echo "Usage: bash scripts/web-check.sh [--test-only|--build-only]" >&2; exit 2; }
    ;;
  --test-only)
    [ "$#" -eq 1 ] || { echo "Usage: bash scripts/web-check.sh [--test-only|--build-only]" >&2; exit 2; }
    MODE="test-only"
    ;;
  --build-only)
    [ "$#" -eq 1 ] || { echo "Usage: bash scripts/web-check.sh [--test-only|--build-only]" >&2; exit 2; }
    MODE="build-only"
    ;;
  -h|--help)
    echo "Usage: bash scripts/web-check.sh [--test-only|--build-only]"
    exit 0
    ;;
  *)
    echo "Usage: bash scripts/web-check.sh [--test-only|--build-only]" >&2
    exit 2
    ;;
esac

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT/web"

# Read-only frontend checks, independent of Go check.sh; requires Node.js ^22.22.2, ^24.15.0, or >=26.0.0.
# Reuse locked dependencies when package-lock.json matches the last successful install;
# do not rewrite source, generated types, or files other than build output.
if [ ! -x node_modules/.bin/tsc ] || ! cmp -s package-lock.json node_modules/.check-package-lock.json; then
  npm ci --no-audit --no-fund
  cp package-lock.json node_modules/.check-package-lock.json
fi

run_vitest() {
  local max_workers="${MORNING_VITEST_MAX_WORKERS:-}"
  if [ -z "$max_workers" ]; then
    case "${CI:-}" in
      true|1) ;;
      *) max_workers=6 ;;
    esac
  fi
  if [ -n "$max_workers" ]; then
    npm test -- --maxWorkers="$max_workers"
  else
    npm test
  fi
}

case "$MODE" in
  all)
    npm run api:check
    run_vitest
    npm run build
    ;;
  test-only)
    run_vitest
    ;;
  build-only)
    npx vite build
    ;;
esac

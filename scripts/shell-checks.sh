#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
if [ -z "${E2E_BUILD_STATE:-}" ] || [ ! -f "$E2E_BUILD_STATE" ]; then
  echo 'shell-checks.sh: E2E_BUILD_STATE must identify the candidate runtime image' >&2
  exit 2
fi
{ IFS= read -r IMAGE; IFS= read -r PLATFORM; } < "$E2E_BUILD_STATE"
PLAYWRIGHT="mcr.microsoft.com/playwright:v$(node -p 'require("./web/package-lock.json").packages["node_modules/@playwright/test"].version')-noble"
WORK="$(mktemp -d /tmp/morning-shell-checks.XXXXXX)"
DEPS="${WORK##*/}"
NPM_CACHE="$(npm config get cache)"
RUNTIME=""
cleanup() {
  if [ -n "$RUNTIME" ]; then docker rm "$RUNTIME" >/dev/null 2>&1 || true; fi
  docker volume rm "$DEPS" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

RUNTIME="$(docker create --platform "$PLATFORM" "$IMAGE")"
docker cp "$RUNTIME:/usr/local/bin/morning" "$WORK/morning"
docker rm "$RUNTIME" >/dev/null
RUNTIME=""
docker volume create "$DEPS" >/dev/null
docker run --rm --init --platform "$PLATFORM" --network none -w /work/web \
  -v "$ROOT/web:/work/web:ro" -v "$NPM_CACHE:/root/.npm:ro" -v "$DEPS:/work/web/node_modules" \
  "$PLAYWRIGHT" npm ci --offline --no-audit --no-fund
docker run --rm --init --platform "$PLATFORM" --network none --shm-size=1g -w /work \
  -v "$ROOT:/work:ro" -v "$DEPS:/work/web/node_modules:ro" -v "$WORK/morning:/morning:ro" -e TZ=Asia/Shanghai \
  "$PLAYWRIGHT" bash web/shell-checks/run.sh /morning "$@"

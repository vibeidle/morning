#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
if [ "$#" -eq 0 ] || [ ! -x "$1" ]; then
  echo 'Usage: bash web/shell-checks/run.sh <production binary> [name.spec.ts...]' >&2
  exit 2
fi
BINARY="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
shift
export TZ=Asia/Shanghai NO_PROXY=localhost,127.0.0.1 no_proxy=localhost,127.0.0.1
KEY=sk-shell-checks-disposable
PEER_KEY=sk-shell-checks-peer-disposable
HOME_DIR=""
PEER_DIR=""
PID=""
PEER_PID=""
cleanup() {
  for process in "$PID" "$PEER_PID"; do
    if [ -n "$process" ]; then
      kill "$process" 2>/dev/null || true
      wait "$process" 2>/dev/null || true
    fi
  done
  for directory in "$HOME_DIR" "$PEER_DIR"; do
    if [ -n "$directory" ]; then rm -rf "$directory"; fi
  done
  HOME_DIR="" PEER_DIR="" PID="" PEER_PID=""
}
trap cleanup EXIT
trap 'exit 130' INT TERM

start_instance() {
  local directory="$1" key="$2"
  env -i PATH="$PATH" HOME="$directory" MORNING_HOME="$directory" TZ=Asia/Shanghai \
    MORNING_HTTP_ADDR=127.0.0.1:0 MORNING_ADMIN_KEY="$key" MORNING_LOG_DIR= \
    "$BINARY" server >"$directory/server.log" 2>&1 &
  INSTANCE_PID=$!
}
instance_origin() {
  local directory="$1" process="$2" address
  for _ in $(seq 1 120); do
    if ! kill -0 "$process" 2>/dev/null; then break; fi
    if address=$(curl -q --noproxy '*' -fsS --max-time 1 --unix-socket "$directory/run/daemon.sock" \
      -H 'X-Morning-CLI-Protocol: 1' http://localhost/v1/browser-address 2>/dev/null); then
      node -e 'console.log(JSON.parse(process.argv[1]).data.url.replace(/\/$/, ""))' "$address"
      return
    fi
    sleep 0.25
  done
  cat "$directory/server.log" >&2
  echo 'shell checks: disposable server did not become ready' >&2
  return 1
}

failed=0
ran=0
for spec in web/shell-checks/*.spec.ts; do
  name="${spec##*/}"
  if [ "$#" -gt 0 ]; then
    selected=0
    for requested in "$@"; do
      if [ "$name" = "$requested" ]; then selected=1; break; fi
    done
    if [ "$selected" -eq 0 ]; then continue; fi
  fi
  ran=1
  printf 'shell-checks: running %s\n' "$name"
  HOME_DIR="$(mktemp -d /tmp/morning-shell-checks.XXXXXX)"
  start_instance "$HOME_DIR" "$KEY"
  PID="$INSTANCE_PID"
  SHELL_BASE_URL="$(instance_origin "$HOME_DIR" "$PID")"
  export MORNING_HOME="$HOME_DIR" SHELL_BASE_URL E2E_ADMIN_KEY="$KEY"
  unset SHELL_PEER_URL E2E_PEER_ADMIN_KEY
  if [ "$name" = admin-language.spec.ts ]; then
    PEER_DIR="$(mktemp -d /tmp/morning-shell-checks-peer.XXXXXX)"
    start_instance "$PEER_DIR" "$PEER_KEY"
    PEER_PID="$INSTANCE_PID"
    SHELL_PEER_URL="$(instance_origin "$PEER_DIR" "$PEER_PID")"
    export SHELL_PEER_URL E2E_PEER_ADMIN_KEY="$PEER_KEY"
  fi
  if [ "$name" = assistant.spec.ts ]; then
    export ASSISTANT_FIXTURE_OUT="$HOME_DIR/assistant-fixture.json"
  fi
  node web/shell-checks/setup.mjs "$name"
  if [ "$name" = plain-library.spec.ts ] || [ "$name" = navigation-history.spec.ts ]; then python3 scripts/testdata/plain_library.py; fi
  if (cd web && ./node_modules/.bin/playwright test -c shell-checks/playwright.config.ts "shell-checks/$name"); then
    printf 'shell-checks: passed %s\n' "$name"
  else
    printf 'shell-checks: failed %s\n' "$name" >&2
    failed=1
  fi
  cleanup
done
if [ "$ran" -eq 0 ]; then echo "shell checks: no matching specs: $*" >&2; exit 2; fi
exit "$failed"

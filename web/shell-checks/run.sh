#!/usr/bin/env bash
set -euo pipefail

SCRIPT_PATH="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

usage() {
  echo 'Usage: bash web/shell-checks/run.sh <production binary> [name.spec.ts...]' >&2
}

SINGLE_MODE=0
if [ "${1:-}" = "--single" ]; then
  SINGLE_MODE=1
  shift
fi

if [ "$#" -eq 0 ] || [ ! -x "$1" ]; then
  usage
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
SPEC_NAME=""
SPEC_START=0
SPEC_LOG=""
SPEC_PASSED=0
SINGLE_DIRECT=0

cleanup_single() {
  local exit_status=$?
  trap - EXIT
  for process in "$PID" "$PEER_PID"; do
    if [ -n "$process" ]; then
      kill "$process" 2>/dev/null || true
      wait "$process" 2>/dev/null || true
    fi
  done
  if [ -n "$SPEC_NAME" ] && [ "$SPEC_PASSED" -eq 0 ]; then
    local elapsed=$((SECONDS - SPEC_START))
    if [ -n "${SHELL_CHECKS_ARTIFACT_DIR:-}" ]; then
      local art_dir="$SHELL_CHECKS_ARTIFACT_DIR/$SPEC_NAME"
      rm -rf "$art_dir" 2>/dev/null || true
      mkdir -p "$art_dir" 2>/dev/null || true
      if [ -n "$SPEC_LOG" ] && [ -f "$SPEC_LOG" ]; then
        cp "$SPEC_LOG" "$art_dir/spec.log" 2>/dev/null || true
      fi
      if [ -n "$HOME_DIR" ] && [ -f "$HOME_DIR/server.log" ]; then
        cp "$HOME_DIR/server.log" "$art_dir/server.log" 2>/dev/null || true
      fi
      if [ -n "$PEER_DIR" ] && [ -f "$PEER_DIR/server.log" ]; then
        cp "$PEER_DIR/server.log" "$art_dir/peer-server.log" 2>/dev/null || true
      fi
      if [ -n "$HOME_DIR" ] && [ -d "$HOME_DIR/shell-results" ]; then
        cp -R "$HOME_DIR/shell-results" "$art_dir/shell-results" 2>/dev/null || true
      fi
    fi
    if [ -n "${SHELL_CHECKS_STATUS_DIR:-}" ] && [ -d "$SHELL_CHECKS_STATUS_DIR" ]; then
      : > "$SHELL_CHECKS_STATUS_DIR/$SPEC_NAME.fail" 2>/dev/null || true
    fi
    printf 'shell-checks: failed %s (%ss)\n' "$SPEC_NAME" "$elapsed" >&2
    local host_art_base="${SHELL_CHECKS_HOST_ARTIFACT_DIR:-${SHELL_CHECKS_ARTIFACT_DIR:-}}"
    if [ -n "$host_art_base" ]; then
      printf 'shell-checks: artifacts %s/%s\n' "$host_art_base" "$SPEC_NAME" >&2
    fi
    if [ -n "$SPEC_LOG" ] && [ -s "$SPEC_LOG" ]; then
      tail -n 40 "$SPEC_LOG" >&2 || true
    elif [ -n "$HOME_DIR" ] && [ -s "$HOME_DIR/server.log" ]; then
      tail -n 40 "$HOME_DIR/server.log" >&2 || true
    fi
    if [ "$SINGLE_DIRECT" -eq 1 ]; then
      printf 'shell-checks: summary total=1 passed=0 failed=1 wall=%ss jobs=1\n' "$elapsed"
    fi
  fi
  for directory in "$HOME_DIR" "$PEER_DIR"; do
    if [ -n "$directory" ]; then rm -rf "$directory" 2>/dev/null || true; fi
  done
  HOME_DIR="" PEER_DIR="" PID="" PEER_PID=""
  return "$exit_status"
}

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

run_single_spec() {
  local name="$1"
  trap cleanup_single EXIT
  trap 'exit 130' INT TERM

  SPEC_NAME="$name"
  SPEC_START=$SECONDS
  SPEC_PASSED=0
  HOME_DIR="$(mktemp -d /tmp/morning-shell-checks.XXXXXX)"
  SPEC_LOG="$HOME_DIR/spec.log"
  : > "$SPEC_LOG"

  start_instance "$HOME_DIR" "$KEY"
  PID="$INSTANCE_PID"
  SHELL_BASE_URL="$(instance_origin "$HOME_DIR" "$PID" 2>>"$SPEC_LOG")"
  export MORNING_HOME="$HOME_DIR" SHELL_BASE_URL E2E_ADMIN_KEY="$KEY"
  unset SHELL_PEER_URL E2E_PEER_ADMIN_KEY ASSISTANT_FIXTURE_OUT

  if [ "$name" = admin-language.spec.ts ]; then
    PEER_DIR="$(mktemp -d /tmp/morning-shell-checks-peer.XXXXXX)"
    start_instance "$PEER_DIR" "$PEER_KEY"
    PEER_PID="$INSTANCE_PID"
    SHELL_PEER_URL="$(instance_origin "$PEER_DIR" "$PEER_PID" 2>>"$SPEC_LOG")"
    export SHELL_PEER_URL E2E_PEER_ADMIN_KEY="$PEER_KEY"
  fi
  if [ "$name" = assistant.spec.ts ]; then
    export ASSISTANT_FIXTURE_OUT="$HOME_DIR/assistant-fixture.json"
  fi

  node web/shell-checks/setup.mjs "$name" >>"$SPEC_LOG" 2>&1
  if [ "$name" = plain-library.spec.ts ] || [ "$name" = navigation-history.spec.ts ]; then
    python3 scripts/testdata/plain_library.py >>"$SPEC_LOG" 2>&1
  fi
  (cd web && ./node_modules/.bin/playwright test -c shell-checks/playwright.config.ts "shell-checks/$name") >>"$SPEC_LOG" 2>&1

  SPEC_PASSED=1
  local elapsed=$((SECONDS - SPEC_START))
  if [ -n "${SHELL_CHECKS_STATUS_DIR:-}" ] && [ -d "$SHELL_CHECKS_STATUS_DIR" ]; then
    : > "$SHELL_CHECKS_STATUS_DIR/$SPEC_NAME.pass"
  fi
  printf 'shell-checks: passed %s (%ss)\n' "$name" "$elapsed"
  if [ "$SINGLE_DIRECT" -eq 1 ]; then
    printf 'shell-checks: summary total=1 passed=1 failed=0 wall=%ss jobs=1\n' "$elapsed"
  fi
}

if [ "$SINGLE_MODE" -eq 1 ]; then
  if [ "$#" -ne 1 ]; then
    echo 'Usage: bash web/shell-checks/run.sh --single <production binary> <name.spec.ts>' >&2
    exit 2
  fi
  spec_name="${1##*/}"
  if [ "$spec_name" != "$1" ] || [ ! -f "web/shell-checks/$spec_name" ]; then
    echo "shell checks: unknown spec: $1" >&2
    exit 2
  fi
  run_single_spec "$spec_name"
  exit 0
fi

JOBS="${SHELL_CHECKS_JOBS:-4}"
case "$JOBS" in
  ''|*[!0-9]*)
    echo "shell-checks: SHELL_CHECKS_JOBS must be a positive integer, got: $JOBS" >&2
    exit 2
    ;;
esac
JOBS=$((10#$JOBS))
if [ "$JOBS" -lt 1 ]; then
  echo "shell-checks: SHELL_CHECKS_JOBS must be a positive integer, got: $JOBS" >&2
  exit 2
fi

specs=()
for spec in web/shell-checks/*.spec.ts; do
  name="${spec##*/}"
  if [ "$#" -gt 0 ]; then
    selected=0
    for requested in "$@"; do
      if [ "$name" = "$requested" ]; then selected=1; break; fi
    done
    if [ "$selected" -eq 0 ]; then continue; fi
  fi
  specs+=("$name")
done
if [ "${#specs[@]}" -eq 0 ]; then
  echo "shell checks: no matching specs: $*" >&2
  exit 2
fi

if [ "${#specs[@]}" -eq 1 ]; then
  SINGLE_DIRECT=1
  run_single_spec "${specs[0]}"
  exit 0
fi

STATUS_DIR="$(mktemp -d /tmp/morning-shell-checks-status.XXXXXX)"
cleanup_outer() {
  rm -rf "$STATUS_DIR" 2>/dev/null || true
}
trap cleanup_outer EXIT
trap 'exit 130' INT TERM

export SHELL_CHECKS_STATUS_DIR="$STATUS_DIR"
WALL_START=$SECONDS
run_status=0
if [ "$JOBS" -eq 1 ]; then
  for name in "${specs[@]}"; do
    bash "$SCRIPT_PATH" --single "$BINARY" "$name" || run_status=$?
  done
else
  printf '%s\0' "${specs[@]}" | xargs -0 -n 1 -P "$JOBS" bash "$SCRIPT_PATH" --single "$BINARY" || run_status=$?
fi

passed=0
failed=0
for name in "${specs[@]}"; do
  if [ -f "$STATUS_DIR/$name.pass" ]; then
    passed=$((passed + 1))
  else
    failed=$((failed + 1))
  fi
done
printf 'shell-checks: summary total=%s passed=%s failed=%s wall=%ss jobs=%s\n' \
  "${#specs[@]}" "$passed" "$failed" "$((SECONDS - WALL_START))" "$JOBS"
if [ "$failed" -gt 0 ] || [ "$run_status" -ne 0 ]; then
  exit 1
fi
exit 0

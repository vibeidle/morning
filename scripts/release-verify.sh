#!/usr/bin/env bash
# Full local pre-tag release verification with a commit-bound receipt.
set -u

usage() {
  cat <<'USAGE'
Usage:
  bash scripts/release-verify.sh [--plan] [--allow-unmerged]

  --plan            Print all 10 verification steps without running pre-checks or tests
  --allow-unmerged  Allow verifying a commit that is not yet an ancestor of origin/main
USAGE
}

PLAN=0
ALLOW_UNMERGED=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --plan) PLAN=1 ;;
    --allow-unmerged) ALLOW_UNMERGED=1 ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
  shift
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)" || exit 1
cd "$ROOT" || exit 1
. scripts/candidate-lock.sh || exit 1
candidate_lock_init || exit 1

check_postgres_ready() (
  local requested="${MORNING_TEST_POSTGRES_DSN:-}" exports network project
  if ! exports="$(bash scripts/testenv.sh env)" || [ -z "$exports" ]; then
    echo 'release-verify.sh: PostgreSQL 18 testenv is not ready.' >&2
    echo 'Run: bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
  eval "$exports"
  if [ "$requested" != "${MORNING_TEST_POSTGRES_DSN:-}" ]; then
    echo 'release-verify.sh: PostgreSQL rounds require this workspace testenv DSN.' >&2
    echo 'Run: bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
  if ! network="$(bash scripts/testenv.sh network)" || [ -z "$network" ]; then
    echo 'release-verify.sh: cannot determine this workspace testenv Compose network.' >&2
    echo 'Run: bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
  project="${network%_default}"
  if ! docker compose -p "$project" -f scripts/testenv.compose.yaml exec -T pg pg_isready -U postgres -d morning_test >/dev/null 2>&1; then
    echo 'release-verify.sh: PostgreSQL test instance is not ready to accept connections.' >&2
    echo 'Run: bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
)

WORK=""
FAILED=0
cleanup() {
  if [ -n "$WORK" ] && [ -d "$WORK" ]; then
    if [ -f "$WORK/e2e-build" ] && [ "${E2E_KEEP_STACK:-0}" != 1 ]; then
      local image
      IFS= read -r image < "$WORK/e2e-build"
      docker image rm -f "$image" >/dev/null 2>&1 || true
    fi
    if [ "$FAILED" -eq 0 ]; then
      rm -rf "$WORK"
    else
      printf 'Raw failure logs: %s\n' "$WORK"
    fi
  fi
  candidate_lock_release
}
trap cleanup EXIT
trap 'FAILED=1; exit 130' INT TERM

if [ "$PLAN" -eq 0 ]; then
  candidate_lock_acquire || exit 1
  TREE_STATUS="$(git status --porcelain --untracked-files=all)" || exit 1
  if [ -n "$TREE_STATUS" ]; then
    echo 'release-verify.sh: clean working tree is required; commit or clean changes first' >&2
    exit 1
  fi
  HEAD_SHA="$(git rev-parse HEAD)" || exit 1
  SHORT_SHA="$(git rev-parse --short HEAD)" || exit 1
  if [ "$ALLOW_UNMERGED" -eq 0 ]; then
    if ! git rev-parse --verify --quiet origin/main >/dev/null 2>&1; then
      echo 'release-verify.sh: origin/main ref not found; fetch origin/main or pass --allow-unmerged' >&2
      exit 1
    fi
    if ! git merge-base --is-ancestor "$HEAD_SHA" origin/main; then
      echo 'release-verify.sh: HEAD is not an ancestor of origin/main; merge to main first or pass --allow-unmerged' >&2
      exit 1
    fi
  fi
  check_postgres_ready || exit 1
  WORK="$(mktemp -d "${TMPDIR:-/tmp}/morning-release-verify.XXXXXX")" || exit 1
  : > "$WORK/summary"
  E2E_BUILD_STATE_PATH="$WORK/e2e-build"
  ARTIFACTS="$ROOT/web/e2e-artifacts/${WORK##*/}"
  SHELL_CHECKS_ARTIFACTS="$WORK/shell-checks"
  printf 'Startup load: %s\n' "$(LC_ALL=C uptime)"
else
  HEAD_SHA="$(git rev-parse HEAD)" || exit 1
  SHORT_SHA="$(git rev-parse --short HEAD)" || exit 1
  DISPLAY_WORK="<work>"
  E2E_BUILD_STATE_PATH="$DISPLAY_WORK/e2e-build"
  ARTIFACTS="$DISPLAY_WORK/e2e-artifacts"
  SHELL_CHECKS_ARTIFACTS="$DISPLAY_WORK/shell-checks"
fi

START=$SECONDS
STEP=0

printf 'Release verification   HEAD: %s (%s)\n' "$SHORT_SHA" "$HEAD_SHA"

run_step() {
  local label="$1"
  shift
  STEP=$((STEP + 1))
  printf '\n[%d/10] %s: %s\n' "$STEP" "$label" "$*"
  [ "$PLAN" -eq 0 ] || return 0
  local log="$WORK/$STEP-$label.log" start=$SECONDS status=0
  "$@" > "$log" 2>&1 || status=$?
  cat "$log"
  local elapsed=$((SECONDS - start))
  printf '%s: exit=%s wall=%ss\n' "$label" "$status" "$elapsed" | tee -a "$WORK/summary"
  if [ "$status" -eq 0 ]; then
    case "$label" in
      e2e-sqlite) rm -rf "$ARTIFACTS/sqlite" ;;
      e2e-postgres) rm -rf "$ARTIFACTS/postgres" ;;
      shell-checks) rm -rf "$SHELL_CHECKS_ARTIFACTS" ;;
    esac
  else
    FAILED=1
    printf '  log: %s\n' "$log" >> "$WORK/summary"
    if [ "$label" = shell-checks ] && [ -n "${SHELL_CHECKS_ARTIFACTS:-}" ]; then
      printf '  artifacts: %s\n' "$SHELL_CHECKS_ARTIFACTS" >> "$WORK/summary"
    fi
  fi
}

RACE_CORE_PKGS="./internal/morning/service/channel ./internal/morning/service/link ./internal/morning/service/task ./internal/morning/service/events ./internal/morning/service/chat ./internal/morning/service/pipeline ./internal/workflow/... ./pkg/channel/... ./pkg/tunnel/..."

run_step static bash scripts/check.sh --static-only
run_step unit bash scripts/test.sh unit
run_step integration bash scripts/test.sh integration
run_step race-core env -u MORNING_TEST_POSTGRES_DSN -u MORNING_TEST_REQUIRE_POSTGRES GORACE=atexit_sleep_ms=0 go test -count=1 -race -p=4 -parallel=4 -timeout=3m $RACE_CORE_PKGS
run_step load bash scripts/test.sh load --postgres
run_step web bash -c 'bash scripts/web-check.sh --test-only && bash scripts/web-check.sh --build-only'
run_step e2e-sqlite env E2E_DATABASE=sqlite E2E_BUILD_STATE="$E2E_BUILD_STATE_PATH" E2E_ARTIFACT_DIR="$ARTIFACTS/sqlite" bash scripts/web-e2e.sh
run_step e2e-postgres env E2E_DATABASE=postgres E2E_BUILD_STATE="$E2E_BUILD_STATE_PATH" E2E_ARTIFACT_DIR="$ARTIFACTS/postgres" bash scripts/web-e2e.sh
run_step shell-checks env E2E_BUILD_STATE="$E2E_BUILD_STATE_PATH" SHELL_CHECKS_ARTIFACT_DIR="$SHELL_CHECKS_ARTIFACTS" bash scripts/shell-checks.sh
run_step release-selftest bash scripts/release-selftest.sh

if [ "$PLAN" -eq 1 ]; then
  exit 0
fi

rmdir "$ARTIFACTS" 2>/dev/null || true
if [ -d "$ARTIFACTS" ]; then printf 'E2E failure artifacts: %s\n' "$ARTIFACTS"; fi
if [ -d "$SHELL_CHECKS_ARTIFACTS" ]; then printf 'Shell-checks failure artifacts: %s\n' "$SHELL_CHECKS_ARTIFACTS"; fi

if [ "$FAILED" -eq 0 ]; then
  CURRENT_HEAD_SHA="$(git rev-parse HEAD)" || exit 1
  if [ "$CURRENT_HEAD_SHA" != "$HEAD_SHA" ]; then
    printf 'release-verify.sh: HEAD changed during verification (started at %s, now %s); refusing to write receipt\n' "$HEAD_SHA" "$CURRENT_HEAD_SHA" >&2
    FAILED=1
  fi
  CURRENT_TREE_STATUS="$(git status --porcelain --untracked-files=all)" || exit 1
  if [ -n "$CURRENT_TREE_STATUS" ]; then
    echo 'release-verify.sh: working tree became dirty during verification; refusing to write receipt' >&2
    FAILED=1
  fi
  if [ "$FAILED" -eq 0 ] && [ "$ALLOW_UNMERGED" -eq 0 ]; then
    if ! git rev-parse --verify --quiet origin/main >/dev/null 2>&1 || ! git merge-base --is-ancestor "$HEAD_SHA" origin/main; then
      echo 'release-verify.sh: HEAD is no longer an ancestor of origin/main; refusing to write receipt' >&2
      FAILED=1
    fi
  fi
fi

TOTAL_WALL=$((SECONDS - START))
printf '\nStep summary:\n'
cat "$WORK/summary"
printf 'Wall time: %ss; overall exit code: %s\n' "$TOTAL_WALL" "$FAILED"

if [ "$FAILED" -eq 0 ]; then
  RECEIPT_DIR="$ROOT/.local/release-receipts"
  mkdir -p "$RECEIPT_DIR" || exit 1
  RECEIPT_PATH="$RECEIPT_DIR/$SHORT_SHA.txt"
  {
    printf 'commit: %s\n' "$HEAD_SHA"
    printf 'timestamp_utc: %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')"
    printf 'steps:\n'
    sed 's/^/  /' "$WORK/summary"
    printf 'total_wall_seconds: %s\n' "$TOTAL_WALL"
  } > "$RECEIPT_PATH" || exit 1
  printf 'Release verification receipt: %s\n' "$RECEIPT_PATH"
fi

exit "$FAILED"

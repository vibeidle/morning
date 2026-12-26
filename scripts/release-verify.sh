#!/usr/bin/env bash
# Full local pre-tag release verification with two-phase parallel lanes and a commit-bound receipt.
set -u

usage() {
  cat <<'USAGE'
Usage:
  bash scripts/release-verify.sh [--plan] [--allow-unmerged] [--with-load] [--no-retry]

  --plan            Print all verification steps (Phase 0 + Phase 1) without running pre-checks or tests
  --allow-unmerged  Allow verifying a commit that is not yet an ancestor of origin/main
  --with-load       Include the opt-in database load suite (bash scripts/test.sh load --postgres)
  --no-retry        Disable automatic solo retry for a single failed Phase 1 step
USAGE
}

PLAN=0
ALLOW_UNMERGED=0
WITH_LOAD=0
ALLOW_RETRY=1
while [ "$#" -gt 0 ]; do
  case "$1" in
    --plan) PLAN=1 ;;
    --allow-unmerged) ALLOW_UNMERGED=1 ;;
    --with-load) WITH_LOAD=1 ;;
    --no-retry) ALLOW_RETRY=0 ;;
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
ACTIVE_PIDS=""
INTERRUPTED=0

filter_live_pids() {
  local csv="" out="" p pid stat
  for p in "$@"; do
    [ -n "$p" ] || continue
    csv="${csv:+$csv,}$p"
  done
  [ -n "$csv" ] || return 0
  while read -r pid stat; do
    [ -n "$pid" ] || continue
    case "$stat" in
      ''|*[Zz]*) ;;
      *) out="${out:+$out }$pid" ;;
    esac
  done < <(ps -o pid=,stat= -p "$csv" 2>/dev/null || true)
  printf '%s' "$out"
}

collect_live_active_pids() {
  local self_pgid="$1" pgids="$2" seeds="$3"
  local pgid p child queue="" visited="" pgid_csv="" next_queue="" parent_csv=""
  for pgid in $pgids; do
    [ -n "$pgid" ] || continue
    [ "$pgid" = "$$" ] && continue
    case " $visited " in
      *" $pgid "*) ;;
      *)
        visited="${visited:+$visited }$pgid"
        queue="${queue:+$queue }$pgid"
        ;;
    esac
    if [ "$pgid" != "$self_pgid" ]; then
      pgid_csv="${pgid_csv:+$pgid_csv,}$pgid"
    fi
  done
  if [ -n "$pgid_csv" ]; then
    for p in $(pgrep -g "$pgid_csv" 2>/dev/null || true); do
      [ "$p" = "$$" ] && continue
      case " $visited " in
        *" $p "*) ;;
        *)
          visited="${visited:+$visited }$p"
          queue="${queue:+$queue }$p"
          ;;
      esac
    done
  fi
  for p in $seeds; do
    [ -n "$p" ] || continue
    [ "$p" = "$$" ] && continue
    case " $visited " in
      *" $p "*) ;;
      *)
        visited="${visited:+$visited }$p"
        queue="${queue:+$queue }$p"
        ;;
    esac
  done
  while [ -n "$queue" ]; do
    next_queue=""
    parent_csv=""
    for p in $queue; do
      parent_csv="${parent_csv:+$parent_csv,}$p"
    done
    for child in $(pgrep -P "$parent_csv" 2>/dev/null || true); do
      [ "$child" = "$$" ] && continue
      case " $visited " in
        *" $child "*) ;;
        *)
          visited="${visited:+$visited }$child"
          next_queue="${next_queue:+$next_queue }$child"
          ;;
      esac
    done
    queue="$next_queue"
  done
  filter_live_pids $visited
}

signal_lane_groups() {
  local sig="$1" self_pgid="$2" pgids="$3" pgid
  for pgid in $pgids; do
    if [ -n "$pgid" ] && [ "$pgid" != "$self_pgid" ]; then
      kill "-$sig" -- "-$pgid" 2>/dev/null || true
    fi
  done
}

remove_active_pid() {
  local target="$1" kept="" p
  for p in $ACTIVE_PIDS; do
    if [ "$p" != "$target" ]; then
      kept="${kept:+$kept }$p"
    fi
  done
  ACTIVE_PIDS="$kept"
}

stop_active_pids() {
  [ -n "$ACTIVE_PIDS" ] || return 0
  trap '' INT TERM
  set +m
  local pids="$ACTIVE_PIDS" self_pgid live_pids seen_pids="" p i=0 term_deadline=$((SECONDS + 3))
  ACTIVE_PIDS=""
  self_pgid="$(ps -o pgid= -p "$$" 2>/dev/null || true)"
  self_pgid="${self_pgid//[!0-9]/}"
  live_pids="$(collect_live_active_pids "$self_pgid" "$pids" "$pids")"
  signal_lane_groups TERM "$self_pgid" "$pids"
  for p in $live_pids; do
    seen_pids="${seen_pids:+$seen_pids }$p"
    kill -TERM "$p" 2>/dev/null || true
  done
  while [ "$i" -lt 25 ] && [ "$SECONDS" -lt "$term_deadline" ]; do
    live_pids="$(collect_live_active_pids "$self_pgid" "$pids" "$live_pids")"
    [ -n "$live_pids" ] || break
    for p in $live_pids; do
      case " $seen_pids " in
        *" $p "*) ;;
        *)
          seen_pids="${seen_pids:+$seen_pids }$p"
          kill -TERM "$p" 2>/dev/null || true
          ;;
      esac
    done
    sleep 0.1
    i=$((i + 1))
  done
  live_pids="$(collect_live_active_pids "$self_pgid" "$pids" "$live_pids")"
  if [ -n "$live_pids" ]; then
    signal_lane_groups KILL "$self_pgid" "$pids"
    for p in $live_pids; do
      kill -KILL "$p" 2>/dev/null || true
    done
    i=0
    while [ "$i" -lt 40 ]; do
      live_pids="$(collect_live_active_pids "$self_pgid" "$pids" "$live_pids")"
      [ -n "$live_pids" ] || break
      signal_lane_groups KILL "$self_pgid" "$pids"
      for p in $live_pids; do
        kill -KILL "$p" 2>/dev/null || true
      done
      sleep 0.05
      i=$((i + 1))
    done
  fi
  for p in $pids; do
    wait "$p" 2>/dev/null || true
  done
}

cleanup() {
  trap '' INT TERM
  stop_active_pids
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
trap 'trap "" INT TERM; FAILED=1; stop_active_pids; exit 130' INT TERM

ensure_web_deps() {
  [ -f "$ROOT/web/package-lock.json" ] || return 0
  if [ ! -x "$ROOT/web/node_modules/.bin/tsc" ] || ! cmp -s "$ROOT/web/package-lock.json" "$ROOT/web/node_modules/.check-package-lock.json"; then
    (
      unset MORNING_UPDATE_PRIVATE_KEY
      cd "$ROOT/web" || exit 1
      npm ci --no-audit --no-fund && cp package-lock.json node_modules/.check-package-lock.json
    ) || return 1
  fi
}

verify_commit_integrity() {
  local action="$1" current_head current_tree
  current_head="$(git rev-parse HEAD)" || return 1
  if [ "$current_head" != "$HEAD_SHA" ]; then
    printf 'release-verify.sh: HEAD changed during verification (started at %s, now %s); refusing to %s\n' "$HEAD_SHA" "$current_head" "$action" >&2
    return 1
  fi
  current_tree="$(git status --porcelain --untracked-files=all)" || return 1
  if [ -n "$current_tree" ]; then
    printf 'release-verify.sh: working tree became dirty during verification; refusing to %s\n' "$action" >&2
    return 1
  fi
  if [ "$ALLOW_UNMERGED" -eq 0 ]; then
    if ! git rev-parse --verify --quiet origin/main >/dev/null 2>&1 || ! git merge-base --is-ancestor "$HEAD_SHA" origin/main; then
      printf 'release-verify.sh: HEAD is no longer an ancestor of origin/main; refusing to %s\n' "$action" >&2
      return 1
    fi
  fi
  return 0
}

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
  WORK_DISPLAY="$WORK"
  E2E_BUILD_STATE_PATH="$WORK/e2e-build"
  if [ "${E2E_KEEP_STACK:-0}" = "1" ]; then
    E2E_STATE_DIR="$ROOT/bin/e2e/release-verify-${WORK##*/}"
  else
    E2E_STATE_DIR="$WORK"
  fi
  ARTIFACTS="$ROOT/web/e2e-artifacts/${WORK##*/}"
  SHELL_CHECKS_ARTIFACTS="$WORK/shell-checks"
  SHELL_CHECKS_RETRY_ARTIFACTS="$WORK/shell-checks-retry1"
  printf 'Startup load: %s\n' "$(LC_ALL=C uptime)"
else
  HEAD_SHA="$(git rev-parse HEAD)" || exit 1
  SHORT_SHA="$(git rev-parse --short HEAD)" || exit 1
  WORK_DISPLAY="<work>"
  E2E_BUILD_STATE_PATH="$WORK_DISPLAY/e2e-build"
  if [ "${E2E_KEEP_STACK:-0}" = "1" ]; then
    E2E_STATE_DIR="$ROOT/bin/e2e/release-verify-<run>"
  else
    E2E_STATE_DIR="$WORK_DISPLAY"
  fi
  ARTIFACTS="$WORK_DISPLAY/e2e-artifacts"
  SHELL_CHECKS_ARTIFACTS="$WORK_DISPLAY/shell-checks"
  SHELL_CHECKS_RETRY_ARTIFACTS="$WORK_DISPLAY/shell-checks-retry1"
fi

START=$SECONDS
RACE_CORE_PKGS="./internal/morning/service/channel ./internal/morning/service/link ./internal/morning/service/task ./internal/morning/service/events ./internal/morning/service/chat ./internal/morning/service/pipeline ./internal/workflow/... ./pkg/channel/... ./pkg/tunnel/..."

PHASE0_STEPS="web-build e2e-image"
PHASE1_STEPS="static web-test unit race-core release-selftest integration"
if [ "$WITH_LOAD" -eq 1 ]; then
  PHASE1_STEPS="$PHASE1_STEPS load"
fi
PHASE1_STEPS="$PHASE1_STEPS e2e-sqlite e2e-postgres shell-checks"
TOTAL_STEPS=11
if [ "$WITH_LOAD" -eq 1 ]; then
  TOTAL_STEPS=12
fi

e2e_state_file() {
  local label="$1" attempt="${2:-attempt1}" suffix=""
  if [ "$attempt" != "attempt1" ]; then
    suffix="-$attempt"
  fi
  printf '%s/%s%s.env' "$E2E_STATE_DIR" "$label" "$suffix"
}

step_artifact_dir() {
  local label="$1" attempt="${2:-attempt1}" suffix=""
  if [ "$attempt" != "attempt1" ]; then
    suffix="-$attempt"
  fi
  case "$label" in
    e2e-sqlite) printf '%s/sqlite%s' "$ARTIFACTS" "$suffix" ;;
    e2e-postgres) printf '%s/postgres%s' "$ARTIFACTS" "$suffix" ;;
    shell-checks)
      if [ "$attempt" = "attempt1" ]; then
        printf '%s' "$SHELL_CHECKS_ARTIFACTS"
      else
        printf '%s' "$SHELL_CHECKS_RETRY_ARTIFACTS"
      fi
      ;;
  esac
}

step_display_cmd() {
  local label="$1" attempt="${2:-attempt1}"
  case "$label" in
    web-build)
      printf '%s' "bash scripts/web-check.sh --build-only"
      ;;
    e2e-image)
      printf '%s' "env E2E_BUILD_STATE=$E2E_BUILD_STATE_PATH MORNING_BUILD_SKIP_WEB=1 bash scripts/web-e2e.sh --build-only"
      ;;
    static)
      printf '%s' "GOMAXPROCS=${GOMAXPROCS:-4} bash scripts/check.sh --static-only"
      ;;
    release-selftest)
      printf '%s' "GOMAXPROCS=${GOMAXPROCS:-4} bash scripts/release-selftest.sh"
      ;;
    unit)
      printf '%s' "GOMAXPROCS=${GOMAXPROCS:-4} env GO_TEST_P=${GO_TEST_P:-4} GO_TEST_PARALLEL=${GO_TEST_PARALLEL:-4} bash scripts/test.sh unit"
      ;;
    race-core)
      printf '%s' "GOMAXPROCS=${GOMAXPROCS:-4} env -u MORNING_TEST_POSTGRES_DSN -u MORNING_TEST_REQUIRE_POSTGRES GORACE=atexit_sleep_ms=0 go test -count=1 -race -p=${GO_TEST_P:-4} -parallel=${GO_TEST_PARALLEL:-4} -timeout=3m $RACE_CORE_PKGS"
      ;;
    integration)
      printf '%s' "GOMAXPROCS=${GOMAXPROCS:-4} env GO_TEST_P=${GO_TEST_P:-3} GO_TEST_PARALLEL=${GO_TEST_PARALLEL:-3} bash scripts/test.sh integration"
      ;;
    load)
      printf '%s' "GOMAXPROCS=${GOMAXPROCS:-4} env GO_TEST_P=${GO_TEST_P:-3} GO_TEST_PARALLEL=${GO_TEST_PARALLEL:-3} bash scripts/test.sh load --postgres"
      ;;
    web-test)
      printf '%s' "env MORNING_VITEST_MAX_WORKERS=${MORNING_VITEST_MAX_WORKERS:-6} bash scripts/web-check.sh --test-only"
      ;;
    shell-checks)
      printf '%s' "env E2E_BUILD_STATE=$E2E_BUILD_STATE_PATH SHELL_CHECKS_ARTIFACT_DIR=$(step_artifact_dir shell-checks "$attempt") SHELL_CHECKS_JOBS=${SHELL_CHECKS_JOBS:-4} bash scripts/shell-checks.sh"
      ;;
    e2e-sqlite)
      printf '%s' "env E2E_DATABASE=sqlite E2E_BUILD_STATE=$E2E_BUILD_STATE_PATH E2E_STATE_FILE=$(e2e_state_file e2e-sqlite "$attempt") E2E_ARTIFACT_DIR=$(step_artifact_dir e2e-sqlite "$attempt") bash scripts/web-e2e.sh"
      ;;
    e2e-postgres)
      printf '%s' "env E2E_DATABASE=postgres E2E_BUILD_STATE=$E2E_BUILD_STATE_PATH E2E_STATE_FILE=$(e2e_state_file e2e-postgres "$attempt") E2E_ARTIFACT_DIR=$(step_artifact_dir e2e-postgres "$attempt") bash scripts/web-e2e.sh"
      ;;
  esac
}

exec_step_cmd() {
  local label="$1" attempt="${2:-attempt1}"
  case "$label" in
    web-build)
      bash scripts/web-check.sh --build-only
      ;;
    e2e-image)
      env E2E_BUILD_STATE="$E2E_BUILD_STATE_PATH" MORNING_BUILD_SKIP_WEB=1 bash scripts/web-e2e.sh --build-only
      ;;
    static)
      GOMAXPROCS="${GOMAXPROCS:-4}" bash scripts/check.sh --static-only
      ;;
    release-selftest)
      GOMAXPROCS="${GOMAXPROCS:-4}" bash scripts/release-selftest.sh
      ;;
    unit)
      GOMAXPROCS="${GOMAXPROCS:-4}" env GO_TEST_P="${GO_TEST_P:-4}" GO_TEST_PARALLEL="${GO_TEST_PARALLEL:-4}" bash scripts/test.sh unit
      ;;
    race-core)
      GOMAXPROCS="${GOMAXPROCS:-4}" env -u MORNING_TEST_POSTGRES_DSN -u MORNING_TEST_REQUIRE_POSTGRES GORACE=atexit_sleep_ms=0 go test -count=1 -race -p="${GO_TEST_P:-4}" -parallel="${GO_TEST_PARALLEL:-4}" -timeout=3m $RACE_CORE_PKGS
      ;;
    integration)
      GOMAXPROCS="${GOMAXPROCS:-4}" env GO_TEST_P="${GO_TEST_P:-3}" GO_TEST_PARALLEL="${GO_TEST_PARALLEL:-3}" bash scripts/test.sh integration
      ;;
    load)
      GOMAXPROCS="${GOMAXPROCS:-4}" env GO_TEST_P="${GO_TEST_P:-3}" GO_TEST_PARALLEL="${GO_TEST_PARALLEL:-3}" bash scripts/test.sh load --postgres
      ;;
    web-test)
      env MORNING_VITEST_MAX_WORKERS="${MORNING_VITEST_MAX_WORKERS:-6}" bash scripts/web-check.sh --test-only
      ;;
    shell-checks)
      env E2E_BUILD_STATE="$E2E_BUILD_STATE_PATH" SHELL_CHECKS_ARTIFACT_DIR="$(step_artifact_dir shell-checks "$attempt")" SHELL_CHECKS_JOBS="${SHELL_CHECKS_JOBS:-4}" bash scripts/shell-checks.sh
      ;;
    e2e-sqlite)
      env E2E_DATABASE=sqlite E2E_BUILD_STATE="$E2E_BUILD_STATE_PATH" E2E_STATE_FILE="$(e2e_state_file e2e-sqlite "$attempt")" E2E_ARTIFACT_DIR="$(step_artifact_dir e2e-sqlite "$attempt")" bash scripts/web-e2e.sh
      ;;
    e2e-postgres)
      env E2E_DATABASE=postgres E2E_BUILD_STATE="$E2E_BUILD_STATE_PATH" E2E_STATE_FILE="$(e2e_state_file e2e-postgres "$attempt")" E2E_ARTIFACT_DIR="$(step_artifact_dir e2e-postgres "$attempt")" bash scripts/web-e2e.sh
      ;;
    *)
      printf 'release-verify.sh: unknown step: %s\n' "$label" >&2
      return 2
      ;;
  esac
}

clean_step_artifacts() {
  local label="$1"
  case "$label" in
    e2e-sqlite|e2e-postgres|shell-checks)
      rm -rf "$(step_artifact_dir "$label" attempt1)" "$(step_artifact_dir "$label" retry1)"
      ;;
  esac
}

print_step_log() {
  local label="$1" log="$2"
  if [ "${E2E_KEEP_STACK:-0}" = "1" ]; then
    case "$label" in
      e2e-sqlite|e2e-postgres)
        awk '/^web-e2e\.sh: E2E_KEEP_STACK=1|^web-e2e\.sh: Manual cleanup/ { exit } { print }' "$log"
        return 0
        ;;
    esac
  fi
  cat "$log"
}

print_retained_e2e_stacks() {
  [ "${E2E_KEEP_STACK:-0}" = "1" ] || return 0
  local label log found=0
  for label in e2e-sqlite e2e-postgres; do
    for log in "$WORK/step-$label.log" "$WORK/retry-$label.log"; do
      [ -f "$log" ] || continue
      if grep -Fq 'web-e2e.sh: E2E_KEEP_STACK=1' "$log" || grep -Fq 'web-e2e.sh: Manual cleanup' "$log"; then
        if [ "$found" -eq 0 ]; then
          printf '\nRetained E2E stacks (E2E_KEEP_STACK=1):\n'
          found=1
        fi
        case "$log" in
          "$WORK/retry-"*) printf '\n[%s retry1]\n' "$label" ;;
          *) printf '\n[%s attempt1]\n' "$label" ;;
        esac
        awk '/^web-e2e\.sh: E2E_KEEP_STACK=1|^web-e2e\.sh: Manual cleanup/ { keep=1 } keep { print }' "$log"
      fi
    done
  done
}

printf 'Release verification   HEAD: %s (%s)\n' "$SHORT_SHA" "$HEAD_SHA"

if [ "$PLAN" -eq 1 ]; then
  STEP=0
  print_plan_step() {
    local label="$1"
    STEP=$((STEP + 1))
    printf '\n[%d/%d] %s: %s\n' "$STEP" "$TOTAL_STEPS" "$label" "$(step_display_cmd "$label")"
  }
  printf '\nPhase 0 (serial prep):\n'
  print_plan_step web-build
  print_plan_step e2e-image
  printf '\nPhase 1 (4 parallel lanes):\n'
  printf '\n[lane: static-and-web]\n'
  print_plan_step static
  print_plan_step web-test
  printf '\n[lane: go-unit]\n'
  print_plan_step unit
  print_plan_step race-core
  print_plan_step release-selftest
  printf '\n[lane: go-integration]\n'
  print_plan_step integration
  if [ "$WITH_LOAD" -eq 1 ]; then
    print_plan_step load
  fi
  printf '\n[lane: browser]\n'
  print_plan_step e2e-sqlite
  print_plan_step e2e-postgres
  print_plan_step shell-checks
  exit 0
fi

run_recorded_step() {
  local label="$1" log="$WORK/step-$label.log" meta="$WORK/step-$label.meta" start=$SECONDS status=0
  printf '\n[step: %s] %s\n' "$label" "$(step_display_cmd "$label")"
  exec_step_cmd "$label" > "$log" 2>&1 || status=$?
  print_step_log "$label" "$log"
  local elapsed=$((SECONDS - start))
  printf '%s\n%s\n%s\n' "$status" "$elapsed" "$log" > "$meta"
  printf '%s: exit=%s wall=%ss\n' "$label" "$status" "$elapsed"
  if [ "$status" -eq 0 ]; then
    clean_step_artifacts "$label"
  fi
  return "$status"
}

run_lane_steps() {
  local lane="$1"
  shift
  local lane_failed=0 label
  for label in "$@"; do
    if ! run_recorded_step "$label"; then
      lane_failed=1
    fi
  done
  exit "$lane_failed"
}

# Phase 0: Serial prep (eliminates web/node_modules race and builds shared E2E image once).
printf '\nPhase 0 (serial prep):\n'
if ! ensure_web_deps; then
  echo 'release-verify.sh: ensure_web_deps failed in Phase 0; aborting before Phase 1' >&2
  FAILED=1
  exit 1
fi
for label in $PHASE0_STEPS; do
  if ! run_recorded_step "$label"; then
    FAILED=1
    break
  fi
done

if [ "$FAILED" -ne 0 ]; then
  : > "$WORK/summary"
  for label in $PHASE0_STEPS; do
    if [ -f "$WORK/step-$label.meta" ]; then
      { IFS= read -r rc; IFS= read -r wall; IFS= read -r log; } < "$WORK/step-$label.meta"
      printf '%s: exit=%s wall=%ss\n' "$label" "$rc" "$wall" >> "$WORK/summary"
      if [ "$rc" -ne 0 ]; then
        printf '  log: %s\n' "$log" >> "$WORK/summary"
      fi
    fi
  done
  TOTAL_WALL=$((SECONDS - START))
  printf '\nPhase 0 failed; aborting before Phase 1.\n' >&2
  printf '\nStep summary:\n'
  cat "$WORK/summary"
  printf 'Wall time: %ss; overall exit code: %s\n' "$TOTAL_WALL" "$FAILED"
  exit "$FAILED"
fi

# Phase 1: 4 balanced parallel lanes (read-only on web/node_modules, sharing E2E_BUILD_STATE).
printf '\nPhase 1 (4 parallel lanes):\n'
INTERRUPTED=0
trap 'INTERRUPTED=1' INT TERM

start_lane() {
  local lane="$1"
  shift
  if [ "$INTERRUPTED" -ne 0 ]; then
    FAILED=1
    exit 130
  fi
  set -m
  (
    set +m
    trap - EXIT INT TERM
    CANDIDATE_LOCK_OWNED=0
    run_lane_steps "$lane" "$@"
  ) </dev/null > "$WORK/lane-$lane.out" 2>&1 &
  LAST_LANE_PID=$!
  set +m
  ACTIVE_PIDS="${ACTIVE_PIDS:+$ACTIVE_PIDS }$LAST_LANE_PID"
  if [ "$INTERRUPTED" -ne 0 ]; then
    FAILED=1
    exit 130
  fi
}

start_lane static-and-web static web-test
static_and_web_pid="$LAST_LANE_PID"
start_lane go-unit unit race-core release-selftest
go_unit_pid="$LAST_LANE_PID"
if [ "$WITH_LOAD" -eq 1 ]; then
  start_lane go-integration integration load
else
  start_lane go-integration integration
fi
go_integration_pid="$LAST_LANE_PID"
start_lane browser e2e-sqlite e2e-postgres shell-checks
browser_pid="$LAST_LANE_PID"

trap 'trap "" INT TERM; FAILED=1; stop_active_pids; exit 130' INT TERM
if [ "$INTERRUPTED" -ne 0 ]; then
  trap '' INT TERM
  FAILED=1
  exit 130
fi

LANE_FAILED=0
wait_lane() {
  local lane="$1" pid="$2" status=0
  wait "$pid" || status=$?
  if [ -z "$(pgrep -g "$pid" 2>/dev/null || true)" ]; then
    remove_active_pid "$pid"
  fi
  if [ "$status" -ne 0 ]; then
    LANE_FAILED=1
  fi
  printf '\n=== lane: %s (exit=%s) ===\n' "$lane" "$status"
  if [ "$status" -ne 0 ]; then
    if [ -f "$WORK/lane-$lane.out" ]; then
      tail -n 120 "$WORK/lane-$lane.out"
    fi
    printf 'Lane %s full output: %s\n' "$lane" "$WORK/lane-$lane.out"
  else
    if [ -f "$WORK/lane-$lane.out" ]; then
      grep -E '^(pass:|skip:|fail:|budget:|over-budget|hard-over-budget|slowest packages:|package-time:|Release selftest:|[a-z0-9-]+: exit=)' "$WORK/lane-$lane.out" || true
    fi
  fi
}

wait_lane static-and-web "$static_and_web_pid"
wait_lane go-unit "$go_unit_pid"
wait_lane go-integration "$go_integration_pid"
wait_lane browser "$browser_pid"

FAILED_COUNT=0
MISSING_STEP=0
SINGLE_FAILED_LABEL=""
SINGLE_FAILED_RC=0
SINGLE_FAILED_WALL=0
SINGLE_FAILED_LOG=""

for label in $PHASE1_STEPS; do
  meta="$WORK/step-$label.meta"
  if [ ! -f "$meta" ]; then
    MISSING_STEP=1
    continue
  fi
  { IFS= read -r rc; IFS= read -r wall; IFS= read -r log; } < "$meta"
  if [ "$rc" -ne 0 ]; then
    FAILED_COUNT=$((FAILED_COUNT + 1))
    SINGLE_FAILED_LABEL="$label"
    SINGLE_FAILED_RC="$rc"
    SINGLE_FAILED_WALL="$wall"
    SINGLE_FAILED_LOG="$log"
  fi
done

RETRIED_COUNT=0
RETRIED_STEP=""

if [ "$FAILED_COUNT" -eq 1 ] && [ "$MISSING_STEP" -eq 0 ] && [ "$ALLOW_RETRY" -eq 1 ] && [ "$INTERRUPTED" -eq 0 ]; then
  if ! verify_commit_integrity "retry"; then
    FAILED=1
  else
    printf '\nRetrying single failed Phase 1 step solo: %s (attempt1 exit=%s wall=%ss)\n' "$SINGLE_FAILED_LABEL" "$SINGLE_FAILED_RC" "$SINGLE_FAILED_WALL"
    retry_log="$WORK/retry-$SINGLE_FAILED_LABEL.log"
    retry_meta="$WORK/retry-$SINGLE_FAILED_LABEL.meta"
    retry_start=$SECONDS
    retry_rc=0
    INTERRUPTED=0
    trap 'INTERRUPTED=1' INT TERM
    if [ "$INTERRUPTED" -ne 0 ]; then
      FAILED=1
      exit 130
    fi
    set -m
    (
      set +m
      trap - EXIT INT TERM
      CANDIDATE_LOCK_OWNED=0
      exec_step_cmd "$SINGLE_FAILED_LABEL" retry1
    ) </dev/null > "$retry_log" 2>&1 &
    retry_pid=$!
    set +m
    ACTIVE_PIDS="${ACTIVE_PIDS:+$ACTIVE_PIDS }$retry_pid"
    if [ "$INTERRUPTED" -ne 0 ]; then
      FAILED=1
      exit 130
    fi
    trap 'trap "" INT TERM; FAILED=1; stop_active_pids; exit 130' INT TERM
    if [ "$INTERRUPTED" -ne 0 ]; then
      trap '' INT TERM
      FAILED=1
      exit 130
    fi
    wait "$retry_pid" || retry_rc=$?
    if [ -z "$(pgrep -g "$retry_pid" 2>/dev/null || true)" ]; then
      remove_active_pid "$retry_pid"
    fi
    print_step_log "$SINGLE_FAILED_LABEL" "$retry_log"
    retry_wall=$((SECONDS - retry_start))
    printf '%s\n%s\n%s\n' "$retry_rc" "$retry_wall" "$retry_log" > "$retry_meta"
    RETRIED_COUNT=1
    RETRIED_STEP="$SINGLE_FAILED_LABEL"
    if [ "$retry_rc" -eq 0 ]; then
      FAILED=0
      clean_step_artifacts "$SINGLE_FAILED_LABEL"
      printf 'Retry succeeded for %s (wall=%ss)\n' "$SINGLE_FAILED_LABEL" "$retry_wall"
    else
      FAILED=1
      printf 'Retry failed for %s (exit=%s wall=%ss)\n' "$SINGLE_FAILED_LABEL" "$retry_rc" "$retry_wall"
    fi
  fi
elif [ "$FAILED_COUNT" -gt 0 ] || [ "$MISSING_STEP" -ne 0 ] || [ "$LANE_FAILED" -ne 0 ]; then
  FAILED=1
fi

: > "$WORK/summary"
for label in $PHASE0_STEPS $PHASE1_STEPS; do
  meta="$WORK/step-$label.meta"
  if [ ! -f "$meta" ]; then
    printf '%s: exit=missing wall=0s\n' "$label" >> "$WORK/summary"
    continue
  fi
  { IFS= read -r rc; IFS= read -r wall; IFS= read -r log; } < "$meta"
  retry_meta="$WORK/retry-$label.meta"
  if [ -f "$retry_meta" ]; then
    { IFS= read -r rrc; IFS= read -r rwall; IFS= read -r rlog; } < "$retry_meta"
    total_step_wall=$((wall + rwall))
    if [ "$rrc" -eq 0 ]; then
      printf '%s: exit=0 wall=%ss (attempt1=exit:%s wall=%ss; retry1=exit:0 wall=%ss)\n' \
        "$label" "$total_step_wall" "$rc" "$wall" "$rwall" >> "$WORK/summary"
    else
      printf '%s: exit=%s wall=%ss (attempt1=exit:%s wall=%ss; retry1=exit:%s wall=%ss)\n' \
        "$label" "$rrc" "$total_step_wall" "$rc" "$wall" "$rrc" "$rwall" >> "$WORK/summary"
      printf '  log: %s\n' "$log" >> "$WORK/summary"
      printf '  retry_log: %s\n' "$rlog" >> "$WORK/summary"
      if [ "$label" = shell-checks ]; then
        if [ -d "$SHELL_CHECKS_ARTIFACTS" ]; then
          printf '  artifacts: %s\n' "$SHELL_CHECKS_ARTIFACTS" >> "$WORK/summary"
        fi
        if [ -d "$SHELL_CHECKS_RETRY_ARTIFACTS" ]; then
          printf '  retry_artifacts: %s\n' "$SHELL_CHECKS_RETRY_ARTIFACTS" >> "$WORK/summary"
        fi
      fi
    fi
  else
    printf '%s: exit=%s wall=%ss\n' "$label" "$rc" "$wall" >> "$WORK/summary"
    if [ "$rc" -ne 0 ]; then
      printf '  log: %s\n' "$log" >> "$WORK/summary"
      if [ "$label" = shell-checks ] && [ -n "${SHELL_CHECKS_ARTIFACTS:-}" ]; then
        printf '  artifacts: %s\n' "$SHELL_CHECKS_ARTIFACTS" >> "$WORK/summary"
      fi
    fi
  fi
done

print_retained_e2e_stacks

rmdir "$ARTIFACTS" 2>/dev/null || true
if [ -d "$ARTIFACTS" ]; then printf 'E2E failure artifacts: %s\n' "$ARTIFACTS"; fi
if [ -d "$SHELL_CHECKS_ARTIFACTS" ]; then printf 'Shell-checks failure artifacts: %s\n' "$SHELL_CHECKS_ARTIFACTS"; fi
if [ -d "$SHELL_CHECKS_RETRY_ARTIFACTS" ]; then printf 'Shell-checks retry failure artifacts: %s\n' "$SHELL_CHECKS_RETRY_ARTIFACTS"; fi

if [ "$FAILED" -eq 0 ]; then
  if ! verify_commit_integrity "write receipt"; then
    FAILED=1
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
    printf 'retries: %s\n' "$RETRIED_COUNT"
    if [ "$RETRIED_COUNT" -gt 0 ]; then
      printf 'retried_step: %s\n' "$RETRIED_STEP"
    fi
    printf 'steps:\n'
    sed 's/^/  /' "$WORK/summary"
    printf 'total_wall_seconds: %s\n' "$TOTAL_WALL"
  } > "$RECEIPT_PATH" || exit 1
  printf 'Release verification receipt: %s\n' "$RECEIPT_PATH"
fi

exit "$FAILED"

#!/usr/bin/env bash
# Run by layer; reuse test-runner selection/JSON summaries; testenv.sh owns database lifecycle.
set -u

usage() {
  cat <<'USAGE'
Usage:
  bash scripts/test.sh unit [--plan]
  bash scripts/test.sh integration [--plan] [--race]
  bash scripts/test.sh load [--plan] [--postgres]
  bash scripts/test.sh dev <base> [--plan] [--postgres] [--race]
  bash scripts/test.sh pr <base> [--plan] [--race]
  bash scripts/test.sh candidate <base> [--plan] [--race]

  unit        Repository-wide go test -short -race -timeout=60s -count=1; no databases or subprocess tests
  integration Select by test imports, -timeout=3m -count=1; SQLite then PostgreSQL
  load        Database scale/perf benchmarks (MORNING_TEST_DATABASE_LOAD=1, no -race, -p=1); --postgres adds PostgreSQL
  dev         Selected unit + SQLite integration, Swagger/Web as needed; --postgres adds PostgreSQL
  pr          Static checks, repository-wide unit, selected SQLite/PostgreSQL integration, selected Web
  candidate   Static checks, repository-wide unit, both integration backends, selected Web/E2E
  --plan      Print the plan without checks; actual candidate execution requires a clean tree
  --race      Enable race for integration too; release candidates use candidate <base> --race

PostgreSQL rounds use this workspace's testenv.sh DSN in a test container on the same Compose network.
The caller manages databases with testenv.sh up/down; unit and SQLite run on the host.
Budgets: top-level unit >1s and SQLite/PostgreSQL integration >5s are report-only by default.
Each round reports budget overruns and the ten slowest packages; test/check failures or missing required PostgreSQL coverage fail.
USAGE
}
ROLE="${1:-}"
case "$ROLE" in
  -h|--help) usage; exit 0 ;;
  unit|integration|load) BASE=""; shift ;;
  dev|pr|candidate) BASE="${2:-}"; [ -n "$BASE" ] || { usage >&2; exit 2; }; shift 2 ;;
  *) usage >&2; exit 2 ;;
esac
PLAN=0
POSTGRES=0
RACE=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --plan) PLAN=1 ;;
    --postgres) [ "$ROLE" = dev ] || [ "$ROLE" = load ] || { usage >&2; exit 2; }; POSTGRES=1 ;;
    --race) [ "$ROLE" != load ] || { usage >&2; exit 2; }; RACE=1 ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
  shift
done
validate_positive_int() {
  local name="$1" value="$2"
  case "$value" in
    ''|0*|*[!0-9]*)
      printf "test.sh: %s must be a positive integer (got '%s')\n" "$name" "$value" >&2
      exit 2
      ;;
  esac
}
GO_TEST_P_VALUE="${GO_TEST_P-4}"
GO_TEST_PARALLEL_VALUE="${GO_TEST_PARALLEL-4}"
validate_positive_int GO_TEST_P "$GO_TEST_P_VALUE"
validate_positive_int GO_TEST_PARALLEL "$GO_TEST_PARALLEL_VALUE"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)" || exit 1
cd "$ROOT" || exit 1
. scripts/candidate-lock.sh || exit 1
candidate_lock_init || exit 1
TREE_STATUS="$(git status --porcelain --untracked-files=all)" || exit 1
if [ "$ROLE" = candidate ] && [ "$PLAN" -eq 0 ] && [ -n "$TREE_STATUS" ]; then
  echo 'test.sh: candidate requires a clean working tree; commit first or preview with --plan' >&2
  exit 1
fi
WORK="$(mktemp -d "${TMPDIR:-/tmp}/morning-test.XXXXXX")" || exit 1
FAILED=0
cleanup() {
  if [ -f "$WORK/e2e-build" ] && [ "${E2E_KEEP_STACK:-0}" != 1 ]; then
    local image
    IFS= read -r image < "$WORK/e2e-build"
    docker image rm -f "$image" >/dev/null 2>&1 || true
  fi
  if [ "$FAILED" -eq 0 ]; then rm -rf "$WORK"; else printf 'Raw failure logs: %s\n' "$WORK"; fi
  candidate_lock_release
}
trap cleanup EXIT
trap 'FAILED=1; exit 130' INT TERM
if [ "$PLAN" -eq 0 ]; then
  case "$ROLE" in
    candidate|pr) candidate_lock_acquire || exit 1 ;;
    unit|dev) candidate_lock_wait "$ROOT" || exit 1 ;;
    *) candidate_lock_wait || exit 1 ;;
  esac
  printf 'Startup load: %s\n' "$(LC_ALL=C uptime)"
fi
START=$SECONDS
RUNNER="$WORK/test-runner"
go build -o "$RUNNER" ./scripts/test-runner || exit 1
TARGETS="./..."
SWAGGER=0
WEB=0
E2E_SQLITE=0
E2E_POSTGRES=0
if [ -n "$BASE" ]; then
  "$RUNNER" plan -z "$BASE" > "$WORK/selection"
  selection_status=$?
  case "$selection_status" in 0|1) ;; *) exit "$selection_status" ;; esac
  TARGETS=""
  while IFS=$'\t' read -r -d '' kind value; do
    case "$kind" in
      all) TARGETS="./..." ;;
      pkg) TARGETS="${TARGETS:+$TARGETS }$value" ;;
      swagger) SWAGGER=1 ;;
      web) WEB=1 ;;
      e2e) case "$value" in sqlite) E2E_SQLITE=1 ;; postgres) E2E_POSTGRES=1 ;; *) exit 1 ;; esac ;;
      reason) printf 'Selection reason: %s\n' "$value" ;;
    esac
  done < "$WORK/selection"
fi
if [ "$ROLE" = candidate ]; then
  TARGETS="./..."
  E2E_SQLITE=1
fi
UNIT_TARGETS="$TARGETS"
if [ "$ROLE" = pr ]; then
  UNIT_TARGETS="./..."
fi
LOAD_TARGETS="./internal/morning/db ./internal/morning/http ./internal/workflow/db ./internal/morning/service/workspace"
LOAD_SQLITE_RUN='^(TestEventLog100kTypeDiscoveryAndRareTypePerfGate|TestWave4M8HTTPFirstPageNoRedundantScanAndP11|TestProbeP11ChineseLikeSearch50kRows|TestW1A3ChunkedSetBasedConvertAndMerge10kRows)$/(sqlite|p11_50k_http_first_page_p95_sqlite)$'
LOAD_POSTGRES_RUN='^(TestEventLog100kTypeDiscoveryAndRareTypePerfGate|TestWave4M8HTTPFirstPageNoRedundantScanAndP11|TestProbeP11ChineseLikeSearch50kRows|TestWave4M10RestrictedSchemaOwnerMigrationAndSearch|TestW1A3ChunkedSetBasedConvertAndMerge10kRows)$/(postgres|p11_50k_http_first_page_p95)$'
INTEGRATION=""
POSTGRES_INTEGRATION=""
if [ "$ROLE" = load ]; then
  UNIT_TARGETS=""
elif [ "$ROLE" != unit ]; then
  "$RUNNER" integration > "$WORK/integration" || exit 1
  while IFS= read -r package; do
    case " $TARGETS " in
      *" ./... "*|*" $package "*) INTEGRATION="${INTEGRATION:+$INTEGRATION }$package" ;;
    esac
  done < "$WORK/integration"
  "$RUNNER" integration -postgres > "$WORK/postgres-integration" || exit 1
  while IFS= read -r package; do
    case " $TARGETS " in
      *" ./... "*|*" $package "*) POSTGRES_INTEGRATION="${POSTGRES_INTEGRATION:+$POSTGRES_INTEGRATION }$package" ;;
    esac
  done < "$WORK/postgres-integration"
fi
if [ "$ROLE" = load ]; then
  printf 'Mode: %s   HEAD: %s\nload packages: %s\n' "$ROLE" "$(git rev-parse --short HEAD)" "$LOAD_TARGETS"
else
  printf 'Mode: %s   HEAD: %s\nunit packages: %s\nintegration packages: %s\n' "$ROLE" "$(git rev-parse --short HEAD)" "${UNIT_TARGETS:-none}" "${INTEGRATION:-none}"
  printf 'Budgets: unit >1s, SQLite/PostgreSQL integration >5s (report-only).\n'
fi
# Do not inherit specialized-load or test-subprocess flags.
SCRUB="-u EVENTBUS_LOAD -u EVENTBUS_LOAD_DURATION"
if [ "$ROLE" != load ]; then
  SCRUB="-u MORNING_TEST_DATABASE_LOAD $SCRUB"
fi
SCRUB="$SCRUB -u EVENTBUS_CAPACITY -u EVENTBUS_CAPACITY_RESOURCES -u EVENTBUS_RESOURCES -u EVENTBUS_RESOURCE_DURATION"
SCRUB="$SCRUB -u MORNING_DATE_TEST_CHILD -u MORNING_HTTP_TZ_CHILD -u DATABASETEST_POSTGRES_DSN_CHILD"
SCRUB="$SCRUB -u E2E_DATABASE -u E2E_BUILD_STATE -u E2E_ARTIFACT_DIR -u SHELL_CHECKS_ARTIFACT_DIR"
GO_SCRUB="$SCRUB -u MORNING_MODEL_PROVIDERS -u MORNING_AGENT_SESSION_SERVER -u MORNING_PUBLIC_URL"
while IFS= read -r name; do
  case "$name" in
    *_API_KEY|*_BASE_URL|*_ADDR) GO_SCRUB="$GO_SCRUB -u $name" ;;
  esac
done < <(compgen -e)
# Optional unit packages whose tests run as SHARD_COUNT go test processes beside -p=GO_TEST_P (default 4).
SHARDED_PACKAGES=""
SHARD_COUNT=1
# unsharded_targets prints targets without the sharded packages, expanding ./... with go list.
unsharded_targets() {
  local targets="$1" sharded="$2" package list=""
  case " $targets " in *" ./... "*) targets="$(go list ./...)" || return 1 ;; esac
  for package in $targets; do
    case " $sharded " in *" $package "*) ;; *) list="${list:+$list }$package" ;; esac
  done
  printf '%s' "$list"
}
STEP=0
: > "$WORK/summary"
record() {
  local label="$1" status="$2" start="$3" report="${4:-}" log_path="${5:-}" step
  printf -v step '%s: exit=%s wall=%ss' "$label" "$status" "$((SECONDS - start))"
  printf '%s\n' "$step"
  if [ -z "$report" ]; then
    printf '%s\n' "$step"
  else
    [ -r "$report" ] || report=/dev/null
    awk -v step="$step" '
      /^fail: [0-9]+$/ { failed = $2 }
      /^over-budget total: [0-9]+$/ { over = $3 }
      /^(fail pkg |over-budget: )/ { details[++count] = $0 }
      END {
        if (!length(failed) || !length(over)) {
          print step " fail=unknown over-budget=unknown"
          exit
        }
        print step " fail=" failed " over-budget=" over
        for (idx = 1; idx <= count; idx++) print "  " details[idx]
      }' "$report"
  fi >> "$WORK/summary"
  if [ "$status" -ne 0 ] && [ -n "$log_path" ]; then
    printf '  log: %s\n' "$log_path" >> "$WORK/summary"
  fi
  if [ "$status" -ne 0 ]; then FAILED=1; fi
}
check_postgres_ready() (
  local requested="${MORNING_TEST_POSTGRES_DSN:-}" exports network project
  if ! exports="$(bash scripts/testenv.sh env)" || [ -z "$exports" ]; then
    echo 'test.sh: PostgreSQL integration tests are selected, but this workspace testenv is not ready.' >&2
    echo 'Run: bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
  eval "$exports"
  if [ "$requested" != "${MORNING_TEST_POSTGRES_DSN:-}" ]; then
    echo 'test.sh: PostgreSQL rounds require this workspace testenv DSN.' >&2
    echo 'Run: bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
  if ! network="$(bash scripts/testenv.sh network)" || [ -z "$network" ]; then
    echo 'test.sh: cannot determine this workspace testenv Compose network.' >&2
    echo 'Run: bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
  project="${network%_default}"
  if ! docker compose -p "$project" -f scripts/testenv.compose.yaml exec -T pg pg_isready -U postgres -d morning_test >/dev/null 2>&1; then
    echo 'test.sh: PostgreSQL test instance is not ready to accept connections.' >&2
    echo 'Run: bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
)
gorace_value() {
  local value="${GORACE:-}"
  case " $value " in
    *" atexit_sleep_ms="*) printf '%s' "$value" ;;
    *) printf '%s' "${value:+$value }atexit_sleep_ms=0" ;;
  esac
}
# Share the workspace PostgreSQL network; mount test source read-only and reuse host Go caches.
run_postgres() (
  local requested="${MORNING_TEST_POSTGRES_DSN:-}" exports network image cgo=0
  local -a extra_env=()
  if [ "$RACE" -eq 1 ]; then
    cgo=1
    extra_env+=(-e "GORACE=$(gorace_value)")
  fi
  if [ "$ROLE" = load ]; then
    extra_env+=(-e MORNING_TEST_DATABASE_LOAD=1)
  fi
  exports="$(bash scripts/testenv.sh env)" || exit 1
  eval "$exports"
  if [ "$requested" != "$MORNING_TEST_POSTGRES_DSN" ]; then
    echo 'test.sh: PostgreSQL rounds require this workspace testenv DSN; rerun eval "$(bash scripts/testenv.sh env)"' >&2
    exit 1
  fi
  exports="$(bash scripts/testenv.sh env --container)" || exit 1
  eval "$exports"
  network="$(bash scripts/testenv.sh network)" || exit 1
  image="morning-test-postgres:$(git hash-object scripts/testenv.Dockerfile)"
  if ! docker image inspect "$image" >/dev/null 2>&1; then
    docker build --quiet -t "$image" -f scripts/testenv.Dockerfile scripts >&2 || exit 1
  fi
  docker run --rm --init --network "$network" --user "$(id -u):$(id -g)" \
    --tmpfs /tmp:exec -w /src \
    -v "$ROOT:/src:ro" -v /etc/localtime:/etc/localtime:ro \
    -v "$(go env GOCACHE):/gocache" -v "$(go env GOMODCACHE):/gomodcache" \
    -e HOME=/tmp -e USER="$(id -un)" -e TZ -e GOCACHE=/gocache -e GOMODCACHE=/gomodcache \
    -e CGO_ENABLED="$cgo" -e GOFLAGS=-buildvcs=false \
    -e MORNING_TEST_POSTGRES_DSN -e MORNING_TEST_REQUIRE_POSTGRES=1 \
    ${extra_env[@]+"${extra_env[@]}"} \
    "$image" env $GO_SCRUB go test "$@"
)
run_go() {
  local label="$1" backend="$2" targets="$3" go_p="$GO_TEST_P_VALUE" go_parallel="$GO_TEST_PARALLEL_VALUE"
  local flags="" budget=5 enforce_budget=false use_race=0 is_postgres=0
  local -a host_env=()
  case "$backend" in
    unit)
      flags="-short -race -count=1 -p=$go_p -parallel=$go_parallel -json -timeout=60s"
      budget=1
      use_race=1
      ;;
    load-sqlite)
      go_p=1
      go_parallel=1
      flags="-count=1 -p=1 -parallel=1 -json -timeout=10m -run=$LOAD_SQLITE_RUN"
      budget=600
      host_env+=(MORNING_TEST_DATABASE_LOAD=1)
      ;;
    load-postgres)
      go_p=1
      go_parallel=1
      flags="-count=1 -p=1 -parallel=1 -json -timeout=10m -run=$LOAD_POSTGRES_RUN"
      budget=600
      is_postgres=1
      ;;
    postgres)
      flags="-count=1 -p=$go_p -parallel=$go_parallel -json -timeout=3m"
      if [ "$RACE" -eq 1 ]; then flags="-race $flags"; use_race=1; fi
      flags="$flags -skip=/sqlite$"
      is_postgres=1
      ;;
    *)
      flags="-count=1 -p=$go_p -parallel=$go_parallel -json -timeout=3m"
      if [ "$RACE" -eq 1 ]; then flags="-race $flags"; use_race=1; fi
      ;;
  esac
  if [ "$use_race" -eq 1 ]; then
    host_env+=("GORACE=$(gorace_value)")
  fi
  printf '\n%s: go test %s %s (backend=%s)\n' "$label" "$flags" "${targets:-<no selected packages>}" "$backend"
  [ -n "$targets" ] || { printf '%s: not run (no selected packages)\n' "$label"; return; }
  if [ "$is_postgres" -eq 1 ]; then printf 'Execution: Linux test container on the testenv Compose network\n'; fi
  local sharded="" plain="$targets" package
  if [ "$backend" = unit ]; then
    for package in $SHARDED_PACKAGES; do
      case " $targets " in
        *" ./... "*|*" $package "*)
          sharded="${sharded:+$sharded }$package"
          printf 'Sharded: %s as %s go test processes over disjoint tests, beside -p=%s\n' "$package" "$SHARD_COUNT" "$go_p"
          ;;
      esac
    done
  fi
  [ "$PLAN" -eq 0 ] || return 0
  STEP=$((STEP + 1))
  local log="$WORK/$STEP-$label.jsonl" start=$SECONDS status summary_status pids="" pid shard_status
  if [ -n "$sharded" ] && ! plain="$(unsharded_targets "$targets" "$sharded")"; then
    printf '%s: go list failed; running unsharded\n' "$label"
    sharded="" plain="$targets"
  fi
  # Each sharded package's merged stream follows the other packages' stream in the same log.
  for package in $sharded; do
    env $GO_SCRUB -u MORNING_TEST_POSTGRES_DSN -u MORNING_TEST_REQUIRE_POSTGRES \
      ${host_env[@]+"${host_env[@]}"} \
      "$RUNNER" shard -n "$SHARD_COUNT" "$package" $flags > "$log.${package##*/}" 2>&1 &
    pids="${pids:+$pids }$!"
  done
  status=0
  if [ "$is_postgres" -eq 1 ]; then
    run_postgres $flags $targets > "$log" 2>&1 || status=$?
  elif [ -n "$plain" ]; then
    env $GO_SCRUB -u MORNING_TEST_POSTGRES_DSN -u MORNING_TEST_REQUIRE_POSTGRES \
      ${host_env[@]+"${host_env[@]}"} \
      go test $flags $plain > "$log" 2>&1 || status=$?
  else
    : > "$log"
  fi
  for pid in $pids; do
    wait "$pid"
    shard_status=$?
    if [ "$shard_status" -ne 0 ] && [ "$status" -eq 0 ]; then status=$shard_status; fi
  done
  for package in $sharded; do cat "$log.${package##*/}" >> "$log"; done
  if [ "$is_postgres" -eq 1 ]; then
    "$RUNNER" skips -require-postgres -budget "$budget" -enforce-budget="$enforce_budget" "$log"
  else
    "$RUNNER" skips -budget "$budget" -enforce-budget="$enforce_budget" "$log"
  fi | tee "$log.report"
  summary_status=${PIPESTATUS[0]}
  if [ "$summary_status" -ne 0 ] && [ "$status" -eq 0 ]; then status=$summary_status; fi
  record "$label" "$status" "$start" "$log.report" "$log"
}
run_script() {
  local label="$1"
  shift
  printf '\n%s: %s\n' "$label" "$*"
  [ "$PLAN" -eq 0 ] || return 0
  STEP=$((STEP + 1))
  local log="$WORK/$STEP-$label.log" start=$SECONDS status
  env $SCRUB "$@" > "$log" 2>&1
  status=$?
  cat "$log"
  record "$label" "$status" "$start" "" "$log"
  if [ "$status" -eq 0 ]; then
    case "$label" in
      e2e-sqlite) rm -rf "$ARTIFACTS/sqlite" ;;
      e2e-postgres) rm -rf "$ARTIFACTS/postgres" ;;
      shell-checks) rm -rf "$SHELL_CHECKS_ARTIFACTS" ;;
    esac
  elif [ "$label" = shell-checks ] && [ -n "${SHELL_CHECKS_ARTIFACTS:-}" ]; then
    printf '  artifacts: %s\n' "$SHELL_CHECKS_ARTIFACTS" >> "$WORK/summary"
  fi
}
if [ "$ROLE" = pr ] && [ "$PLAN" -eq 0 ] && [ -n "$POSTGRES_INTEGRATION" ]; then
  check_postgres_ready || exit 1
fi
if [ "$ROLE" = load ] && [ "$PLAN" -eq 0 ] && [ "$POSTGRES" -eq 1 ]; then
  check_postgres_ready || exit 1
fi
if [ "$ROLE" = candidate ] || [ "$ROLE" = pr ]; then run_script static bash scripts/check.sh --static-only; fi
if [ "$ROLE" != integration ] && [ "$ROLE" != load ]; then run_go unit unit "$UNIT_TARGETS"; fi
if [ "$ROLE" = load ]; then
  run_go load-sqlite load-sqlite "$LOAD_TARGETS"
  if [ "$POSTGRES" -eq 1 ]; then run_go load-postgres load-postgres "$LOAD_TARGETS"; fi
elif [ "$ROLE" != unit ]; then
  run_go integration-sqlite sqlite "$INTEGRATION"
  if [ "$ROLE" != dev ] || [ "$POSTGRES" -eq 1 ]; then run_go integration-postgres postgres "$POSTGRES_INTEGRATION"; fi
fi
if [ "$ROLE" = dev ] && [ "$SWAGGER" -eq 1 ]; then
  run_script swagger bash scripts/swagger-gen.sh --check
  run_script contracts "$RUNNER" contracts
fi
if [ "$WEB" -eq 1 ]; then run_script web bash scripts/web-check.sh; fi
if [ "$ROLE" = candidate ]; then
  ARTIFACTS="$ROOT/web/e2e-artifacts/${WORK##*/}"
  if [ "$E2E_SQLITE" -eq 1 ]; then
    run_script e2e-sqlite env E2E_DATABASE=sqlite E2E_BUILD_STATE="$WORK/e2e-build" E2E_ARTIFACT_DIR="$ARTIFACTS/sqlite" bash scripts/web-e2e.sh
  fi
  if [ "$E2E_POSTGRES" -eq 1 ]; then
    run_script e2e-postgres env E2E_DATABASE=postgres E2E_BUILD_STATE="$WORK/e2e-build" E2E_ARTIFACT_DIR="$ARTIFACTS/postgres" bash scripts/web-e2e.sh
  fi
  SHELL_CHECKS_ARTIFACTS="$WORK/shell-checks"
  run_script shell-checks env E2E_BUILD_STATE="$WORK/e2e-build" SHELL_CHECKS_ARTIFACT_DIR="$SHELL_CHECKS_ARTIFACTS" bash scripts/shell-checks.sh
  if [ "$PLAN" -eq 0 ]; then
    rmdir "$ARTIFACTS" 2>/dev/null || true
    if [ -d "$ARTIFACTS" ]; then printf 'E2E failure artifacts: %s\n' "$ARTIFACTS"; fi
    if [ -d "$SHELL_CHECKS_ARTIFACTS" ]; then printf 'Shell-checks failure artifacts: %s\n' "$SHELL_CHECKS_ARTIFACTS"; fi
  fi
fi
if [ "$PLAN" -eq 0 ]; then
  printf '\nStep summary (skip means uncovered, not passed):\n'
  cat "$WORK/summary"
  if [ "${selection_status:-0}" -eq 1 ]; then printf 'selection=incomplete (conservative plan executed)\n'; fi
  printf 'Wall time: %ss; overall exit code: %s\n' "$((SECONDS - START))" "$FAILED"
fi
if [ "$PLAN" -eq 1 ] && [ "${selection_status:-0}" -ne 0 ]; then exit 1; fi
exit "$FAILED"

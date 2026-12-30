#!/usr/bin/env bash
# Run by layer; reuse test-runner selection/JSON summaries; testenv.sh owns database lifecycle.
set -u

usage() {
  cat <<'USAGE'
Usage:
  bash scripts/test.sh quick [base] [--plan]
  bash scripts/test.sh unit [--plan]
  bash scripts/test.sh integration [--plan] [--race]
  bash scripts/test.sh load [--plan] [--postgres]
  bash scripts/test.sh dev <base> [--plan] [--postgres] [--race]
  bash scripts/test.sh pr <base> [--plan] [--race]
  bash scripts/test.sh candidate <base> [--plan] [--race]

  quick       Fast inner loop on directly touched Go packages (-short, no -race) and Web files (vitest related + eslint)
  unit        Repository-wide go test -short -race -timeout=60s -count=1; no databases or subprocess tests
  integration Select by test imports, -timeout=3m -count=1; SQLite then PostgreSQL
  load        Database scale/perf benchmarks (MORNING_TEST_DATABASE_LOAD=1, no -race, -p=1); --postgres adds PostgreSQL
  dev         Selected unit + SQLite integration, Swagger/Web as needed; --postgres adds PostgreSQL
  pr          Parallel static checks, repository-wide unit, selected SQLite/PostgreSQL integration, selected Web
  candidate   Static checks, repository-wide unit, both integration backends, selected Web/E2E
  --plan      Print the plan without checks; actual candidate execution requires a clean tree
  --race      Enable race for integration too; release candidates use candidate <base> --race

PostgreSQL rounds use this workspace's testenv.sh DSN in a test container on the same Compose network.
The caller manages databases with testenv.sh up/down; unit and SQLite run on the host.
Budgets: top-level unit >1s and SQLite/PostgreSQL integration >5s are report-only by default.
Local non-CI runs enforce hard per-test budgets (quick 3s, unit 25s, non-race integration 30s; load exempt).
Each round reports budget overruns and the ten slowest packages; test/check failures or missing required PostgreSQL coverage fail.
USAGE
}
ROLE="${1:-}"
case "$ROLE" in
  -h|--help) usage; exit 0 ;;
  unit|integration|load) BASE=""; shift ;;
  quick)
    shift
    BASE=""
    if [ "$#" -gt 0 ]; then
      case "$1" in
        -*) ;;
        *) BASE="$1"; shift ;;
      esac
    fi
    ;;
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
    --race) [ "$ROLE" != load ] && [ "$ROLE" != quick ] || { usage >&2; exit 2; }; RACE=1 ;;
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
LOCAL_HARD_BUDGET=1
case "${CI:-}" in
  true|1) LOCAL_HARD_BUDGET=0 ;;
esac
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
ACTIVE_PIDS=""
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
  if [ -f "$WORK/e2e-build" ] && [ "${E2E_KEEP_STACK:-0}" != 1 ]; then
    local image
    IFS= read -r image < "$WORK/e2e-build"
    docker image rm -f "$image" >/dev/null 2>&1 || true
  fi
  if [ "$FAILED" -eq 0 ]; then rm -rf "$WORK"; else printf 'Raw failure logs: %s\n' "$WORK"; fi
  candidate_lock_release
}
trap cleanup EXIT
trap 'trap "" INT TERM; FAILED=1; stop_active_pids; exit 130' INT TERM
if [ "$PLAN" -eq 0 ]; then
  case "$ROLE" in
    candidate|pr) candidate_lock_acquire || exit 1 ;;
    unit|dev|quick) candidate_lock_wait "$ROOT" || exit 1 ;;
    *) candidate_lock_wait || exit 1 ;;
  esac
  printf 'Startup load: %s\n' "$(LC_ALL=C uptime)"
fi
START=$SECONDS
RUNNER="$WORK/test-runner"
ensure_web_deps() {
  [ -f "$ROOT/web/package-lock.json" ] || return 0
  if [ ! -x "$ROOT/web/node_modules/.bin/tsc" ] || ! cmp -s "$ROOT/web/package-lock.json" "$ROOT/web/node_modules/.check-package-lock.json"; then
    (
      cd "$ROOT/web" || exit 1
      npm ci --no-audit --no-fund && cp package-lock.json node_modules/.check-package-lock.json
    ) || return 1
  fi
}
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
STEP=0
LANE=""
SUMMARY_FILE="$WORK/summary"
: > "$SUMMARY_FILE"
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
      /^(fail pkg |over-budget: |hard-over-budget: )/ { details[++count] = $0 }
      END {
        if (!length(failed) || !length(over)) {
          print step " fail=unknown over-budget=unknown"
          exit
        }
        print step " fail=" failed " over-budget=" over
        for (idx = 1; idx <= count; idx++) print "  " details[idx]
      }' "$report"
  fi >> "$SUMMARY_FILE"
  if [ "$status" -ne 0 ] && [ -n "$log_path" ]; then
    printf '  log: %s\n' "$log_path" >> "$SUMMARY_FILE"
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
# Share the workspace PostgreSQL network; mount test source read-only, isolate Linux build cache in a named volume, and reuse host module cache.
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
  if [ -n "${PG_LANE_GOMAXPROCS:-}" ]; then
    extra_env+=(-e "GOMAXPROCS=$PG_LANE_GOMAXPROCS")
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
    -v "morning-gocache:/gocache" -v "$(go env GOMODCACHE):/gomodcache" \
    -e HOME=/tmp -e USER="$(id -un)" -e TZ -e GOCACHE=/gocache -e GOMODCACHE=/gomodcache \
    -e CGO_ENABLED="$cgo" -e GOFLAGS=-buildvcs=false \
    -e MORNING_TEST_POSTGRES_DSN -e MORNING_TEST_REQUIRE_POSTGRES=1 \
    ${extra_env[@]+"${extra_env[@]}"} \
    "$image" env $GO_SCRUB go test "$@"
)
step_log_path() {
  local label="$1" ext="$2"
  if [ -n "$LANE" ]; then
    printf '%s/lane-%s-%s-%s.%s' "$WORK" "$LANE" "$STEP" "$label" "$ext"
  else
    printf '%s/%s-%s.%s' "$WORK" "$STEP" "$label" "$ext"
  fi
}
run_go() {
  local label="$1" backend="$2" targets="$3" mod_root="${4:-.}" go_p="$GO_TEST_P_VALUE" go_parallel="$GO_TEST_PARALLEL_VALUE"
  local flags="" budget=5 enforce_budget=false hard_budget=0 use_race=0 is_postgres=0
  local -a host_env=() go_cmd=(go)
  if [ -n "$mod_root" ] && [ "$mod_root" != "." ]; then
    go_cmd=(go -C "$mod_root")
  fi
  case "$backend" in
    quick)
      flags="-short -count=1 -p=$go_p -parallel=$go_parallel -json -timeout=30s"
      budget=1
      if [ "$LOCAL_HARD_BUDGET" -eq 1 ]; then hard_budget=3; fi
      ;;
    unit)
      flags="-short -race -count=1 -p=$go_p -parallel=$go_parallel -json -timeout=60s"
      budget=1
      if [ "$LOCAL_HARD_BUDGET" -eq 1 ]; then hard_budget=25; fi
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
      if [ "$RACE" -eq 1 ]; then
        flags="-race $flags"
        use_race=1
      elif [ "$LOCAL_HARD_BUDGET" -eq 1 ]; then
        hard_budget=30
      fi
      flags="$flags -skip=/sqlite$"
      is_postgres=1
      ;;
    *)
      flags="-count=1 -p=$go_p -parallel=$go_parallel -json -timeout=3m"
      if [ "$RACE" -eq 1 ]; then
        flags="-race $flags"
        use_race=1
      elif [ "$LOCAL_HARD_BUDGET" -eq 1 ]; then
        hard_budget=30
      fi
      ;;
  esac
  if [ "$use_race" -eq 1 ]; then
    host_env+=("GORACE=$(gorace_value)")
  fi
  printf '\n%s: %s test %s %s (backend=%s)\n' "$label" "${go_cmd[*]}" "$flags" "${targets:-<no selected packages>}" "$backend"
  [ -n "$targets" ] || { printf '%s: not run (no selected packages)\n' "$label"; return; }
  if [ "$is_postgres" -eq 1 ]; then printf 'Execution: Linux test container on the testenv Compose network\n'; fi
  [ "$PLAN" -eq 0 ] || return 0
  STEP=$((STEP + 1))
  local log start=$SECONDS status=0 summary_status
  log="$(step_log_path "$label" jsonl)"
  if [ "$is_postgres" -eq 1 ]; then
    run_postgres $flags $targets > "$log" 2>&1 || status=$?
  else
    env $GO_SCRUB -u MORNING_TEST_POSTGRES_DSN -u MORNING_TEST_REQUIRE_POSTGRES \
      ${host_env[@]+"${host_env[@]}"} \
      "${go_cmd[@]}" test $flags $targets > "$log" 2>&1 || status=$?
  fi
  local -a skips_args=(-budget "$budget" -enforce-budget="$enforce_budget")
  if [ "$is_postgres" -eq 1 ]; then
    skips_args=(-require-postgres "${skips_args[@]}")
  fi
  if [ "$hard_budget" -ne 0 ]; then
    skips_args+=(-hard-budget "$hard_budget")
  fi
  "$RUNNER" skips "${skips_args[@]}" "$log" | tee "$log.report"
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
  local log start=$SECONDS status
  log="$(step_log_path "$label" log)"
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
    printf '  artifacts: %s\n' "$SHELL_CHECKS_ARTIFACTS" >> "$SUMMARY_FILE"
  fi
}
wait_pr_lane() {
  local lane="$1" pid="$2" status=0
  wait "$pid" || status=$?
  if [ -z "$(pgrep -g "$pid" 2>/dev/null || true)" ]; then
    remove_active_pid "$pid"
  fi
  if [ "$status" -ne 0 ]; then
    FAILED=1
  fi
  if [ -f "$WORK/summary-$lane" ]; then
    cat "$WORK/summary-$lane" >> "$WORK/summary"
  fi
  printf '\n=== lane: %s (exit=%s) ===\n' "$lane" "$status"
  if [ "$status" -ne 0 ]; then
    if [ -f "$WORK/lane-$lane.out" ]; then
      tail -n 120 "$WORK/lane-$lane.out"
    fi
    printf 'Lane %s full output: %s\n' "$lane" "$WORK/lane-$lane.out"
  else
    if [ -f "$WORK/summary-$lane" ]; then
      cat "$WORK/summary-$lane"
    fi
    if [ -f "$WORK/lane-$lane.out" ]; then
      grep -E '^(pass:|skip:|fail:|budget:|over-budget|hard-over-budget|slowest packages:|package-time:)' "$WORK/lane-$lane.out" || true
    fi
  fi
}
find_go_module_root() {
  local dir="$1"
  while [ -n "$dir" ] && [ "$dir" != "." ] && [ "$dir" != "/" ]; do
    if [ -f "$ROOT/$dir/go.mod" ]; then
      printf '%s' "$dir"
      return 0
    fi
    dir="$(dirname "$dir")"
  done
  printf '.'
}
dir_has_go_files() {
  local dir="$1" f
  [ -d "$ROOT/$dir" ] || return 1
  for f in "$ROOT/$dir"/*.go; do
    if [ -f "$f" ]; then
      return 0
    fi
  done
  return 1
}
if [ "$ROLE" = quick ]; then
  if [ -z "$BASE" ]; then
    if [ -n "$TREE_STATUS" ]; then
      BASE="HEAD"
    elif git rev-parse --verify --quiet origin/main >/dev/null 2>&1; then
      BASE="origin/main"
    elif git rev-parse --verify --quiet HEAD~1 >/dev/null 2>&1; then
      BASE="HEAD~1"
    else
      BASE="HEAD"
    fi
  fi
  quick_merge_base="$(git merge-base "$BASE" HEAD)" || {
    printf "test.sh: cannot resolve merge-base for '%s'\n" "$BASE" >&2
    exit 2
  }
  {
    git -c core.quotepath=false diff -z --name-only "$quick_merge_base"
    git -c core.quotepath=false ls-files -z --others --exclude-standard
  } > "$WORK/quick-changed.nul"
  : > "$WORK/quick-go-entries"
  QUICK_WEB_VITEST_PATHS=()
  QUICK_WEB_ESLINT_PATHS=()
  while IFS= read -r -d '' file; do
    [ -n "$file" ] || continue
    case "$file" in
      *.go)
        dir="$(dirname "$file")"
        if dir_has_go_files "$dir"; then
          mod_root="$(find_go_module_root "$dir")"
          if [ "$mod_root" = "." ]; then
            if [ "$dir" = "." ]; then
              pkg_rel="."
            else
              pkg_rel="./$dir"
            fi
          elif [ "$dir" = "$mod_root" ]; then
            pkg_rel="."
          else
            pkg_rel="./${dir#"$mod_root"/}"
          fi
          printf '%s\t%s\n' "$mod_root" "$pkg_rel" >> "$WORK/quick-go-entries"
        fi
        ;;
      web/src/*.ts|web/src/*.tsx|web/src/*.js|web/src/*.jsx)
        if [ -f "$ROOT/$file" ]; then
          dup=0
          if [ "${#QUICK_WEB_ESLINT_PATHS[@]}" -gt 0 ]; then
            for existing in "${QUICK_WEB_ESLINT_PATHS[@]}"; do
              if [ "$existing" = "$file" ]; then dup=1; break; fi
            done
          fi
          if [ "$dup" -eq 0 ]; then
            QUICK_WEB_ESLINT_PATHS+=("$file")
            QUICK_WEB_VITEST_PATHS+=("${file#web/}")
          fi
        fi
        ;;
      plugins/*.ts|plugins/*.tsx|plugins/*.js|plugins/*.jsx)
        if [ -f "$ROOT/$file" ]; then
          dup=0
          if [ "${#QUICK_WEB_ESLINT_PATHS[@]}" -gt 0 ]; then
            for existing in "${QUICK_WEB_ESLINT_PATHS[@]}"; do
              if [ "$existing" = "$file" ]; then dup=1; break; fi
            done
          fi
          if [ "$dup" -eq 0 ]; then
            QUICK_WEB_ESLINT_PATHS+=("$file")
            QUICK_WEB_VITEST_PATHS+=("../$file")
          fi
        fi
        ;;
    esac
  done < "$WORK/quick-changed.nul"
  LC_ALL=C sort -u "$WORK/quick-go-entries" > "$WORK/quick-go-entries.sorted"
  QUICK_GO_DISPLAY=""
  while IFS=$'\t' read -r mod_root pkg_rel; do
    [ -n "$mod_root" ] || continue
    if [ "$mod_root" = "." ]; then
      disp="$pkg_rel"
    elif [ "$pkg_rel" = "." ]; then
      disp="./$mod_root"
    else
      disp="./$mod_root/${pkg_rel#./}"
    fi
    QUICK_GO_DISPLAY="${QUICK_GO_DISPLAY:+$QUICK_GO_DISPLAY }$disp"
  done < "$WORK/quick-go-entries.sorted"
  printf 'Mode: quick   HEAD: %s   base: %s\n' "$(git rev-parse --short HEAD)" "$BASE"
  printf 'quick Go packages: %s\n' "${QUICK_GO_DISPLAY:-none}"
  if [ "${#QUICK_WEB_ESLINT_PATHS[@]}" -gt 0 ]; then
    printf 'quick Web files: %s\n' "${QUICK_WEB_ESLINT_PATHS[*]}"
  else
    printf 'quick Web files: none\n'
  fi
  if [ -z "$QUICK_GO_DISPLAY" ] && [ "${#QUICK_WEB_ESLINT_PATHS[@]}" -eq 0 ]; then
    printf 'quick: no directly touched Go or Web files; nothing to run\n'
    exit 0
  fi
  if [ -s "$WORK/quick-go-entries.sorted" ]; then
    if [ "$PLAN" -eq 0 ]; then
      go build -o "$RUNNER" ./scripts/test-runner || exit 1
    fi
    cur_mod=""
    cur_pkgs=""
    while IFS=$'\t' read -r mod_root pkg_rel; do
      [ -n "$mod_root" ] || continue
      if [ -n "$cur_mod" ] && [ "$mod_root" != "$cur_mod" ]; then
        if [ "$cur_mod" = "." ]; then
          run_go quick quick "$cur_pkgs" "."
        else
          run_go "quick-${cur_mod//\//-}" quick "$cur_pkgs" "$cur_mod"
        fi
        cur_pkgs=""
      fi
      cur_mod="$mod_root"
      cur_pkgs="${cur_pkgs:+$cur_pkgs }$pkg_rel"
    done < "$WORK/quick-go-entries.sorted"
    if [ -n "$cur_mod" ]; then
      if [ "$cur_mod" = "." ]; then
        run_go quick quick "$cur_pkgs" "."
      else
        run_go "quick-${cur_mod//\//-}" quick "$cur_pkgs" "$cur_mod"
      fi
    fi
  fi
  if [ "${#QUICK_WEB_ESLINT_PATHS[@]}" -gt 0 ]; then
    if [ "$PLAN" -eq 0 ]; then
      ensure_web_deps || exit 1
    fi
    run_script quick-vitest bash -c 'cd "$1" && shift && exec "$@"' _ "$ROOT/web" "$ROOT/web/node_modules/.bin/vitest" related --run --passWithNoTests "${QUICK_WEB_VITEST_PATHS[@]}"
    run_script quick-eslint "$ROOT/web/node_modules/.bin/eslint" --config ./web/eslint.config.cjs --no-error-on-unmatched-pattern --format ./web/eslint-formatter.js "${QUICK_WEB_ESLINT_PATHS[@]}"
  fi
  if [ "$PLAN" -eq 0 ]; then
    printf '\nStep summary (skip means uncovered, not passed):\n'
    cat "$WORK/summary"
    printf 'Wall time: %ss; overall exit code: %s\n' "$((SECONDS - START))" "$FAILED"
  fi
  exit "$FAILED"
fi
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
LOAD_TARGETS="./internal/morning/db ./internal/morning/http ./internal/workflow/db ./internal/morning/service/library"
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
if [ "$ROLE" = pr ] && [ "$PLAN" -eq 0 ] && [ -n "$POSTGRES_INTEGRATION" ]; then
  check_postgres_ready || exit 1
fi
if [ "$ROLE" = load ] && [ "$PLAN" -eq 0 ] && [ "$POSTGRES" -eq 1 ]; then
  check_postgres_ready || exit 1
fi
if [ "$ROLE" = pr ]; then
  if [ "$PLAN" -eq 1 ]; then
    run_script static bash scripts/check.sh --static-only
    run_go unit unit "$UNIT_TARGETS"
    run_go integration-sqlite sqlite "$INTEGRATION"
    run_go integration-postgres postgres "$POSTGRES_INTEGRATION"
    if [ "$WEB" -eq 1 ]; then
      run_script web-test bash scripts/web-check.sh --test-only
      run_script web-build bash scripts/web-check.sh --build-only
    fi
  else
    ensure_web_deps || exit 1
    pr_lanes=2
    if [ -n "$POSTGRES_INTEGRATION" ]; then pr_lanes=$((pr_lanes + 1)); fi
    if [ "$WEB" -eq 1 ]; then pr_lanes=$((pr_lanes + 1)); fi
    static_pid=""
    go_pid=""
    postgres_pid=""
    web_test_pid=""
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
      FAILED=0
      STEP=0
      LANE=static
      SUMMARY_FILE="$WORK/summary-static"
      : > "$SUMMARY_FILE"
      if [ "$pr_lanes" -ge 3 ] && [ -z "${GOMAXPROCS:-}" ]; then export GOMAXPROCS=4; fi
      run_script static bash scripts/check.sh --static-only
      exit "$FAILED"
    ) </dev/null > "$WORK/lane-static.out" 2>&1 &
    static_pid=$!
    set +m
    ACTIVE_PIDS="$ACTIVE_PIDS $static_pid"
    if [ "$INTERRUPTED" -ne 0 ]; then
      FAILED=1
      exit 130
    fi
    set -m
    (
      set +m
      trap - EXIT INT TERM
      CANDIDATE_LOCK_OWNED=0
      FAILED=0
      STEP=0
      LANE=go
      SUMMARY_FILE="$WORK/summary-go"
      : > "$SUMMARY_FILE"
      if [ "$pr_lanes" -ge 3 ]; then
        if [ -z "${GOMAXPROCS:-}" ]; then export GOMAXPROCS=5; fi
      fi
      run_go unit unit "$UNIT_TARGETS"
      run_go integration-sqlite sqlite "$INTEGRATION"
      exit "$FAILED"
    ) </dev/null > "$WORK/lane-go.out" 2>&1 &
    go_pid=$!
    set +m
    ACTIVE_PIDS="$ACTIVE_PIDS $go_pid"
    if [ "$INTERRUPTED" -ne 0 ]; then
      FAILED=1
      exit 130
    fi
    if [ -n "$POSTGRES_INTEGRATION" ]; then
      if [ "$INTERRUPTED" -ne 0 ]; then
        FAILED=1
        exit 130
      fi
      set -m
      (
        set +m
        trap - EXIT INT TERM
        CANDIDATE_LOCK_OWNED=0
        FAILED=0
        STEP=0
        LANE=postgres
        SUMMARY_FILE="$WORK/summary-postgres"
        : > "$SUMMARY_FILE"
        if [ "$pr_lanes" -ge 3 ]; then
          if [ -z "${GOMAXPROCS:-}" ]; then PG_LANE_GOMAXPROCS=3; fi
          if [ -z "${GO_TEST_P:-}" ]; then GO_TEST_P_VALUE=3; fi
          if [ -z "${GO_TEST_PARALLEL:-}" ]; then GO_TEST_PARALLEL_VALUE=3; fi
        fi
        run_go integration-postgres postgres "$POSTGRES_INTEGRATION"
        exit "$FAILED"
      ) </dev/null > "$WORK/lane-postgres.out" 2>&1 &
      postgres_pid=$!
      set +m
      ACTIVE_PIDS="$ACTIVE_PIDS $postgres_pid"
      if [ "$INTERRUPTED" -ne 0 ]; then
        FAILED=1
        exit 130
      fi
    else
      printf '\nintegration-postgres: not run (no selected packages)\n'
    fi
    if [ "$WEB" -eq 1 ]; then
      if [ "$INTERRUPTED" -ne 0 ]; then
        FAILED=1
        exit 130
      fi
      set -m
      (
        set +m
        trap - EXIT INT TERM
        CANDIDATE_LOCK_OWNED=0
        FAILED=0
        STEP=0
        LANE=web-test
        SUMMARY_FILE="$WORK/summary-web-test"
        : > "$SUMMARY_FILE"
        if [ "$pr_lanes" -ge 3 ] && [ -z "${MORNING_VITEST_MAX_WORKERS:-}" ]; then
          export MORNING_VITEST_MAX_WORKERS=5
        fi
        run_script web-test bash scripts/web-check.sh --test-only
        exit "$FAILED"
      ) </dev/null > "$WORK/lane-web-test.out" 2>&1 &
      web_test_pid=$!
      set +m
      ACTIVE_PIDS="$ACTIVE_PIDS $web_test_pid"
      if [ "$INTERRUPTED" -ne 0 ]; then
        FAILED=1
        exit 130
      fi
    fi
    trap 'trap "" INT TERM; FAILED=1; stop_active_pids; exit 130' INT TERM
    if [ "$INTERRUPTED" -ne 0 ]; then
      trap '' INT TERM
      FAILED=1
      exit 130
    fi
    wait_pr_lane static "$static_pid"
    wait_pr_lane go "$go_pid"
    if [ -n "$postgres_pid" ]; then
      wait_pr_lane postgres "$postgres_pid"
    fi
    if [ -n "$web_test_pid" ]; then
      wait_pr_lane web-test "$web_test_pid"
    fi
    if [ "$WEB" -eq 1 ]; then
      run_script web-build bash scripts/web-check.sh --build-only
    fi
  fi
else
  if [ "$ROLE" = candidate ]; then run_script static bash scripts/check.sh --static-only; fi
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
fi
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

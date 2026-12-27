#!/usr/bin/env bash
set -euo pipefail

# Browser E2E: run the fixed browser regression suite in containers.
#
# Stack under test = runtime image (Dockerfile) + deploy/compose.yaml + web/e2e/compose.morning.yaml.
# Test stack = web/e2e/compose.yaml (fake model, testsource control API, Playwright runner).
#
# E2E_DATABASE is the only variant switch: sqlite (default) or postgres. PostgreSQL also adds
# web/e2e/compose.morning.postgres.yaml and enables the deployment postgres profile; specs stay the same.
# Invalid values fail without falling back to SQLite. After specs and before teardown, real psql
# queries this run's writes (the testsource Channel). Missing tables or records fail,
# so passing Playwright cannot hide a missing override or a backend/DSN changed back to SQLite.
# The two Compose projects communicate only through random host-published ports for each run.
# No host browser or fixed loopback port is needed. Extra arguments pass to playwright test.
#
# This script owns lifecycle: build image, start both stacks, run cases, remove projects/volumes/image.
# Pass --build-only (with E2E_BUILD_STATE set) to build the runtime image and testsource once without starting stacks.
# Default host artifacts: web/e2e-artifacts/<run>/<database>/{test-results,playwright-report}.
# E2E_ARTIFACT_DIR overrides output; candidates isolate local CI runs/variants to retain earlier artifacts.
# E2E_STATE_FILE overrides bin/e2e/last-run.env so concurrent or sequential variants never clobber shared state.
# E2E_KEEP_STACK=1 retains projects and image and prints addresses and manual cleanup commands.

BUILD_ONLY=0
if [ "${1:-}" = "--build-only" ]; then
  BUILD_ONLY=1
  shift
  if [ "$#" -gt 0 ]; then
    echo "web-e2e.sh: --build-only does not accept Playwright arguments" >&2
    exit 2
  fi
  if [ -z "${E2E_BUILD_STATE:-}" ]; then
    echo "web-e2e.sh: --build-only requires E2E_BUILD_STATE" >&2
    exit 2
  fi
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
. "$ROOT/scripts/candidate-lock.sh"
candidate_lock_init
trap 'exit 130' INT
trap 'exit 143' TERM
candidate_lock_wait

TEST_FILES=(-f web/e2e/compose.yaml)
BIN_DIR="$ROOT/bin/e2e"

stage() {
  printf '[%s +%ss] web-e2e.sh: %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$SECONDS" "$*"
}

# E2E_DATABASE is the only morning database-variant switch; SQLite is the default.
# PostgreSQL reuses deploy/compose.yaml's postgres profile (postgres:18 with pg_isready healthchecks).
# This script enables the profile and adds the override; cases, specs, and assertions do not branch by database.
E2E_DATABASE="${E2E_DATABASE:-sqlite}"
MORNING_PROFILE=""
case "$E2E_DATABASE" in
  sqlite)
    MORNING_FILES=(-f deploy/compose.yaml -f web/e2e/compose.morning.yaml)
    ;;
  postgres)
    MORNING_FILES=(-f deploy/compose.yaml -f web/e2e/compose.morning.yaml -f web/e2e/compose.morning.postgres.yaml)
    MORNING_PROFILE="postgres"
    ;;
  *)
    echo "web-e2e.sh: E2E_DATABASE accepts only sqlite or postgres, got ${E2E_DATABASE}; no fallback" >&2
    exit 1
    ;;
esac

# Synthetic password for this run's temporary instance; Compose passes it to PostgreSQL and morning's DSN.
E2E_POSTGRES_PASSWORD="e2e-postgres-only"
export MORNING_POSTGRES_PASSWORD="$E2E_POSTGRES_PASSWORD"

# Define the synthetic admin once for container setup, spec login, and testsource registration.
E2E_ADMIN_KEY="e2e-admin-key-123"

if ! command -v docker >/dev/null 2>&1; then
  echo "web-e2e.sh: Docker with Compose v2 is required" >&2
  exit 1
fi
if ! docker compose version >/dev/null 2>&1; then
  echo "web-e2e.sh: docker compose (Compose v2) is required" >&2
  exit 1
fi

# deploy_config parses deployment Compose in temporary directory `$1`, writing stdout/stderr to `$2`/`$3`.
# Pass remaining arguments to `config`. `env -u` masks shell MORNING_PUBLIC_URL; `--env-file .env`
# uses only the temporary file for interpolation, without implicit Compose discovery of the current .env.
deploy_config() {
  local dir="$1" out="$2" err="$3"
  shift 3
  ( cd "$dir" && env -u MORNING_PUBLIC_URL docker compose -p morning-deploy-check \
      --env-file .env -f compose.yaml config "$@" ) >"$out" 2>"$err"
}

# deploy_config_origin reads the service origin from `docker compose config --format json`.
# Non-string values (such as a parsed list) exit nonzero; the caller treats them as unreadable.
deploy_config_origin() {
  node -e '
    const fs = require("node:fs");
    const cfg = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
    const env = ((cfg.services || {}).morning || {}).environment || {};
    if (typeof env.MORNING_PUBLIC_URL !== "string") process.exit(1);
    process.stdout.write(env.MORNING_PUBLIC_URL);
  ' "$1"
}

# check_deploy_public_url_optional parses real deploy/compose.yaml without creating containers
# to assert optional MORNING_PUBLIC_URL interpolation:
#   1. Missing entry: docker compose config succeeds with empty MORNING_PUBLIC_URL (no fixed localhost/port fallback).
#   2. Empty entry: succeeds with empty MORNING_PUBLIC_URL.
#   3. Provided value: parses successfully with the exact input origin.
check_deploy_public_url_optional() {
  local tmpdir err out want_origin origin failed=0
  tmpdir="$(mktemp -d "${TMPDIR:-/tmp}/morning-deploy-check.XXXXXX")" || {
    echo "web-e2e.sh: deployment Compose check failed (create temporary directory)" >&2
    return 1
  }
  err="$tmpdir/stderr.log"
  out="$tmpdir/stdout.log"
  want_origin="http://127.0.0.1:18080"
  if ! cp deploy/compose.yaml "$tmpdir/compose.yaml" ||
    ! grep -v '^#\? *MORNING_PUBLIC_URL=' deploy/.env.example > "$tmpdir/env.base"; then
    echo "web-e2e.sh: deployment Compose check failed (prepare temporary deploy/compose.yaml and deploy/.env.example)" >&2
    rm -rf "$tmpdir"
    return 1
  fi

  # Case 1: missing entry must succeed and resolve to empty string (no hidden default origin).
  cp "$tmpdir/env.base" "$tmpdir/.env"
  if ! deploy_config "$tmpdir" "$out" "$err" --format json; then
    echo "web-e2e.sh: deployment Compose check failed (case 1: config failed without MORNING_PUBLIC_URL in .env): $(head -n 3 "$err" | tr '\n' ' ')" >&2
    failed=1
  elif ! origin="$(deploy_config_origin "$out" 2>"$err")"; then
    echo "web-e2e.sh: deployment Compose check failed (case 1: cannot read services.morning.environment.MORNING_PUBLIC_URL): $(head -n 3 "$err" | tr '\n' ' ')" >&2
    failed=1
  elif [ -n "$origin" ]; then
    echo "web-e2e.sh: deployment Compose check failed (case 1: missing MORNING_PUBLIC_URL resolved to ${origin}, expected empty)" >&2
    failed=1
  fi

  # Case 2: explicit empty value must also succeed and stay empty.
  { cat "$tmpdir/env.base"; printf 'MORNING_PUBLIC_URL=\n'; } > "$tmpdir/.env"
  if ! deploy_config "$tmpdir" "$out" "$err" --format json; then
    echo "web-e2e.sh: deployment Compose check failed (case 2: config failed with empty MORNING_PUBLIC_URL): $(head -n 3 "$err" | tr '\n' ' ')" >&2
    failed=1
  elif ! origin="$(deploy_config_origin "$out" 2>"$err")"; then
    echo "web-e2e.sh: deployment Compose check failed (case 2: cannot read services.morning.environment.MORNING_PUBLIC_URL): $(head -n 3 "$err" | tr '\n' ' ')" >&2
    failed=1
  elif [ -n "$origin" ]; then
    echo "web-e2e.sh: deployment Compose check failed (case 2: empty MORNING_PUBLIC_URL resolved to ${origin}, expected empty)" >&2
    failed=1
  fi

  # Case 3: valid input must parse with the exact input origin.
  { cat "$tmpdir/env.base"; printf 'MORNING_PUBLIC_URL=%s\n' "$want_origin"; } > "$tmpdir/.env"
  if ! deploy_config "$tmpdir" "$out" "$err" --format json; then
    echo "web-e2e.sh: deployment Compose check failed (case 3: config failed with MORNING_PUBLIC_URL=${want_origin}): $(head -n 3 "$err" | tr '\n' ' ')" >&2
    failed=1
  elif ! origin="$(deploy_config_origin "$out" 2>"$err")"; then
    echo "web-e2e.sh: deployment Compose check failed (case 3: cannot read services.morning.environment.MORNING_PUBLIC_URL): $(head -n 3 "$err" | tr '\n' ' ')" >&2
    failed=1
  elif [ "$origin" != "$want_origin" ]; then
    echo "web-e2e.sh: deployment Compose check failed (case 3: resolved origin is ${origin:-empty}, expected ${want_origin})" >&2
    failed=1
  fi

  rm -rf "$tmpdir"
  [ "$failed" -eq 0 ] || return 1
  echo "web-e2e.sh: deploy/compose.yaml optional MORNING_PUBLIC_URL check passed (missing and empty stay empty; provided origin=${want_origin})"
}

# Check optional interpolation before startup.
stage "Check optional MORNING_PUBLIC_URL in deploy/compose.yaml"
if ! check_deploy_public_url_optional; then
  echo "web-e2e.sh: deployment Compose optional MORNING_PUBLIC_URL check failed; stopping stack startup" >&2
  exit 1
fi

# Build binaries and test services for the host Docker architecture, keeping image paths/platforms aligned without emulation.
ARCH="$(docker version --format '{{.Server.Arch}}' 2>/dev/null || true)"
if [ -z "$ARCH" ]; then
  ARCH="$(go env GOHOSTARCH)"
fi
E2E_PLATFORM="linux/$ARCH"
export E2E_PLATFORM

# pick_free_ports binds N temporary ports on 0.0.0.0 together, prints their assigned numbers, then closes all.
# Node.js is already required for the console build; no new dependency is needed.
pick_free_ports() {
  node -e '
    const net = require("node:net");
    const count = Number(process.argv[1]);
    const servers = Array.from({ length: count }, () => net.createServer());
    let listening = 0;
    servers.forEach((server) => {
      server.on("error", (err) => {
        console.error("pick_free_ports: " + err.message);
        process.exit(1);
      });
      server.listen(0, "0.0.0.0", () => {
        listening += 1;
        if (listening !== count) return;
        console.log(servers.map((s) => s.address().port).join("\n"));
        servers.forEach((s) => s.close());
      });
    });
  ' "$1"
}

# Random suffixes avoid collisions with other runs, stable deployments, and the host morning:latest image,
# and give each run fresh volumes.
RUN_ID="$(date +%Y%m%d%H%M%S)-$$-$RANDOM"
IMAGE="morning-e2e:$RUN_ID"
SHARED_IMAGE=0
# The candidate owns this run's temporary build state and image; no caching across candidates.
if [ -n "${E2E_BUILD_STATE:-}" ] && [ -f "$E2E_BUILD_STATE" ]; then
  { IFS= read -r IMAGE; IFS= read -r built_platform; } < "$E2E_BUILD_STATE"
  if [ "$built_platform" != "$E2E_PLATFORM" ] ||
    [ ! -x "$BIN_DIR/testsource" ] ||
    ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
    echo "web-e2e.sh: shared build artifacts for this run are unavailable" >&2
    exit 1
  fi
  SHARED_IMAGE=1
fi

if [ "$BUILD_ONLY" -eq 1 ]; then
  if [ "$SHARED_IMAGE" -eq 1 ]; then
    stage "Reuse this run's host build and runtime image $IMAGE"
    exit 0
  fi
  build_only_cleanup() {
    local status=$?
    if [ "$SHARED_IMAGE" -eq 0 ]; then
      docker image rm -f "$IMAGE" >/dev/null 2>&1 || true
    fi
    return "$status"
  }
  trap 'build_only_cleanup' EXIT
  mkdir -p "$BIN_DIR" "$(dirname "$E2E_BUILD_STATE")"
  stage "Build console and morning binary for ${E2E_PLATFORM}"
  bash scripts/build.sh linux "$ARCH"
  stage "Build testsource binary for ${E2E_PLATFORM}"
  CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$BIN_DIR/testsource" ./internal/morningcli/integration/testsource/cmd/testsource
  stage "Build runtime image $IMAGE"
  docker build --platform "$E2E_PLATFORM" -t "$IMAGE" .
  printf '%s\n%s\n' "$IMAGE" "$E2E_PLATFORM" > "$E2E_BUILD_STATE"
  SHARED_IMAGE=1
  stage "Build-only image ready: $IMAGE (${E2E_PLATFORM})"
  exit 0
fi

E2E_ARTIFACT_DIR="${E2E_ARTIFACT_DIR:-$ROOT/web/e2e-artifacts/$RUN_ID/$E2E_DATABASE}"
mkdir -p "$E2E_ARTIFACT_DIR"
E2E_ARTIFACT_DIR="$(cd "$E2E_ARTIFACT_DIR" && pwd)"
export E2E_ARTIFACT_DIR
stage "Host artifacts: $E2E_ARTIFACT_DIR/test-results; HTML: $E2E_ARTIFACT_DIR/playwright-report/index.html"
MORNING_PROJECT="morning-e2e-morning-$RUN_ID"
TEST_PROJECT="morning-e2e-tests-$RUN_ID"

stage "Prepare isolated projects, ports, and database variant ${E2E_DATABASE}"
PORTS="$(pick_free_ports 2)"
MORNING_HOST_PORT="$(printf '%s\n' "$PORTS" | sed -n 1p)"
MODEL_HOST_PORT="$(printf '%s\n' "$PORTS" | sed -n 2p)"

# Cross-project access uses host-published ports: the browser/runner reaches morning through its stack port,
# and morning reaches the fake model through the test stack port. Addresses must work inside the other container,
# so use Docker host.docker.internal (the host gateway) where extra_hosts is allowed, not loopback.
E2E_BASE_URL="http://host.docker.internal:$MORNING_HOST_PORT"
E2E_MODEL_URL="http://host.docker.internal:$MODEL_HOST_PORT"
# testsource shares the runner network namespace because it listens only on 127.0.0.1; Docker forbids extra_hosts
# there, so supply the same host address as the literal default bridge gateway.
E2E_HOST_ADDRESS="$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' bridge 2>/dev/null || true)"
if [ -z "$E2E_HOST_ADDRESS" ]; then
  echo "web-e2e.sh: cannot read the host gateway from the default Docker bridge network" >&2
  exit 1
fi
export MORNING_HOST_PORT
export MORNING_IMAGE="$IMAGE"
export MORNING_PUBLIC_URL="$E2E_BASE_URL"
export MORNING_ADMIN_KEY="$E2E_ADMIN_KEY"
export E2E_BASE_URL
export E2E_MODEL_URL
export E2E_MODEL_HOST_PORT="$MODEL_HOST_PORT"
export E2E_HOST_ADDRESS
export E2E_ADMIN_KEY="$E2E_ADMIN_KEY"
# Save this run's interpolation variables to E2E_STATE_FILE (default Git-ignored bin/e2e/last-run.env).
# After E2E_KEEP_STACK, --env-file replays cleanup without manually reconstructing environment variables.
STATE_FILE="${E2E_STATE_FILE:-$BIN_DIR/last-run.env}"
mkdir -p "$(dirname "$STATE_FILE")"
cat > "$STATE_FILE" <<EOF
# Latest browser E2E stack parameters; overwritten by scripts/web-e2e.sh on each run.
MORNING_HOST_PORT=$MORNING_HOST_PORT
MORNING_IMAGE=$IMAGE
E2E_DATABASE=$E2E_DATABASE
E2E_ARTIFACT_DIR=$E2E_ARTIFACT_DIR
MORNING_POSTGRES_PASSWORD=$E2E_POSTGRES_PASSWORD
MORNING_PUBLIC_URL=$MORNING_PUBLIC_URL
MORNING_ADMIN_KEY=$E2E_ADMIN_KEY
E2E_BASE_URL=$E2E_BASE_URL
E2E_MODEL_URL=$E2E_MODEL_URL
E2E_MODEL_HOST_PORT=$MODEL_HOST_PORT
E2E_HOST_ADDRESS=$E2E_HOST_ADDRESS
E2E_ADMIN_KEY=$E2E_ADMIN_KEY
E2E_PLATFORM=$E2E_PLATFORM
EOF

# compose_morning needs --profile for PostgreSQL; up and down use the same arguments.
# Avoid optional arrays: macOS Bash 3.2 fails on empty array expansion under set -u.
compose_morning() {
  if [ -n "$MORNING_PROFILE" ]; then
    docker compose -p "$MORNING_PROJECT" --profile "$MORNING_PROFILE" "${MORNING_FILES[@]}" "$@"
  else
    docker compose -p "$MORNING_PROJECT" "${MORNING_FILES[@]}" "$@"
  fi
}

compose_test() {
  docker compose "${TEST_FILES[@]}" -p "$TEST_PROJECT" "$@"
}

# pg_query runs a read-only query in the PostgreSQL variant container and prints the first column.
# Use the container's POSTGRES_USER/POSTGRES_DB, not fixed deployment defaults. Feed SQL through stdin
# (psql -f -) so variables such as :'name' expand; psql -c does not interpolate variables.
pg_query() {
  local sql="$1"
  shift
  printf '%s\n' "$sql" | compose_morning exec -T postgres sh -c \
    'exec psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1 "$@" -f -' sh "$@"
}

# check_pg_rows requires at least one PostgreSQL row; query errors (missing table/connection) and zero rows fail.
check_pg_rows() {
  local label="$1"
  local sql="$2"
  shift 2
  local out
  if ! out="$(pg_query "$sql" "$@")"; then
    printf 'web-e2e.sh: PostgreSQL variant check failed (%s): query error, table or column missing\n' "$label" >&2
    return 1
  fi
  case "$out" in
    '' | *[!0-9]*)
      printf 'web-e2e.sh: PostgreSQL variant check failed (%s): row count is not an integer: %s\n' "$label" "$out" >&2
      return 1
      ;;
  esac
  if [ "$out" -lt 1 ]; then
    printf 'web-e2e.sh: PostgreSQL variant check failed (%s): 0 rows in PostgreSQL\n' "$label" >&2
    return 1
  fi
  printf 'web-e2e.sh: PostgreSQL variant check passed (%s: %s rows)\n' "$label" "$out"
  return 0
}

# verify_postgres_writes queries this run's data through real psql after specs and before teardown.
# If morning still uses SQLite (missing override or backend/DSN changed back), tables or records are absent.
# Exit nonzero instead of leaving a false impression from passing Playwright.
# Check tables/rows, not container variables or connection availability; cases do not branch by database.
verify_postgres_writes() {
  local failed=0
  # testsource registers through the real SDK during readiness; only this run's sync path writes this record.
  check_pg_rows "testsource in channels" \
    "select count(*) from channels where type = :'type' and account_id = :'account'" \
    -v type=mock -v account=testsource@e2e || failed=1
  return "$failed"
}

print_manual_cleanup() {
  echo "web-e2e.sh: Manual cleanup for this run (parameters saved in ${STATE_FILE}):"
  if [ -n "$MORNING_PROFILE" ]; then
    echo "  docker compose --env-file $STATE_FILE --profile $MORNING_PROFILE -p $MORNING_PROJECT -f deploy/compose.yaml -f web/e2e/compose.morning.yaml -f web/e2e/compose.morning.postgres.yaml down -v"
  else
    echo "  docker compose --env-file $STATE_FILE -p $MORNING_PROJECT -f deploy/compose.yaml -f web/e2e/compose.morning.yaml down -v"
  fi
  echo "  docker compose --env-file $STATE_FILE -p $TEST_PROJECT -f web/e2e/compose.yaml down -v"
  echo "  docker image rm -f $IMAGE"
}

# cleanup removes projects, volumes, and the temporary image on exit; E2E_KEEP_STACK=1 retains them and prints addresses.
cleanup() {
  local status=$?
  stage "Clean up ${E2E_DATABASE} stacks (exit ${status})"
  if [ "${E2E_KEEP_STACK:-0}" = "1" ]; then
    echo "web-e2e.sh: E2E_KEEP_STACK=1, retained stacks:"
    echo "  morning: ${E2E_BASE_URL} (admin key ${E2E_ADMIN_KEY})"
    echo "  Fake model: $E2E_MODEL_URL"
    print_manual_cleanup
    return
  fi
  compose_test down -v --remove-orphans >/dev/null 2>&1 || true
  compose_morning down -v --remove-orphans >/dev/null 2>&1 || true
  if [ "$SHARED_IMAGE" -eq 0 ]; then
    docker image rm -f "$IMAGE" >/dev/null 2>&1 || true
  fi
  stage "${E2E_DATABASE} finished (exit ${status})"
  return "$status"
}
trap 'cleanup' EXIT

if [ "$SHARED_IMAGE" -eq 0 ]; then
  mkdir -p "$BIN_DIR"
  stage "Build console and morning binary for ${E2E_PLATFORM}"
  bash scripts/build.sh linux "$ARCH"
  stage "Build testsource binary for ${E2E_PLATFORM}"
  CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$BIN_DIR/testsource" ./internal/morningcli/integration/testsource/cmd/testsource
  stage "Build runtime image $IMAGE"
  docker build --platform "$E2E_PLATFORM" -t "$IMAGE" .
  if [ -n "${E2E_BUILD_STATE:-}" ]; then
    mkdir -p "$(dirname "$E2E_BUILD_STATE")"
    printf '%s\n%s\n' "$IMAGE" "$E2E_PLATFORM" > "$E2E_BUILD_STATE"
    SHARED_IMAGE=1
  fi
else
  stage "Reuse this run's host build and runtime image $IMAGE"
fi

stage "Start morning stack (${MORNING_PROJECT}, host port ${MORNING_HOST_PORT}, database ${E2E_DATABASE})"
compose_morning up -d --wait --wait-timeout 180
stage "Start test stack and install runner dependencies (${TEST_PROJECT}, fake-model host port ${MODEL_HOST_PORT})"
compose_test up -d --wait --wait-timeout 600

set +e
stage "Run ${E2E_DATABASE} Playwright"
compose_test exec -T runner npx playwright test "$@"
STATUS=$?
set -e

if [ "$STATUS" -ne 0 ]; then
  echo "web-e2e.sh: playwright exited ${STATUS}; appending recent server logs" >&2
  compose_morning logs --tail 50 morning >&2 || true
  compose_test logs --tail 50 testsource model >&2 || true
fi

# Verify PostgreSQL using the real database before teardown; passing Playwright does not prove the backend.
if [ "$E2E_DATABASE" = "postgres" ]; then
  stage "Verify this run's PostgreSQL writes"
  if ! verify_postgres_writes; then
    echo "web-e2e.sh: PostgreSQL variant did not verify this run's writes; this catches a backend or DSN changed back to SQLite" >&2
    if [ "$STATUS" -eq 0 ]; then
      STATUS=1
    fi
  fi
fi
exit "$STATUS"

#!/usr/bin/env bash
# Task test services: one stack per workspace (Git worktree root).
# Start on first use, reuse for all task tests, then stop after verification; do not wrap test commands,
# compare schemas, or retry readiness. Compose healthcheck and up --wait handle readiness.
set -eu

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
COMPOSE_FILE="$SCRIPT_DIR/testenv.compose.yaml"
# Fixed test-only password passed to compose through the environment; not application configuration or a secret.
MORNING_TEST_PG_PASSWORD="morning-test-only"
export MORNING_TEST_PG_PASSWORD

usage() {
  cat <<'EOF'
Usage: bash scripts/testenv.sh <command>

  up             start this worktree's test middleware and wait until healthy
                 (idempotent: an already running project is not recreated)
  env [--container] print one export line with MORNING_TEST_POSTGRES_DSN
                 (use it as: eval "$(bash scripts/testenv.sh env)")
                 --container uses pg:5432 on this project's network
  network        print this worktree's compose network name
  down [project] stop and delete this worktree's (or the named) project and its
                 volumes, for cleanup after the worktree is gone
  list           list every task's test middleware to spot leftovers
EOF
}

# Hash the physical path to distinguish names, case, and special characters; symlinks still refer to the same stack.
project_name() {
  root="$(git rev-parse --show-toplevel 2>/dev/null)" || {
    echo "testenv: not inside a git worktree; cannot derive a project name" >&2
    return 1
  }
  root="$(cd "$root" && pwd -P)" || return 1
  name="$(printf '%s' "$root" | git hash-object --stdin)" || return 1
  printf 'morning-%s\n' "$name"
}

validate_project() {
  case "$1" in
    "" | [!a-z0-9]* | *[!a-z0-9_-]*)
      printf 'testenv: invalid project name: %s\n' "$1" >&2
      return 2
      ;;
  esac
}

cmd_up() {
  project="$(project_name)"
  # up --wait returns after healthcheck passes; compose does not recreate containers when configuration is unchanged.
  docker compose -p "$project" -f "$COMPOSE_FILE" up -d --wait
  printf 'testenv: project %s is ready; load its DSN with: eval "$(bash scripts/testenv.sh env)"\n' "$project" >&2
}

cmd_env() {
  project="$(project_name)"
  mapping="$(docker compose -p "$project" -f "$COMPOSE_FILE" port pg 5432 2>/dev/null || true)"
  port=""
  case "$mapping" in
    *:*) port="${mapping##*:}" ;;
  esac
  if [ -z "$port" ]; then
    printf 'testenv: project %s has no running pg; run: bash scripts/testenv.sh up\n' "$project" >&2
    return 1
  fi
  host=127.0.0.1
  if [ "${1:-}" = --container ]; then host=pg; port=5432; fi
  printf "export MORNING_TEST_POSTGRES_DSN='postgres://postgres:%s@%s:%s/morning_test?sslmode=disable'\n" \
    "$MORNING_TEST_PG_PASSWORD" "$host" "$port"
}

cmd_down() {
  if [ "$#" -gt 0 ]; then
    project="$1"
  else
    project="$(project_name)"
  fi
  validate_project "$project"
  # Fall back to a project name to remove its containers and volumes even after the worktree is deleted.
  docker compose -p "$project" -f "$COMPOSE_FILE" down -v --remove-orphans
}

cmd_list() {
  docker compose ls --all --filter name=morning-
}

if [ "$#" -eq 0 ]; then
  usage >&2
  exit 2
fi

command="$1"
shift

case "$command" in
  up)
    [ "$#" -eq 0 ] || { usage >&2; exit 2; }
    cmd_up
    ;;
  env)
    if [ "$#" -gt 1 ] || { [ "$#" -eq 1 ] && [ "$1" != --container ]; }; then usage >&2; exit 2; fi
    cmd_env "$@"
    ;;
  network)
    [ "$#" -eq 0 ] || { usage >&2; exit 2; }
    project="$(project_name)"
    printf '%s_default\n' "$project"
    ;;
  down)
    [ "$#" -le 1 ] || { usage >&2; exit 2; }
    cmd_down "$@"
    ;;
  list)
    [ "$#" -eq 0 ] || { usage >&2; exit 2; }
    cmd_list
    ;;
  -h | --help | help)
    usage
    ;;
  *)
    printf 'testenv: unknown command: %s\n' "$command" >&2
    usage >&2
    exit 2
    ;;
esac

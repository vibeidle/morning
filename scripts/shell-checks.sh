#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'USAGE'
Usage:
  E2E_BUILD_STATE=<state-file> bash scripts/shell-checks.sh [name.spec.ts...]
  bash scripts/shell-checks.sh --binary <linux-binary> [--platform <linux/amd64|linux/arm64>] [name.spec.ts...]
USAGE
}

BINARY_ARG=""
PLATFORM_ARG=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --binary)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then usage; exit 2; fi
      BINARY_ARG="$2"
      shift 2
      ;;
    --platform)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then usage; exit 2; fi
      PLATFORM_ARG="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      break
      ;;
    -*)
      echo "shell-checks.sh: unknown option: $1" >&2
      usage
      exit 2
      ;;
    *)
      break
      ;;
  esac
done

if [ -n "$PLATFORM_ARG" ]; then
  case "$PLATFORM_ARG" in
    linux/amd64|linux/arm64) ;;
    *)
      echo "shell-checks.sh: unsupported platform: $PLATFORM_ARG (expected linux/amd64 or linux/arm64)" >&2
      exit 2
      ;;
  esac
fi

HOST_BINARY=""
if [ -n "$BINARY_ARG" ]; then
  if [ ! -f "$BINARY_ARG" ] || [ ! -x "$BINARY_ARG" ]; then
    echo "shell-checks.sh: --binary must point to an executable Linux binary: $BINARY_ARG" >&2
    exit 2
  fi
  HOST_BINARY="$(cd "$(dirname "$BINARY_ARG")" && pwd)/$(basename "$BINARY_ARG")"
fi

ARTIFACT_DIR=""
OWNED_ARTIFACT_DIR=0
if [ -n "${SHELL_CHECKS_ARTIFACT_DIR:-}" ]; then
  mkdir -p "$SHELL_CHECKS_ARTIFACT_DIR"
  ARTIFACT_DIR="$(cd "$SHELL_CHECKS_ARTIFACT_DIR" && pwd)"
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

detect_platform() {
  local bin="$1" info arch=""
  if command -v file >/dev/null 2>&1; then
    info="$(file -b "$bin" 2>/dev/null || true)"
    case "$info" in
      *aarch64*|*arm64*) arch="arm64" ;;
      *x86-64*|*x86_64*|*amd64*) arch="amd64" ;;
    esac
  fi
  if [ -z "$arch" ]; then
    arch="$(docker version --format '{{.Server.Arch}}' 2>/dev/null || true)"
  fi
  if [ -z "$arch" ]; then
    arch="$(go env GOHOSTARCH 2>/dev/null || true)"
  fi
  if [ -z "$arch" ]; then
    case "$(uname -m)" in
      arm64|aarch64) arch="arm64" ;;
      x86_64|amd64) arch="amd64" ;;
    esac
  fi
  case "$arch" in
    amd64|arm64) printf 'linux/%s\n' "$arch" ;;
    *)
      echo "shell-checks.sh: cannot determine linux platform for $bin; pass --platform linux/amd64|linux/arm64" >&2
      return 2
      ;;
  esac
}

IMAGE=""
PLATFORM=""
if [ -n "$HOST_BINARY" ]; then
  if [ -n "$PLATFORM_ARG" ]; then
    PLATFORM="$PLATFORM_ARG"
  else
    PLATFORM="$(detect_platform "$HOST_BINARY")"
  fi
else
  if [ -z "${E2E_BUILD_STATE:-}" ] || [ ! -f "$E2E_BUILD_STATE" ]; then
    echo 'shell-checks.sh: E2E_BUILD_STATE must identify the candidate runtime image (or pass --binary <linux-binary>)' >&2
    exit 2
  fi
  { IFS= read -r IMAGE; IFS= read -r PLATFORM; } < "$E2E_BUILD_STATE"
  if [ -n "$PLATFORM_ARG" ]; then
    PLATFORM="$PLATFORM_ARG"
  fi
fi

PLAYWRIGHT="mcr.microsoft.com/playwright:v$(node -p 'require("./web/package-lock.json").packages["node_modules/@playwright/test"].version')-noble"
WORK="$(mktemp -d /tmp/morning-shell-checks.XXXXXX)"
DEPS="${WORK##*/}"
NPM_CACHE="$(npm config get cache)"
RUNTIME=""
RUN_STARTED=0
if [ -z "$ARTIFACT_DIR" ]; then
  ARTIFACT_DIR="$(mktemp -d /tmp/morning-shell-checks-artifacts.XXXXXX)"
  OWNED_ARTIFACT_DIR=1
fi
cleanup() {
  local status=$?
  if [ -n "$RUNTIME" ]; then docker rm "$RUNTIME" >/dev/null 2>&1 || true; fi
  docker volume rm "$DEPS" >/dev/null 2>&1 || true
  rm -rf "$WORK"
  if [ "$OWNED_ARTIFACT_DIR" -eq 1 ] && [ -n "$ARTIFACT_DIR" ]; then
    if [ "$status" -eq 0 ] || [ "$RUN_STARTED" -eq 0 ]; then
      rm -rf "$ARTIFACT_DIR"
    fi
  fi
}
trap cleanup EXIT

if [ -n "$HOST_BINARY" ]; then
  cp "$HOST_BINARY" "$WORK/morning"
else
  RUNTIME="$(docker create --platform "$PLATFORM" "$IMAGE")"
  docker cp "$RUNTIME:/usr/local/bin/morning" "$WORK/morning"
  docker rm "$RUNTIME" >/dev/null
  RUNTIME=""
fi

docker volume create "$DEPS" >/dev/null
docker run --rm --init --platform "$PLATFORM" --network none -w /work/web \
  -v "$ROOT/web:/work/web:ro" -v "$NPM_CACHE:/root/.npm:ro" -v "$DEPS:/work/web/node_modules" \
  "$PLAYWRIGHT" npm ci --offline --no-audit --no-fund

DOCKER_ENV_ARGS=(
  -e TZ=Asia/Shanghai
  -e SHELL_CHECKS_ARTIFACT_DIR=/artifacts
  -e "SHELL_CHECKS_HOST_ARTIFACT_DIR=$ARTIFACT_DIR"
)
if [ -n "${SHELL_CHECKS_JOBS:-}" ]; then
  DOCKER_ENV_ARGS+=(-e "SHELL_CHECKS_JOBS=$SHELL_CHECKS_JOBS")
fi

RUN_STARTED=1
RUN_STATUS=0
docker run --rm --init --platform "$PLATFORM" --network none --shm-size=1g -w /work \
  -v "$ROOT:/work:ro" -v "$DEPS:/work/web/node_modules:ro" -v "$WORK/morning:/morning:ro" \
  -v "$ARTIFACT_DIR:/artifacts:rw" \
  "${DOCKER_ENV_ARGS[@]}" \
  "$PLAYWRIGHT" bash web/shell-checks/run.sh /morning "$@" || RUN_STATUS=$?

if [ "$RUN_STATUS" -ne 0 ]; then
  printf 'shell-checks.sh: failure artifacts preserved at %s\n' "$ARTIFACT_DIR" >&2
fi
exit "$RUN_STATUS"

#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo 'Usage: bash scripts/release-check.sh <full-40-char-sha> <owner/repo> [--wait [timeout_seconds]]' >&2
}

if [ "$#" -lt 2 ] || [ "$#" -gt 4 ] || [[ ! "$1" =~ ^[0-9a-f]{40}$ ]] || [ -z "$2" ]; then
  usage
  exit 2
fi

SHA="$1"
REPO="$2"
WAIT_MODE=0
TIMEOUT=600

if [ "$#" -ge 3 ]; then
  if [ "$3" != "--wait" ]; then
    usage
    exit 2
  fi
  WAIT_MODE=1
  if [ "$#" -eq 4 ]; then
    if [[ ! "$4" =~ ^[0-9]+$ ]]; then
      usage
      exit 2
    fi
    TIMEOUT=$((10#$4))
    if [ "$TIMEOUT" -le 0 ]; then
      usage
      exit 2
    fi
  fi
fi

RAW_POLL_SECONDS="${RELEASE_CHECK_POLL_SECONDS:-15}"
if [[ ! "$RAW_POLL_SECONDS" =~ ^[0-9]+$ ]]; then
  printf 'Invalid RELEASE_CHECK_POLL_SECONDS: %s\n' "$RAW_POLL_SECONDS" >&2
  exit 2
fi
POLL_SECONDS=$((10#$RAW_POLL_SECONDS))
if [ "$POLL_SECONDS" -le 0 ]; then
  printf 'Invalid RELEASE_CHECK_POLL_SECONDS: %s\n' "$RAW_POLL_SECONDS" >&2
  exit 2
fi

check_runs() {
  local runs="$1"
  if ! jq -e 'type == "array"' <<< "$runs" > /dev/null 2>&1; then
    echo "Malformed build.yml workflow runs response for $SHA in $REPO" >&2
    return 1
  fi
  if jq -e --arg sha "$SHA" 'any(.[] | .workflow_runs[]?;
    .head_sha == $sha
    and ((.event == "push" and .head_branch == "main") or (.event == "workflow_dispatch" and .head_branch == "main"))
    and .status == "completed" and .conclusion == "success")' \
    <<< "$runs" > /dev/null; then
    return 0
  fi
  if jq -e --arg sha "$SHA" 'any(.[] | .workflow_runs[]?;
    .head_sha == $sha
    and ((.event == "push" and .head_branch == "main") or (.event == "workflow_dispatch" and .head_branch == "main"))
    and (.status == "queued" or .status == "in_progress"))' \
    <<< "$runs" > /dev/null; then
    return 10
  fi
  return 1
}

deadline=0
if [ "$WAIT_MODE" -eq 1 ]; then
  deadline=$((SECONDS + TIMEOUT))
fi

attempt=0
while true; do
  if [ "$WAIT_MODE" -eq 1 ] && [ "$attempt" -gt 0 ] && [ "$SECONDS" -ge "$deadline" ]; then
    echo "Timed out waiting for build.yml run on main for $SHA in $REPO" >&2
    exit 1
  fi
  attempt=$((attempt + 1))
  runs="$(gh api --method GET --paginate --slurp \
    "repos/$REPO/actions/workflows/build.yml/runs" \
    -f "head_sha=$SHA" -f per_page=100)"
  if [ "$WAIT_MODE" -eq 1 ] && [ "$SECONDS" -ge "$deadline" ]; then
    echo "Timed out waiting for build.yml run on main for $SHA in $REPO" >&2
    exit 1
  fi
  status=0
  check_runs "$runs" || status=$?
  if [ "$WAIT_MODE" -eq 1 ] && [ "$SECONDS" -ge "$deadline" ]; then
    echo "Timed out waiting for build.yml run on main for $SHA in $REPO" >&2
    exit 1
  fi
  if [ "$status" -eq 0 ]; then
    echo "Verified build.yml success for $SHA in $REPO"
    exit 0
  fi
  if [ "$status" -ne 10 ] || [ "$WAIT_MODE" -ne 1 ]; then
    echo "No completed successful build.yml run on main for $SHA in $REPO" >&2
    exit 1
  fi
  remaining=$((deadline - SECONDS))
  if [ "$remaining" -le 0 ]; then
    echo "Timed out waiting for build.yml run on main for $SHA in $REPO" >&2
    exit 1
  fi
  sleep_sec="$POLL_SECONDS"
  if [ "$remaining" -lt "$sleep_sec" ]; then
    sleep_sec="$remaining"
  fi
  sleep "$sleep_sec"
done

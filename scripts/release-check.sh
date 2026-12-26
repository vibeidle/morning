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
WAIT=0
TIMEOUT=600

if [ "$#" -ge 3 ]; then
  if [ "$3" != "--wait" ]; then
    usage
    exit 2
  fi
  WAIT=1
  if [ "$#" -eq 4 ]; then
    if [[ ! "$4" =~ ^[0-9]+$ ]]; then
      usage
      exit 2
    fi
    TIMEOUT="$4"
  fi
fi

POLL_SECONDS="${RELEASE_CHECK_POLL_SECONDS:-15}"
if [[ ! "$POLL_SECONDS" =~ ^[1-9][0-9]*$ ]]; then
  printf 'Invalid RELEASE_CHECK_POLL_SECONDS: %s\n' "$POLL_SECONDS" >&2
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

start_ts="$(date +%s)"
deadline=$((start_ts + TIMEOUT))
waited=0

while true; do
  runs="$(gh api --method GET --paginate --slurp \
    "repos/$REPO/actions/workflows/build.yml/runs" \
    -f "head_sha=$SHA" -f per_page=100)"
  status=0
  check_runs "$runs" || status=$?
  if [ "$status" -eq 0 ]; then
    echo "Verified build.yml success for $SHA in $REPO"
    exit 0
  fi
  if [ "$status" -ne 10 ] || [ "$WAIT" -ne 1 ]; then
    echo "No completed successful build.yml run on main for $SHA in $REPO" >&2
    exit 1
  fi
  now="$(date +%s)"
  if [ "$now" -ge "$deadline" ] || [ "$waited" -ge "$TIMEOUT" ]; then
    echo "Timed out waiting for build.yml run on main for $SHA in $REPO" >&2
    exit 1
  fi
  sleep_sec="$POLL_SECONDS"
  remaining=$((TIMEOUT - waited))
  if [ "$remaining" -lt "$sleep_sec" ]; then
    sleep_sec="$remaining"
  fi
  sleep "$sleep_sec"
  waited=$((waited + sleep_sec))
done

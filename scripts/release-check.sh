#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 2 ] || [[ ! "$1" =~ ^[0-9a-f]{40}$ ]]; then
  echo 'Usage: bash scripts/release-check.sh <full-commit-sha> <owner/repo>' >&2
  exit 2
fi
SHA="$1"
REPO="$2"

runs="$(gh api --method GET --paginate --slurp \
  "repos/$REPO/actions/workflows/build.yml/runs" \
  -f "head_sha=$SHA" -f per_page=100)"
# Check the response too: neither branch state, PR merge previews, nor another commit proves this SHA.
if ! jq -e --arg sha "$SHA" 'any(.[] | .workflow_runs[];
  .head_sha == $sha and .event != "pull_request" and .status == "completed" and .conclusion == "success")' \
  <<< "$runs" > /dev/null; then
  echo "No completed successful build.yml run for $SHA in $REPO" >&2
  exit 1
fi
echo "Verified build.yml success for $SHA in $REPO"

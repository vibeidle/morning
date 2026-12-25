#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# Automatic fixes may expose more fixes; run multiple passes, then check for convergence.
for round in 1 2 3; do
  echo "Formatting and fixing Go sources (round $round/3)"
  rg --files --hidden -0 -g '*.go' -g '!.git/**' | xargs -0 gofmt -s -w
  rg --files --hidden -0 -g '*.go' -g '!.git/**' | xargs -0 goimports -w -local github.com/vibeidle/morning
  go fix ./...
done

# Include tracked and unignored new files, excluding local reference material and download caches.
rg --files --hidden -0 -g '*.go' -g '!.git/**' | xargs -0 gofmt -s -w
rg --files --hidden -0 -g '*.go' -g '!.git/**' | xargs -0 goimports -w -local github.com/vibeidle/morning
go fix -diff ./...
bash scripts/swagger-gen.sh

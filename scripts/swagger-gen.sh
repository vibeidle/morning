#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

MODE="${1:-}"
if [[ $# -gt 1 || ( -n "$MODE" && "$MODE" != "--check" ) ]]; then
  echo "Usage: bash scripts/swagger-gen.sh [--check]" >&2
  exit 2
fi

SWAG="github.com/swaggo/swag/v2/cmd/swag@v2.0.0-rc6"
HTTP_DIR="internal/morning/http"
DOCS_DIR="internal/morning/docs"
OUTPUT_DIR="$(mktemp -d "${TMPDIR:-/tmp}/morning-openapi.XXXXXX")"
trap 'rm -rf "$OUTPUT_DIR"' EXIT

if [[ "$MODE" != "--check" ]]; then
  go run "$SWAG" fmt --dir "$HTTP_DIR,$DOCS_DIR"
  # swag fmt indents DTO comments; gofmt completes the GoDoc paragraphs.
  gofmt -w "$DOCS_DIR" "$HTTP_DIR"
fi
go run "$SWAG" init \
  --v3.1 --parseInternal \
  --generalInfo doc.go --dir "$DOCS_DIR,$HTTP_DIR,internal/base/model,internal/base/http,pkg/errors" \
  --output "$OUTPUT_DIR" --outputTypes json

# Swag RC does not yet generate nullable unions or per-media success schemas; convert the explicit HTTP markers.
cp docs/channel/openapi.json "$OUTPUT_DIR/channel.json"
go run ./scripts/swagger-nullable "$OUTPUT_DIR/swagger.json" "$OUTPUT_DIR/channel.json"

if [[ "$MODE" == "--check" ]]; then
  if ! cmp -s "$DOCS_DIR/openapi.json" "$OUTPUT_DIR/swagger.json"; then
    echo "OpenAPI is out of date. Run: bash scripts/swagger-gen.sh" >&2
    diff -u "$DOCS_DIR/openapi.json" "$OUTPUT_DIR/swagger.json" || true
    exit 1
  fi
  if ! cmp -s docs/channel/openapi.json "$OUTPUT_DIR/channel.json"; then
    echo "Channel OpenAPI is out of date. Run: bash scripts/swagger-gen.sh" >&2
    diff -u docs/channel/openapi.json "$OUTPUT_DIR/channel.json" || true
    exit 1
  fi
else
  cp "$OUTPUT_DIR/channel.json" docs/channel/openapi.json
  cp "$OUTPUT_DIR/swagger.json" "$DOCS_DIR/openapi.json"
fi

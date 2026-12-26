#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

case "${1:-}" in
  "") [ "$#" -eq 0 ] || exit 2 ;;
  --static-only|--go-lint) [ "$#" -eq 1 ] || exit 2 ;;
  *) echo "Usage: bash scripts/check.sh [--static-only|--go-lint]" >&2; exit 2 ;;
esac

lint_version=2.15.0
if [[ "$(golangci-lint version --short 2>/dev/null)" != "$lint_version" ]]; then
  echo "golangci-lint v$lint_version is required. Install golangci-lint v$lint_version (see .github/workflows/build.yml)." >&2
  exit 1
fi

nolint_names_ok=true
golangci-lint linters --json | go run ./scripts/test-runner nolint-names || nolint_names_ok=false
lint_targets=(darwin linux windows)
lint_status=0
for target_os in "${lint_targets[@]}"; do
  echo "Checking configured Go linters for $target_os"
  GOOS="$target_os" golangci-lint run --allow-serial-runners --show-stats="$nolint_names_ok" ./... |
    sed -e "/from list 'pkg-errors-stdlib'/s| (depguard)$|: Keep pkg/errors standard-library only. Inject logging at the output boundary. (depguard)|" \
        -e 's| according to config (importas)$|. Fix: use the required import name (C-DEP-03 / C-NAME-01). (importas)|' || lint_status=$?
done
[ "$nolint_names_ok" = true ] || exit 1
for target_os in "${lint_targets[@]}"; do
  echo "Checking product initialization for $target_os"
  product_packages=$(GOOS="$target_os" go list -find -f '.{{slice .ImportPath (len .Module.Path)}}' ./cmd/... ./internal/... ./pkg/... ./plugins/... ./scripts/upgrade/... |
    grep -Ev '/internal/(testutil|morningcli/integration)(/|$)')
  GOOS="$target_os" golangci-lint run --allow-serial-runners --no-config --enable-only gochecknoinits --tests=false --max-same-issues=0 --max-issues-per-linter=0 $product_packages |
    sed 's| (gochecknoinits)$|. Fix: call setup explicitly (C-DEP-06). (gochecknoinits)|' || lint_status=$?
done
[ "$lint_status" -eq 0 ] || exit "$lint_status"
(
  GOTOOLCHAIN="go$(go list -m -f '{{.GoVersion}}')"
  export GOTOOLCHAIN
  build_dir="$(mktemp -d)"
  trap 'rm -rf "$build_dir"' EXIT
  go -C tools/nativecheck build -mod=readonly -o "$build_dir/nativecheck" .
  native_status=0
  for target_os in "${lint_targets[@]}"; do
    echo "Checking native ownership for $target_os"
    GOOS="$target_os" "$build_dir/nativecheck" ./internal/desktop/... || native_status=$?
  done
  exit "$native_status"
)
contract_status=0
go run ./scripts/test-runner body-comments || contract_status=$?
if [ "${1:-}" = "--go-lint" ]; then exit "$contract_status"; fi
go run ./scripts/test-runner contracts || contract_status=$?

(
  cd web
  # Compare lockfile contents so branch switches do not depend on file timestamps.
  if [ ! -x node_modules/.bin/tsc ] || ! cmp -s package-lock.json node_modules/.check-package-lock.json; then
    npm ci --no-audit --no-fund
    cp package-lock.json node_modules/.check-package-lock.json
  fi
  npm run api:check
  npm run check:kit
  npm run typecheck
  npm run lint
)
[ "$contract_status" -eq 0 ] || exit "$contract_status"

# Check only; do not hide pending changes by rewriting source or generated output.
FORMAT_DIFF="$(rg --files --hidden -0 -g '*.go' -g '!.git/**' | xargs -0 gofmt -s -l)"
IMPORT_DIFF="$(rg --files --hidden -0 -g '*.go' -g '!.git/**' | xargs -0 goimports -l -local github.com/vibeidle/morning)"
if [[ -n "$FORMAT_DIFF" || -n "$IMPORT_DIFF" ]]; then
  printf 'Go formatting is out of date. Run: bash scripts/fmt.sh\n%s\n%s\n' "$FORMAT_DIFF" "$IMPORT_DIFF" >&2
  exit 1
fi
go fix -diff ./...
bash scripts/swagger-gen.sh --check
go build ./...
if [ "${1:-}" != "--static-only" ]; then
  bash scripts/test.sh unit
fi
go vet ./...
staticcheck ./...
git diff --check
git diff --cached --check

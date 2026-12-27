#!/usr/bin/env bash
# Offline contracts: GitHub and build/runtime tools use synthetic fixtures.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASH_BIN="${1:-/bin/bash}"
export RELEASE_TEST_SHASUM="$(command -v shasum)"
export RELEASE_TEST_SLEEP="$(command -v sleep)"
T="$(mktemp -d "${TMPDIR:-/tmp}/release-selftest.XXXXXX")"
mkdir -p "$ROOT/.local"
KEYDIR="$(mktemp -d "$ROOT/.local/release-keys.XXXXXX")"
trap 'rm -rf "$T" "$KEYDIR"' EXIT
go build -o "$T/release-signer" ./internal/update/release
"$T/release-signer" keygen "$KEYDIR"
export MORNING_UPDATE_PRIVATE_KEY="$(cat "$KEYDIR/update.key")"
TEST_PUBLIC_KEY="$(cat "$KEYDIR/update.pub")"
"$T/release-signer" keygen "$KEYDIR/other"
OTHER_PUBLIC_KEY="$(cat "$KEYDIR/other/update.pub")"
export RELEASE_TEST_SIGNER="$T/release-signer"
mkdir -p "$T/tools" "$T/repo/scripts" "$T/repo/web"
export RELEASE_TEST_LOG="$T/commands"
export RELEASE_TEST_RESPONSE="$T/response.json"
export RELEASE_TEST_POLL_DIR="$T/polls"
SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
LATER=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
FAILED=0
PASSED=0

cat > "$T/tools/sleep" <<'TOOL'
#!/bin/bash
if [ "${RELEASE_TEST_REAL_SLEEP:-0}" = 1 ]; then
  exec "$RELEASE_TEST_SLEEP" "$@"
fi
exit 0
TOOL
chmod +x "$T/tools/sleep"

cat > "$T/tools/gh" <<'TOOL'
#!/bin/bash
printf '%s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ -n "${RELEASE_TEST_POLL_SEQ:-}" ]; then
  idx_file="$RELEASE_TEST_POLL_DIR/idx"
  idx=0
  if [ -f "$idx_file" ]; then
    idx="$(cat "$idx_file")"
  fi
  idx=$((idx + 1))
  printf '%s\n' "$idx" > "$idx_file"
  if [ -f "$RELEASE_TEST_POLL_DIR/$idx.sleep" ]; then
    "$RELEASE_TEST_SLEEP" "$(cat "$RELEASE_TEST_POLL_DIR/$idx.sleep")"
  fi
  if [ -f "$RELEASE_TEST_POLL_DIR/$idx.json" ]; then
    cat "$RELEASE_TEST_POLL_DIR/$idx.json"
  else
    cat "$RELEASE_TEST_POLL_DIR/last.json"
  fi
  exit "${RELEASE_TEST_API_EXIT:-0}"
fi
cat "$RELEASE_TEST_RESPONSE"
exit "${RELEASE_TEST_API_EXIT:-0}"
TOOL
chmod +x "$T/tools/gh"

check_case() {
  local name="$1" want="$2" status=0
  shift 2
  : > "$RELEASE_TEST_LOG"
  PATH="$T/tools:$PATH" "$BASH_BIN" "$ROOT/scripts/release-check.sh" "$SHA" example/morning "$@" > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf 'FAIL %s: exit=%s, want=%s\n' "$name" "$status" "$want" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  if ! grep -Fxq "api --method GET --paginate --slurp repos/example/morning/actions/workflows/build.yml/runs -f head_sha=$SHA -f per_page=100" "$RELEASE_TEST_LOG"; then
    printf 'FAIL %s: query must target build.yml and the full SHA, including pagination\n' "$name" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [ "$want" -eq 0 ]; then
    if ! grep -Fq "Verified build.yml success for $SHA in example/morning" "$T/output"; then
      printf 'FAIL %s: missing success receipt\n' "$name" >&2
      FAILED=$((FAILED + 1))
      return 1
    fi
  elif grep -Fq 'Verified build.yml success' "$T/output"; then
    printf 'FAIL %s: rejected commit reported success\n' "$name" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  printf 'ok   %s\n' "$name"
  PASSED=$((PASSED + 1))
}

printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check exact green main push SHA' 0 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"workflow_dispatch","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check main workflow_dispatch success' 0 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"pull_request","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check pull_request success alone cannot pass' 1 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"feat/other","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check non-main push rejected' 1 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"feat/other","event":"workflow_dispatch","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check non-main workflow_dispatch rejected' 1 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"pull_request","status":"completed","conclusion":"success"},{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check pull_request success with main push success' 0 || true
for conclusion in failure cancelled timed_out skipped neutral action_required stale; do
  printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"%s"}]}]\n' "$SHA" "$conclusion" > "$RELEASE_TEST_RESPONSE"
  check_case "release-check $conclusion SHA" 1 || true
done
for run_status in queued in_progress; do
  printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"%s","conclusion":null}]}]\n' "$SHA" "$run_status" > "$RELEASE_TEST_RESPONSE"
  check_case "release-check $run_status SHA without --wait" 1 || true
done
printf '[{"workflow_runs":[]}]\n' > "$RELEASE_TEST_RESPONSE"
check_case 'release-check no run for SHA' 1 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$LATER" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check only a later commit is green' 1 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"failure"}]},{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check one exact success on an older page is sufficient' 0 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"in_progress","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'release-check incomplete run cannot pass even with success conclusion' 1 || true
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
export RELEASE_TEST_API_EXIT=17
check_case 'release-check GitHub API failure' 17 || true
unset RELEASE_TEST_API_EXIT
printf 'not JSON\n' > "$RELEASE_TEST_RESPONSE"
check_case 'release-check malformed API response' 1 || true

# --wait polling cases: queued -> in_progress -> success, queued -> failure, timeout, and non-main pending reject.
rm -rf "$RELEASE_TEST_POLL_DIR" && mkdir -p "$RELEASE_TEST_POLL_DIR"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"queued","conclusion":null}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/1.json"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"in_progress","conclusion":null}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/2.json"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/3.json"
cp "$RELEASE_TEST_POLL_DIR/3.json" "$RELEASE_TEST_POLL_DIR/last.json"
export RELEASE_TEST_POLL_SEQ=1 RELEASE_CHECK_POLL_SECONDS=5
if check_case 'release-check --wait queued to success' 0 --wait 30; then
  if [ "$(wc -l < "$RELEASE_TEST_LOG" | tr -d ' ')" -ne 3 ]; then
    printf 'FAIL release-check --wait queued to success: expected 3 polls\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi

rm -rf "$RELEASE_TEST_POLL_DIR" && mkdir -p "$RELEASE_TEST_POLL_DIR"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"queued","conclusion":null}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/1.json"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"failure"}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/2.json"
cp "$RELEASE_TEST_POLL_DIR/2.json" "$RELEASE_TEST_POLL_DIR/last.json"
if check_case 'release-check --wait queued to failure' 1 --wait 30; then
  if [ "$(wc -l < "$RELEASE_TEST_LOG" | tr -d ' ')" -ne 2 ]; then
    printf 'FAIL release-check --wait queued to failure: expected 2 polls\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi

rm -rf "$RELEASE_TEST_POLL_DIR" && mkdir -p "$RELEASE_TEST_POLL_DIR"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"queued","conclusion":null}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/last.json"
export RELEASE_TEST_REAL_SLEEP=1 RELEASE_CHECK_POLL_SECONDS=1
if check_case 'release-check --wait timeout' 1 --wait 2; then
  if ! grep -Fq 'Timed out waiting for build.yml run on main' "$T/output"; then
    printf 'FAIL release-check --wait timeout: expected timeout message\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
unset RELEASE_TEST_REAL_SLEEP
export RELEASE_CHECK_POLL_SECONDS=08

rm -rf "$RELEASE_TEST_POLL_DIR" && mkdir -p "$RELEASE_TEST_POLL_DIR"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"queued","conclusion":null}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/1.json"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/2.json"
cp "$RELEASE_TEST_POLL_DIR/2.json" "$RELEASE_TEST_POLL_DIR/last.json"
if check_case 'release-check --wait 08 decimal parsing' 0 --wait 08; then
  if [ "$(wc -l < "$RELEASE_TEST_LOG" | tr -d ' ')" -ne 2 ]; then
    printf 'FAIL release-check --wait 08 decimal parsing: expected 2 polls\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi

wait_fresh_second() {
  local s0
  s0="$(date +%s)"
  while [ "$(date +%s)" = "$s0" ]; do
    "$RELEASE_TEST_SLEEP" 0.05
  done
}

rm -rf "$RELEASE_TEST_POLL_DIR" && mkdir -p "$RELEASE_TEST_POLL_DIR"
printf '2\n' > "$RELEASE_TEST_POLL_DIR/1.sleep"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"queued","conclusion":null}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/1.json"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/2.json"
cp "$RELEASE_TEST_POLL_DIR/2.json" "$RELEASE_TEST_POLL_DIR/last.json"
export RELEASE_TEST_REAL_SLEEP=1 RELEASE_CHECK_POLL_SECONDS=15
wait_fresh_second
if check_case 'release-check --wait deadline reached before retry stops polling' 1 --wait 3; then
  if ! grep -Fq 'Timed out waiting for build.yml run on main' "$T/output"; then
    printf 'FAIL release-check --wait deadline reached before retry stops polling: expected timeout message\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if [ "$(wc -l < "$RELEASE_TEST_LOG" | tr -d ' ')" -ne 1 ]; then
    printf 'FAIL release-check --wait deadline reached before retry stops polling: expected 1 poll, got %s\n' "$(wc -l < "$RELEASE_TEST_LOG" | tr -d ' ')" >&2
    FAILED=$((FAILED + 1))
  fi
fi

rm -rf "$RELEASE_TEST_POLL_DIR" && mkdir -p "$RELEASE_TEST_POLL_DIR"
printf '1\n' > "$RELEASE_TEST_POLL_DIR/1.sleep"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"queued","conclusion":null}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/1.json"
printf '1\n' > "$RELEASE_TEST_POLL_DIR/2.sleep"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/2.json"
cp "$RELEASE_TEST_POLL_DIR/2.json" "$RELEASE_TEST_POLL_DIR/last.json"
export RELEASE_TEST_REAL_SLEEP=1 RELEASE_CHECK_POLL_SECONDS=1
wait_fresh_second
if check_case 'release-check --wait in-flight late success at deadline rejected' 1 --wait 3; then
  if ! grep -Fq 'Timed out waiting for build.yml run on main' "$T/output"; then
    printf 'FAIL release-check --wait in-flight late success at deadline rejected: expected timeout message\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if [ "$(wc -l < "$RELEASE_TEST_LOG" | tr -d ' ')" -ne 2 ]; then
    printf 'FAIL release-check --wait in-flight late success at deadline rejected: expected 2 polls, got %s\n' "$(wc -l < "$RELEASE_TEST_LOG" | tr -d ' ')" >&2
    FAILED=$((FAILED + 1))
  fi
fi
unset RELEASE_TEST_REAL_SLEEP
export RELEASE_CHECK_POLL_SECONDS=5

rm -rf "$RELEASE_TEST_POLL_DIR" && mkdir -p "$RELEASE_TEST_POLL_DIR"
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"feat/other","event":"push","status":"queued","conclusion":null}]}]\n' "$SHA" > "$RELEASE_TEST_POLL_DIR/last.json"
if check_case 'release-check --wait ignores non-main pending run' 1 --wait 30; then
  if [ "$(wc -l < "$RELEASE_TEST_LOG" | tr -d ' ')" -ne 1 ]; then
    printf 'FAIL release-check --wait ignores non-main pending run: expected immediate exit after 1 poll\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
unset RELEASE_TEST_POLL_SEQ RELEASE_CHECK_POLL_SECONDS

for bad_poll in 0 00 -1 abc; do
  : > "$RELEASE_TEST_LOG"
  status=0
  PATH="$T/tools:$PATH" RELEASE_CHECK_POLL_SECONDS="$bad_poll" "$BASH_BIN" "$ROOT/scripts/release-check.sh" "$SHA" example/morning --wait 5 > "$T/output" 2>&1 || status=$?
  if [ "$status" -eq 2 ] && [ ! -s "$RELEASE_TEST_LOG" ]; then
    printf 'ok   release-check invalid poll %s rejected before API call\n' "$bad_poll"
    PASSED=$((PASSED + 1))
  else
    printf 'FAIL release-check invalid poll %s: exit=%s, want=2 without API call\n' "$bad_poll" "$status" >&2
    FAILED=$((FAILED + 1))
  fi
done

for bad_wait in 0 00 -1 abc; do
  : > "$RELEASE_TEST_LOG"
  status=0
  PATH="$T/tools:$PATH" "$BASH_BIN" "$ROOT/scripts/release-check.sh" "$SHA" example/morning --wait "$bad_wait" > "$T/output" 2>&1 || status=$?
  if [ "$status" -eq 2 ] && [ ! -s "$RELEASE_TEST_LOG" ] && grep -Fq 'Usage: bash scripts/release-check.sh' "$T/output"; then
    printf 'ok   release-check invalid --wait %s rejected before API call\n' "$bad_wait"
    PASSED=$((PASSED + 1))
  else
    printf 'FAIL release-check invalid --wait %s: exit=%s, want=2 with usage and no API call\n' "$bad_wait" "$status" >&2
    FAILED=$((FAILED + 1))
  fi
done

: > "$RELEASE_TEST_LOG"
status=0
PATH="$T/tools:$PATH" "$BASH_BIN" "$ROOT/scripts/release-check.sh" abc123 example/morning > "$T/output" 2>&1 || status=$?
if [ "$status" -eq 2 ] && [ ! -s "$RELEASE_TEST_LOG" ]; then
  printf 'ok   release-check short SHA rejected before API call\n'
  PASSED=$((PASSED + 1))
else
  printf 'FAIL release-check short SHA: exit=%s, want=2 without API call\n' "$status" >&2
  FAILED=$((FAILED + 1))
fi

: > "$RELEASE_TEST_LOG"
status=0
PATH="$T/tools:$PATH" "$BASH_BIN" "$ROOT/scripts/release-check.sh" "$SHA" example/morning --bogus > "$T/output" 2>&1 || status=$?
if [ "$status" -eq 2 ] && [ ! -s "$RELEASE_TEST_LOG" ]; then
  printf 'ok   release-check invalid flag rejected before API call\n'
  PASSED=$((PASSED + 1))
else
  printf 'FAIL release-check invalid flag: exit=%s, want=2 without API call\n' "$status" >&2
  FAILED=$((FAILED + 1))
fi

cat > "$T/tools/gh" <<'TOOL'
#!/bin/bash
printf 'gh %s\n' "$*" >> "$RELEASE_TEST_LOG"
exit 1
TOOL
chmod +x "$T/tools/gh"

cp "$ROOT/scripts/release-publish.sh" "$T/repo/scripts/"
verify_tag_case() {
  local tag="$1" status=0
  : > "$RELEASE_TEST_LOG"
  PATH="$T/tools:$PATH" "$BASH_BIN" "$T/repo/scripts/release-publish.sh" verify "$tag" > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne 0 ] || [ -s "$RELEASE_TEST_LOG" ]; then
    printf 'FAIL verify tag %s: exit=%s, want=0 without external calls\n' "$tag" "$status" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return
  fi
  printf 'ok   verify tag %s\n' "$tag"
  PASSED=$((PASSED + 1))
}

# No build artifacts exist yet: verify must only validate the tag.
for tag in v0.0.1 v0.0.2 v0.0.0 v1.2.3 v10.20.30; do
  verify_tag_case "$tag"
done

(cd "$ROOT" && go run ./scripts/test-runner contracts -verify-script) > "$T/workflow-verify.sh"

export RELEASE_TEST_SHA="$SHA"
cat > "$T/tools/git" <<'TOOL'
#!/bin/bash
printf 'git %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "$*" != 'rev-parse HEAD' ]; then exit 2; fi
if [ "${RELEASE_TEST_GIT_EXIT:-0}" -ne 0 ]; then
  echo 'fatal: not a git repository' >&2
  exit "$RELEASE_TEST_GIT_EXIT"
fi
printf '%s\n' "$RELEASE_TEST_SHA"
TOOL
cat > "$T/tools/go" <<'TOOL'
#!/bin/bash
if [ "${RELEASE_TEST_FORBID_TOOL_PRIVKEY:-0}" = 1 ] && [ -n "${MORNING_UPDATE_PRIVATE_KEY+x}" ]; then
  echo 'go inherited MORNING_UPDATE_PRIVATE_KEY' >&2
  exit 7
fi
if [ "$1" = run ] && [ "$2" = ./internal/update/release ]; then
  shift 2
  printf 'release-signer %s\n' "$*" >> "$RELEASE_TEST_LOG"
  if [ "${RELEASE_TEST_HASH_FAIL:-0}" = 1 ] && [ "$1" = sign ]; then exit 8; fi
  exec "$RELEASE_TEST_SIGNER" "$@"
fi
if [ "$1" = run ] && [ "$2" = ./scripts/winres ]; then
  printf 'winres %s\n' "$*" >> "$RELEASE_TEST_LOG"
  while [ "$#" -gt 0 ]; do
    if [ "$1" = -out ]; then
      shift
      mkdir -p "$(dirname "$1")"
      printf 'synthetic syso\n' > "$1"
    fi
    shift
  done
  exit 0
fi
case "$*" in
  'env GOOS') echo linux; exit ;;
  'env GOARCH') echo amd64; exit ;;
  'tool dist list') printf 'linux/amd64\nlinux/arm64\ndarwin/amd64\ndarwin/arm64\nwindows/amd64\n'; exit ;;
  'env GOHOSTARCH') echo amd64; exit ;;
esac
printf 'go %s/%s CGO=%s %s\n' "${GOOS:-host}" "${GOARCH:-host}" "${CGO_ENABLED:-default}" "$*" >> "$RELEASE_TEST_LOG"
if [ "${RELEASE_TEST_GO_FAIL:-0}" = 1 ]; then exit 9; fi
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then
    shift
    mkdir -p "$(dirname "$1")"
    printf 'synthetic binary %s/%s\n' "${GOOS:-host}" "${GOARCH:-host}" > "$1"
    chmod +x "$1"
  fi
  shift
done
TOOL
chmod +x "$T/tools/git" "$T/tools/go"

workflow_verify_case() {
  local name="$1" tag="$2" want="$3" pub_override="$4" want_pub="$5" status=0
  : > "$RELEASE_TEST_LOG"
  : > "$T/workflow-output"
  printf 'sha=%s\npublic_key=%s\n' "$SHA" "$want_pub" > "$T/want-workflow-output"
  (
    cd "$T/repo" || exit 1
    PATH="$T/tools:$PATH" GITHUB_REF_NAME="$tag" \
      MORNING_UPDATE_PUBLIC_KEY="$pub_override" \
      GITHUB_OUTPUT="$T/workflow-output" "$BASH_BIN" -e "$T/workflow-verify.sh"
  ) > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf 'FAIL workflow verify %s: exit=%s, want=%s\n' "$name" "$status" "$want" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return
  fi
  if [ "$want" -eq 0 ]; then
    if ! diff -u "$T/want-workflow-output" "$T/workflow-output" ||
      ! grep -Fxq 'git rev-parse HEAD' "$RELEASE_TEST_LOG" ||
      grep -Fq 'gh ' "$RELEASE_TEST_LOG"; then
      printf 'FAIL workflow verify %s: expected pinned SHA and public_key output from git without gh calls\n' "$name" >&2
      FAILED=$((FAILED + 1))
      return
    fi
    if [ -n "$pub_override" ] && grep -Fq 'release-signer public-key' "$RELEASE_TEST_LOG"; then
      printf 'FAIL workflow verify %s: explicit MORNING_UPDATE_PUBLIC_KEY should not invoke release-signer\n' "$name" >&2
      FAILED=$((FAILED + 1))
      return
    fi
    if [ -z "$pub_override" ] && ! grep -Fxq 'release-signer public-key' "$RELEASE_TEST_LOG"; then
      printf 'FAIL workflow verify %s: unset MORNING_UPDATE_PUBLIC_KEY must derive public_key via release-signer\n' "$name" >&2
      FAILED=$((FAILED + 1))
      return
    fi
  elif [ "$want" -eq 2 ]; then
    if [ -s "$RELEASE_TEST_LOG" ] || [ -s "$T/workflow-output" ] ||
      ! grep -Fq 'Invalid release tag:' "$T/output"; then
      printf 'FAIL workflow verify %s: must reject before git call or output\n' "$name" >&2
      FAILED=$((FAILED + 1)); return
    fi
  elif [ -s "$T/workflow-output" ] || ! grep -Fxq 'git rev-parse HEAD' "$RELEASE_TEST_LOG"; then
    printf 'FAIL workflow verify %s: git failure must fail without writing SHA output\n' "$name" >&2
    FAILED=$((FAILED + 1)); return
  fi
  printf 'ok   workflow verify %s\n' "$name"
  PASSED=$((PASSED + 1))
}

workflow_verify_case 'valid tag with explicit public key' v0.0.1 0 "$TEST_PUBLIC_KEY" "$TEST_PUBLIC_KEY"
workflow_verify_case 'valid tag deriving public key' v0.0.1 0 '' "$TEST_PUBLIC_KEY"
workflow_verify_case 'invalid tag' v0.0.1-rc.1 2 '' ''
RELEASE_TEST_GIT_EXIT=128 workflow_verify_case 'git rev-parse failure' v0.0.1 128 '' ''
rm "$T/tools/git"

cp "$ROOT/scripts/build.sh" "$ROOT/scripts/install.ps1" "$T/repo/scripts/"
cat > "$T/tools/npm" <<'TOOL'
#!/bin/bash
printf 'npm %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ -n "${MORNING_UPDATE_PRIVATE_KEY+x}" ]; then
  echo "npm $* inherited MORNING_UPDATE_PRIVATE_KEY" >&2
  exit 7
fi
if [ "${RELEASE_TEST_NPM_FAIL:-0}" = 1 ]; then exit 7; fi
if [ "$*" = 'run build' ] && [ "${RELEASE_TEST_NO_WEB:-0}" != 1 ]; then
  mkdir -p ../internal/morning/webui/dist
  printf '<html>synthetic console</html>\n' > ../internal/morning/webui/dist/index.html
fi
TOOL
cat > "$T/tools/npx" <<'TOOL'
#!/bin/bash
printf 'npx %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ -n "${MORNING_UPDATE_PRIVATE_KEY+x}" ]; then
  echo "npx $* inherited MORNING_UPDATE_PRIVATE_KEY" >&2
  exit 7
fi
if [ "${RELEASE_TEST_NPM_FAIL:-0}" = 1 ]; then exit 7; fi
if [ "$*" = 'vite build' ] && [ "${RELEASE_TEST_NO_WEB:-0}" != 1 ]; then
  mkdir -p ../internal/morning/webui/dist
  printf '<html>synthetic console</html>\n' > ../internal/morning/webui/dist/index.html
fi
TOOL
cat > "$T/tools/docker" <<'TOOL'
#!/bin/bash
if [ "${RELEASE_TEST_NO_DOCKER:-0}" = 1 ]; then exit 1; fi
echo arm64
TOOL
cat > "$T/tools/shasum" <<'TOOL'
#!/bin/bash
if [ "${RELEASE_TEST_HASH_FAIL:-0}" = 1 ]; then echo 'partial digest'; exit 8; fi
exec "$RELEASE_TEST_SHASUM" "$@"
TOOL
cat > "$T/tools/uname" <<'TOOL'
#!/bin/bash
printf '%s\n' "${RELEASE_TEST_UNAME:-Darwin}"
TOOL
cat > "$T/tools/plutil" <<'TOOL'
#!/bin/bash
printf 'plutil %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "$1" = -create ]; then printf '<plist/>\n' > "$3"; fi
TOOL
cat > "$T/tools/codesign" <<'TOOL'
#!/bin/bash
printf 'codesign %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "${RELEASE_TEST_FORBID_TOOL_PRIVKEY:-0}" = 1 ] && [ -n "${MORNING_UPDATE_PRIVATE_KEY+x}" ]; then
  echo 'codesign inherited MORNING_UPDATE_PRIVATE_KEY' >&2
  exit 7
fi
exit 0
TOOL
cat > "$T/tools/ditto" <<'TOOL'
#!/bin/bash
printf 'ditto %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "$1" = -c ]; then
  for last_arg in "$@"; do :; done
  printf 'synthetic notary zip\n' > "$last_arg"
else
  cp -R "$2" "$3"
fi
TOOL
cat > "$T/tools/hdiutil" <<'TOOL'
#!/bin/bash
printf 'hdiutil %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ -n "${RELEASE_TEST_HDIUTIL_FAIL_COUNT:-}" ]; then
  cnt_file="$RELEASE_TEST_HDIUTIL_STATE"
  cnt=0
  if [ -f "$cnt_file" ]; then cnt="$(cat "$cnt_file")"; fi
  cnt=$((cnt + 1))
  printf '%s\n' "$cnt" > "$cnt_file"
  if [ "$cnt" -le "$RELEASE_TEST_HDIUTIL_FAIL_COUNT" ]; then
    echo 'hdiutil: create failed - Resource busy' >&2
    exit 1
  fi
fi
for last_arg in "$@"; do :; done
printf 'synthetic dmg image\n' > "$last_arg"
TOOL
cat > "$T/tools/xcrun" <<'TOOL'
#!/bin/bash
printf 'xcrun %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "$1" = notarytool ]; then
  if [ "${RELEASE_TEST_NOTARY_FAIL:-0}" = 1 ]; then
    printf '{"id":"sub-bad","status":"Invalid","message":"Invalid binary"}\n'
    exit 0
  fi
  printf '{"id":"sub-ok","status":"Accepted","message":"Processing complete"}\n'
  exit 0
fi
if [ "$1" = stapler ]; then
  if [ "$2" = validate ] && [ -n "${RELEASE_TEST_STAPLE_VALIDATE_FAIL:-}" ]; then
    case "$3" in
      *"$RELEASE_TEST_STAPLE_VALIDATE_FAIL"*) exit 65 ;;
    esac
  fi
  exit 0
fi
exit 2
TOOL
chmod +x "$T/tools/"*

reset_build_repo() {
  rm -rf "$T/repo/dist" "$T/repo/internal" "$T/repo/bin" "$T/repo/cmd"
  mkdir -p "$T/repo/internal/desktop/assets"
  printf 'synthetic icns\n' > "$T/repo/internal/desktop/assets/AppIcon.icns"
  printf 'synthetic ico\n' > "$T/repo/internal/desktop/assets/AppIcon.ico"
}

build_case() {
  local name="$1" want="$2" status=0
  shift 2
  reset_build_repo
  if [ "$want" -ne 0 ] && [ "$want" -ne 2 ] && [ "${1:-}" = release ]; then
    mkdir -p "$T/repo/dist"
    printf 'stale manifest\n' > "$T/repo/dist/SHA256SUMS"
  fi
  : > "$RELEASE_TEST_LOG"
  PATH="$T/tools:$PATH" MORNING_VERSION=v0.0.1 "$BASH_BIN" "$T/repo/scripts/build.sh" "$@" > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf 'FAIL %s: exit=%s, want=%s\n' "$name" "$status" "$want" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [ "$want" -ne 0 ] && [ -e "$T/repo/dist/SHA256SUMS" ]; then
    printf 'FAIL %s: failed build left a checksum manifest\n' "$name" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  printf 'ok   %s\n' "$name"
  PASSED=$((PASSED + 1))
}

# Composable target subcommand (Linux host, zero private key).
saved_key="$MORNING_UPDATE_PRIVATE_KEY"
unset MORNING_UPDATE_PRIVATE_KEY
export RELEASE_TEST_UNAME=Linux
if build_case 'target linux/amd64 on Linux without private key' 0 target linux/amd64; then
  if [ ! -x "$T/repo/dist/linux_amd64/morning" ] ||
    ! grep -Fxq 'npm ci --no-audit --no-fund' "$RELEASE_TEST_LOG" ||
    ! grep -Fxq 'npx vite build' "$RELEASE_TEST_LOG" ||
    grep -Fxq 'npm run build' "$RELEASE_TEST_LOG"; then
    printf 'FAIL target linux/amd64: expected vite-only web build and linux_amd64 binary\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
export MORNING_BUILD_SKIP_TYPECHECK=0
if build_case 'target linux/amd64 with MORNING_BUILD_SKIP_TYPECHECK=0 runs npm run build' 0 target linux/amd64; then
  if ! grep -Fxq 'npm run build' "$RELEASE_TEST_LOG"; then
    printf 'FAIL target linux/amd64 skip_typecheck=0: expected npm run build\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
unset MORNING_BUILD_SKIP_TYPECHECK
export MORNING_REQUIRE_PUBLIC_KEY=1
build_case 'target darwin/arm64 rejects missing public key when required' 1 target darwin/arm64 || true
if [ -s "$RELEASE_TEST_LOG" ]; then
  printf 'FAIL target darwin/arm64 missing public key: should fail before running build tools\n' >&2
  FAILED=$((FAILED + 1))
fi
build_case 'target windows/amd64 rejects missing public key when required' 1 target windows/amd64 || true
export MORNING_UPDATE_PUBLIC_KEY="$TEST_PUBLIC_KEY"
if build_case 'target darwin/arm64 injects public key on Linux without private key' 0 target darwin/arm64; then
  if [ ! -x "$T/repo/dist/darwin_arm64/morning" ] ||
    ! grep -Fq "internal/update.PublicKey=$TEST_PUBLIC_KEY" "$RELEASE_TEST_LOG" ||
    ! grep -Fq "mygo.packageUpdateKey=$TEST_PUBLIC_KEY" "$RELEASE_TEST_LOG" ||
    ! grep -E "^go darwin/arm64 CGO=0 build -trimpath -ldflags .*packageUpdateFeed=https://github\.com/vibeidle/morning/releases/latest/download/update-darwin-arm64\.json -tags mygo_updates -o dist/darwin_arm64/morning \./cmd/morning$" "$RELEASE_TEST_LOG" >/dev/null; then
    printf 'FAIL target darwin/arm64: missing binary or embedded public key\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
if build_case 'target windows/amd64 copies release assets on Linux without private key' 0 target windows/amd64; then
  if [ ! -x "$T/repo/dist/windows_amd64/morning.exe" ] ||
    ! cmp "$T/repo/dist/windows_amd64/morning.exe" "$T/repo/dist/morning_windows_amd64.exe" ||
    ! cmp "$T/repo/scripts/install.ps1" "$T/repo/dist/install.ps1" ||
    ! grep -Fq "internal/update.PublicKey=$TEST_PUBLIC_KEY" "$RELEASE_TEST_LOG" ||
    ! grep -E "^go windows/amd64 CGO=0 build -trimpath -ldflags .*-tags comlauncher -o dist/windows_amd64/morning\.exe \./cmd/morning$" "$RELEASE_TEST_LOG" >/dev/null; then
    printf 'FAIL target windows/amd64: missing exe, install.ps1 copy, or public key\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
unset MORNING_REQUIRE_PUBLIC_KEY MORNING_UPDATE_PUBLIC_KEY RELEASE_TEST_UNAME

# Private-key isolation when caller exports MORNING_UPDATE_PRIVATE_KEY=synthetic-only.
export MORNING_UPDATE_PRIVATE_KEY=synthetic-only
export RELEASE_TEST_FORBID_TOOL_PRIVKEY=1
export RELEASE_TEST_UNAME=Linux
export MORNING_BUILD_SKIP_TYPECHECK=1
if build_case 'target linux/amd64 strips inherited private key (skip-typecheck=1)' 0 target linux/amd64; then
  if [ ! -x "$T/repo/dist/linux_amd64/morning" ] ||
    ! grep -Fxq 'npm ci --no-audit --no-fund' "$RELEASE_TEST_LOG" ||
    ! grep -Fxq 'npx vite build' "$RELEASE_TEST_LOG"; then
    printf 'FAIL target private-key isolation skip-typecheck=1: missing expected web/go outputs\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
export MORNING_BUILD_SKIP_TYPECHECK=0
if build_case 'target linux/amd64 strips inherited private key (skip-typecheck=0)' 0 target linux/amd64; then
  if [ ! -x "$T/repo/dist/linux_amd64/morning" ] ||
    ! grep -Fxq 'npm ci' "$RELEASE_TEST_LOG" ||
    ! grep -Fxq 'npm run build' "$RELEASE_TEST_LOG"; then
    printf 'FAIL target private-key isolation skip-typecheck=0: missing expected web/go outputs\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
unset MORNING_BUILD_SKIP_TYPECHECK RELEASE_TEST_UNAME RELEASE_TEST_FORBID_TOOL_PRIVKEY MORNING_UPDATE_PRIVATE_KEY

# Composable package-macos subcommand (no Go, no Node, no private key, with hdiutil retry).
package_macos_case() {
  local name="$1" want="$2" bin_ver="$3" status=0
  reset_build_repo
  mkdir -p "$T/repo/dist/darwin_arm64"
  if [ -n "$bin_ver" ]; then
    cat > "$T/repo/dist/darwin_arm64/morning" <<BIN
#!/bin/bash
if [ "\${RELEASE_TEST_FORBID_TOOL_PRIVKEY:-0}" = 1 ] && [ -n "\${MORNING_UPDATE_PRIVATE_KEY+x}" ]; then
  echo 'morning binary inherited MORNING_UPDATE_PRIVATE_KEY' >&2
  exit 7
fi
if [ "\$1" = version ]; then
  printf '%s\n' '$bin_ver'
  exit 0
fi
exit 0
BIN
    chmod +x "$T/repo/dist/darwin_arm64/morning"
  fi
  : > "$RELEASE_TEST_LOG"
  rm -f "$T/hdiutil-count"
  PATH="$T/tools:$PATH" MORNING_VERSION=v0.0.1 RELEASE_TEST_HDIUTIL_STATE="$T/hdiutil-count" \
    "$BASH_BIN" "$T/repo/scripts/build.sh" package-macos > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf 'FAIL %s: exit=%s, want=%s\n' "$name" "$status" "$want" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  if grep -Eq '^(go |npm |npx |release-signer )' "$RELEASE_TEST_LOG"; then
    printf 'FAIL %s: package-macos must not run Go, npm, npx, or release-signer\n' "$name" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  printf 'ok   %s\n' "$name"
  PASSED=$((PASSED + 1))
}

export MACOS_SIGN_IDENTITY='Developer ID Application: Test Org (TEAM123456)'
export MACOS_NOTARY_PROFILE='morning-notary'
export MACOS_NOTARY_KEYCHAIN='/tmp/test.keychain-db'
export MACOS_REQUIRE_NOTARIZATION=1
if package_macos_case 'package-macos signs, notarizes, and packages without Go or Node' 0 'morning version v0.0.1 go1.27.0 darwin/arm64'; then
  if [ ! -s "$T/repo/dist/morning_darwin_arm64.dmg" ] || [ ! -s "$T/repo/dist/morning_darwin_arm64.tar.gz" ]; then
    printf 'FAIL package-macos: missing dmg or tar.gz\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
export RELEASE_TEST_HDIUTIL_FAIL_COUNT=2
if package_macos_case 'package-macos retries hdiutil create on transient failure' 0 'morning version v0.0.1 go1.27.0 darwin/arm64'; then
  if [ "$(grep -c '^hdiutil create ' "$RELEASE_TEST_LOG")" -ne 3 ] || [ ! -s "$T/repo/dist/morning_darwin_arm64.dmg" ]; then
    printf 'FAIL package-macos hdiutil retry: expected 3 hdiutil attempts and valid dmg\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
export RELEASE_TEST_HDIUTIL_FAIL_COUNT=3
package_macos_case 'package-macos fails after 3 hdiutil create failures' 1 'morning version v0.0.1 go1.27.0 darwin/arm64' || true
unset RELEASE_TEST_HDIUTIL_FAIL_COUNT
package_macos_case 'package-macos rejects version mismatch' 1 'morning version v9.9.9 go1.27.0 darwin/arm64' || true
package_macos_case 'package-macos rejects missing binary' 1 '' || true
export RELEASE_TEST_UNAME=Linux
package_macos_case 'package-macos rejects non-Darwin host' 1 'morning version v0.0.1 go1.27.0 darwin/arm64' || true
unset RELEASE_TEST_UNAME
export MORNING_UPDATE_PRIVATE_KEY=synthetic-only RELEASE_TEST_FORBID_TOOL_PRIVKEY=1
if package_macos_case 'package-macos strips inherited private key' 0 'morning version v0.0.1 go1.27.0 darwin/arm64'; then
  if [ ! -s "$T/repo/dist/morning_darwin_arm64.dmg" ] || [ ! -s "$T/repo/dist/morning_darwin_arm64.tar.gz" ]; then
    printf 'FAIL package-macos private-key isolation: missing dmg or tar.gz\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
unset MORNING_UPDATE_PRIVATE_KEY RELEASE_TEST_FORBID_TOOL_PRIVKEY MACOS_SIGN_IDENTITY MACOS_NOTARY_PROFILE MACOS_NOTARY_KEYCHAIN MACOS_REQUIRE_NOTARIZATION

# Composable sign-release subcommand.
export MORNING_UPDATE_PRIVATE_KEY="$saved_key"
unset saved_key

sign_release_case() {
  local name="$1" want="$2" drop_asset="$3" status=0
  reset_build_repo
  mkdir -p "$T/repo/dist"
  printf 'synthetic dmg\n' > "$T/repo/dist/morning_darwin_arm64.dmg"
  printf 'synthetic tar\n' > "$T/repo/dist/morning_darwin_arm64.tar.gz"
  printf 'synthetic exe\n' > "$T/repo/dist/morning_windows_amd64.exe"
  cp "$T/repo/scripts/install.ps1" "$T/repo/dist/install.ps1"
  printf 'stale\n' > "$T/repo/dist/SHA256SUMS"
  if [ -n "$drop_asset" ]; then
    rm -f "$T/repo/dist/$drop_asset"
  fi
  : > "$RELEASE_TEST_LOG"
  PATH="$T/tools:$PATH" MORNING_VERSION=v0.0.1 "$BASH_BIN" "$T/repo/scripts/build.sh" sign-release > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf 'FAIL %s: exit=%s, want=%s\n' "$name" "$status" "$want" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [ "$want" -ne 0 ] && [ -e "$T/repo/dist/SHA256SUMS" ]; then
    printf 'FAIL %s: failed sign-release left stale SHA256SUMS\n' "$name" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  printf 'ok   %s\n' "$name"
  PASSED=$((PASSED + 1))
}

export MORNING_UPDATE_PUBLIC_KEY="$TEST_PUBLIC_KEY"
if sign_release_case 'sign-release succeeds with matching public key' 0 ''; then
  if [ ! -s "$T/repo/dist/update-darwin-arm64.json" ] || [ ! -s "$T/repo/dist/SHA256SUMS" ] || [ ! -s "$T/repo/dist/SHA256SUMS.sig" ] ||
    ! (cd "$T/repo/dist" && "$RELEASE_TEST_SHASUM" -a 256 -c SHA256SUMS >/dev/null); then
    printf 'FAIL sign-release: missing or invalid signed outputs\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
export MORNING_UPDATE_PUBLIC_KEY="$OTHER_PUBLIC_KEY"
sign_release_case 'sign-release rejects mismatched public key' 1 '' || true
export MORNING_UPDATE_PUBLIC_KEY="$TEST_PUBLIC_KEY"
sign_release_case 'sign-release rejects missing install.ps1' 1 install.ps1 || true
unset MORNING_UPDATE_PUBLIC_KEY

if build_case 'release build succeeds' 0 release; then
  for target in linux_amd64 linux_arm64; do
    if [ ! -x "$T/repo/dist/$target/morning" ] || ! grep -E "^go ${target/_//} CGO=0 build -trimpath -ldflags .*github.com/vibeidle/morning/pkg/version.Version=v0.0.1 .* -o dist/$target/morning ./cmd/morning$" "$RELEASE_TEST_LOG" >/dev/null; then
      printf 'FAIL release target %s: missing binary, target, or version injection\n' "$target" >&2
      FAILED=$((FAILED + 1))
    fi
    if grep -E "^go ${target/_//} .*(mygo_updates|packageUpdateFeed)" "$RELEASE_TEST_LOG" >/dev/null; then
      printf 'FAIL release target %s: linux Docker binary must not enable mygo_updates\n' "$target" >&2
      FAILED=$((FAILED + 1))
    fi
  done
  if [ ! -x "$T/repo/dist/darwin_arm64/morning" ] || ! grep -E "^go darwin/arm64 CGO=0 build -trimpath -ldflags .*github.com/vibeidle/morning/pkg/version.Version=v0.0.1 .*packageUpdateFeed=https://github.com/vibeidle/morning/releases/latest/download/update-darwin-arm64.json -tags mygo_updates -o dist/darwin_arm64/morning ./cmd/morning$" "$RELEASE_TEST_LOG" >/dev/null; then
    printf 'FAIL release target darwin_arm64: missing binary, version injection, or mygo_updates build tag\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if grep -E "^go darwin/amd64 " "$RELEASE_TEST_LOG" >/dev/null || [ -e "$T/repo/dist/darwin_amd64" ] || [ -e "$T/repo/dist/update-darwin-amd64.json" ]; then
    printf 'FAIL release build: must not build or emit darwin/amd64 artifacts\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if ! grep -Fq "plutil -insert CFBundleShortVersionString -string 0.0.1 " "$RELEASE_TEST_LOG" ||
    ! grep -Fq "plutil -insert CFBundleVersion -string 0.0.1 " "$RELEASE_TEST_LOG" ||
    ! grep -Fq "plutil -insert LSMinimumSystemVersion -string 13.0 " "$RELEASE_TEST_LOG"; then
    printf 'FAIL release darwin bundle: Info.plist version must strip v prefix and set LSMinimumSystemVersion\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if [ ! -x "$T/repo/dist/windows_amd64/morning.exe" ] ||
    ! grep -E "^go windows/amd64 CGO=0 build -trimpath -buildvcs=false -ldflags=-s -w -o internal/update/launcher-amd64.com ./cmd/morning-com$" "$RELEASE_TEST_LOG" >/dev/null ||
    ! grep -E "^winres run ./scripts/winres -icon internal/desktop/assets/AppIcon.ico -version v0.0.1 -out cmd/morning/rsrc_windows_amd64.syso$" "$RELEASE_TEST_LOG" >/dev/null ||
    ! grep -E "^go windows/amd64 CGO=0 build -trimpath -ldflags .*github.com/vibeidle/morning/pkg/version.Version=v0.0.1 .*-s -w -H=windowsgui -X github.com/vibeidle/morning/internal/update.PublicKey=.* -tags comlauncher -o dist/windows_amd64/morning.exe ./cmd/morning$" "$RELEASE_TEST_LOG" >/dev/null; then
    printf 'FAIL release target windows_amd64: missing binary, launcher, winres, windowsgui, or comlauncher tag\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if grep -E "^go windows/amd64 .*(mygo_updates|packageUpdateFeed)" "$RELEASE_TEST_LOG" >/dev/null; then
    printf 'FAIL release target windows_amd64: must not set mygo_updates or packageUpdateFeed\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if [ -e "$T/repo/cmd/morning/rsrc_windows_amd64.syso" ] || [ -e "$T/repo/internal/update/launcher-amd64.com" ]; then
    printf 'FAIL release target windows_amd64: generated .syso or .com artifact was not cleaned up\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if ! grep -Fq '"signature2":' "$T/repo/dist/update-darwin-arm64.json"; then
    printf 'FAIL release manifest update-darwin-arm64.json: missing signature2\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if [ ! -s "$T/repo/dist/morning_darwin_arm64.dmg" ] || [ ! -s "$T/repo/dist/morning_darwin_arm64.tar.gz" ]; then
    printf 'FAIL release darwin artifacts: missing dmg or tar.gz\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if [ -e "$T/repo/dist/update-windows-amd64.json" ] || [ -e "$T/repo/dist/morning_linux_amd64" ] || [ -e "$T/repo/dist/morning_linux_arm64" ] || [ -e "$T/repo/dist/morning_darwin_arm64" ]; then
    printf 'FAIL release build: unexpected bare binary or windows manifest in dist root\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if [ "$(grep -c '^npm ci$' "$RELEASE_TEST_LOG")" -ne 1 ] || [ "$(grep -c '^npm run build$' "$RELEASE_TEST_LOG")" -ne 1 ] || [ "$(grep -c '^go ' "$RELEASE_TEST_LOG")" -ne 5 ]; then
    printf 'FAIL release build: expected one Web build and five Go builds\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if ! (cd "$T/repo/dist" && "$RELEASE_TEST_SHASUM" -a 256 -c LINUX_SHA256SUMS >/dev/null); then
    printf 'FAIL release LINUX_SHA256SUMS verification failed\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if ! cmp "$T/repo/dist/windows_amd64/morning.exe" "$T/repo/dist/morning_windows_amd64.exe" || ! cmp "$T/repo/scripts/install.ps1" "$T/repo/dist/install.ps1"; then
    printf 'FAIL release assets windows_amd64 / install.ps1 mismatch\n' >&2
    FAILED=$((FAILED + 1))
  fi
  if ! (cd "$T/repo/dist" && "$RELEASE_TEST_SHASUM" -a 256 -c SHA256SUMS >/dev/null) ||
    ! grep -Eq '^[0-9a-f]{64}  morning_darwin_arm64\.dmg$' "$T/repo/dist/SHA256SUMS" ||
    ! grep -Eq '^[0-9a-f]{64}  morning_darwin_arm64\.tar\.gz$' "$T/repo/dist/SHA256SUMS" ||
    ! grep -Eq '^[0-9a-f]{64}  morning_windows_amd64\.exe$' "$T/repo/dist/SHA256SUMS" ||
    ! grep -Eq '^[0-9a-f]{64}  install\.ps1$' "$T/repo/dist/SHA256SUMS" ||
    ! grep -Eq '^[0-9a-f]{64}  update-darwin-arm64\.json$' "$T/repo/dist/SHA256SUMS"; then
    printf 'FAIL release checksums: expected exact published asset digests\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi

export MACOS_SIGN_IDENTITY='Developer ID Application: Test Org (TEAM123456)'
export MACOS_NOTARY_PROFILE='morning-notary'
export MACOS_NOTARY_KEYCHAIN='/tmp/test.keychain-db'
export MACOS_REQUIRE_NOTARIZATION=1
if build_case 'signed and notarized release build succeeds' 0 release; then
  if ! grep -Fq "codesign --force --options runtime --timestamp --sign Developer ID Application: Test Org (TEAM123456) dist/darwin_arm64/morning.app" "$RELEASE_TEST_LOG" ||
    ! grep -Fq "codesign --force --timestamp --sign Developer ID Application: Test Org (TEAM123456) dist/morning_darwin_arm64.dmg" "$RELEASE_TEST_LOG" ||
    ! grep -Fq "xcrun notarytool submit " "$RELEASE_TEST_LOG" ||
    ! grep -Fq "xcrun stapler staple dist/darwin_arm64/morning.app" "$RELEASE_TEST_LOG" ||
    ! grep -Fq "xcrun stapler staple dist/morning_darwin_arm64.dmg" "$RELEASE_TEST_LOG"; then
    printf 'FAIL signed/notarized release: missing expected codesign, notarytool, or stapler invocations\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
export RELEASE_TEST_NOTARY_FAIL=1
build_case 'rejected notarization stops release' 1 release || true
unset RELEASE_TEST_NOTARY_FAIL
export RELEASE_TEST_STAPLE_VALIDATE_FAIL=morning.app
if build_case 'app staple validation failure stops release before tar and dmg' 1 release; then
  if [ -e "$T/repo/dist/morning_darwin_arm64.tar.gz" ] || [ -e "$T/repo/dist/morning_darwin_arm64.dmg" ]; then
    printf 'FAIL app staple validation failure: tar or dmg was still produced\n' >&2
    FAILED=$((FAILED + 1))
  fi
fi
export RELEASE_TEST_STAPLE_VALIDATE_FAIL=morning_darwin_arm64.dmg
build_case 'dmg staple validation failure stops release' 1 release || true
unset RELEASE_TEST_STAPLE_VALIDATE_FAIL
unset MACOS_NOTARY_PROFILE
build_case 'require notarization rejects missing notary profile' 1 release || true
export MACOS_NOTARY_PROFILE='morning-notary'
unset MACOS_SIGN_IDENTITY
build_case 'require notarization rejects ad-hoc signing identity' 1 release || true
unset MACOS_NOTARY_PROFILE MACOS_NOTARY_KEYCHAIN MACOS_REQUIRE_NOTARIZATION

saved_key="$MORNING_UPDATE_PRIVATE_KEY"
unset MORNING_UPDATE_PRIVATE_KEY
build_case 'missing signing secret stops release' 1 release || true
export MORNING_UPDATE_PRIVATE_KEY="$saved_key"
unset saved_key

export RELEASE_TEST_NPM_FAIL=1
build_case 'npm failure stops release' 7 release || true
unset RELEASE_TEST_NPM_FAIL
export RELEASE_TEST_NO_WEB=1
build_case 'missing console stops release' 1 release || true
unset RELEASE_TEST_NO_WEB
export RELEASE_TEST_GO_FAIL=1
build_case 'Go failure stops release' 9 release || true
unset RELEASE_TEST_GO_FAIL
export RELEASE_TEST_HASH_FAIL=1
build_case 'checksum failure stops release without a partial manifest' 8 release || true
unset RELEASE_TEST_HASH_FAIL
build_case 'release rejects extra arguments' 2 release amd64 || true
build_case 'unsupported linux target' 2 linux unsupported || true
if [ -s "$RELEASE_TEST_LOG" ]; then
  printf 'FAIL invalid target started a build\n' >&2
  FAILED=$((FAILED + 1))
fi
for mode in explicit docker fallback windows host; do
  case "$mode" in
    explicit) args=(linux amd64 arm64); paths=(dist/linux_amd64/morning dist/linux_arm64/morning) ;;
    docker) args=(linux); paths=(dist/linux_arm64/morning) ;;
    fallback) args=(linux); paths=(dist/linux_amd64/morning); export RELEASE_TEST_NO_DOCKER=1 ;;
    windows) args=(windows); paths=(dist/windows_amd64/morning.exe) ;;
    host) args=(bin/custom); paths=(bin/custom) ;;
  esac
  if build_case "existing $mode build interface" 0 "${args[@]}"; then
    for path in "${paths[@]}"; do
      if [ ! -x "$T/repo/$path" ]; then
        printf 'FAIL existing %s interface: missing %s\n' "$mode" "$path" >&2
        FAILED=$((FAILED + 1))
      fi
    done
  fi
  unset RELEASE_TEST_NO_DOCKER
done

# MORNING_BUILD_SKIP_WEB=1 fails closed without prebuilt console and skips npm/npx when present.
reset_build_repo
: > "$RELEASE_TEST_LOG"
status=0
PATH="$T/tools:$PATH" MORNING_VERSION=v0.0.1 MORNING_BUILD_SKIP_WEB=1 \
  "$BASH_BIN" "$T/repo/scripts/build.sh" linux amd64 > "$T/output" 2>&1 || status=$?
if [ "$status" -ne 1 ] || grep -Eq '^(npm |npx |go )' "$RELEASE_TEST_LOG"; then
  printf 'FAIL MORNING_BUILD_SKIP_WEB=1 missing index.html: exit=%s, expected exit=1 without npm/npx/go\n' "$status" >&2
  cat "$T/output" >&2
  FAILED=$((FAILED + 1))
else
  printf 'ok   MORNING_BUILD_SKIP_WEB=1 fails closed when index.html is absent\n'
  PASSED=$((PASSED + 1))
fi

reset_build_repo
mkdir -p "$T/repo/internal/morning/webui/dist"
printf '<html>prebuilt console</html>\n' > "$T/repo/internal/morning/webui/dist/index.html"
: > "$RELEASE_TEST_LOG"
status=0
PATH="$T/tools:$PATH" MORNING_VERSION=v0.0.1 MORNING_BUILD_SKIP_WEB=1 \
  "$BASH_BIN" "$T/repo/scripts/build.sh" linux amd64 > "$T/output" 2>&1 || status=$?
if [ "$status" -ne 0 ] || [ ! -x "$T/repo/dist/linux_amd64/morning" ] || grep -Eq '^(npm |npx )' "$RELEASE_TEST_LOG"; then
  printf 'FAIL MORNING_BUILD_SKIP_WEB=1 prebuilt index.html: exit=%s, expected linux_amd64 binary without npm/npx\n' "$status" >&2
  cat "$T/output" >&2
  FAILED=$((FAILED + 1))
else
  printf 'ok   MORNING_BUILD_SKIP_WEB=1 succeeds without npm/npx when index.html is present\n'
  PASSED=$((PASSED + 1))
fi

build_case 'prepare publish assets' 0 release
cp -R "$T/repo/dist" "$T/assets"
export RELEASE_TEST_STATE="$T/state"
cat > "$T/tools/gh" <<'TOOL'
#!/bin/bash
set -eu
printf 'gh %s\n' "$*" >> "$RELEASE_TEST_LOG"
case "$1 $2" in
  'release view') exit "${RELEASE_TEST_RELEASE_MISSING:-0}" ;;
  'release create'|'release edit')
    if [ "$2" = create ] && [ "${RELEASE_TEST_RELEASE_MISSING:-0}" = 0 ]; then exit 1; fi
    if [ "$2" = edit ] && [ "${RELEASE_TEST_RELEASE_MISSING:-0}" = 1 ]; then exit 1; fi
    printf '%s\n' "$@" > "$RELEASE_TEST_STATE/release"
    ;;
  'release upload')
    for arg in "$@"; do
      if [ -f "$arg" ] && [ -e "$RELEASE_TEST_STATE/assets/${arg##*/}" ]; then
        case "$*" in *' --clobber') ;; *) exit 1 ;; esac
      fi
    done
    ;;
  *) exit 2 ;;
esac
for arg in "$@"; do
  if [ -f "$arg" ]; then cp "$arg" "$RELEASE_TEST_STATE/assets/"; fi
done
TOOL
cat > "$T/tools/docker" <<'TOOL'
#!/bin/bash
set -eu
printf 'docker %s\n' "$*" >> "$RELEASE_TEST_LOG"
case "$1" in
  buildx)
    if [ "${2:-}" = imagetools ]; then
      exit "${RELEASE_TEST_PROMOTE_EXIT:-0}"
    fi
    exit "${RELEASE_TEST_BUILD_EXIT:-0}"
    ;;
  run)
    for input in MORNING_PUBLIC_URL=http://127.0.0.1:5031 MORNING_ADMIN_KEY=release-smoke-only-admin-key; do
      case "$*" in *"-e $input"*) ;; *) touch "$RELEASE_TEST_STATE/invalid-startup" ;; esac
    done
    case "$*" in *linux/amd64*) echo container-amd64 ;; *linux/arm64*) echo container-arm64 ;; *) exit 2 ;; esac
    ;;
  inspect)
    for container in "$@"; do :; done
    if [ -e "$RELEASE_TEST_STATE/invalid-startup" ]; then
      echo 'exited unhealthy'
    elif [ "${RELEASE_TEST_BAD_ARCH:-}" = "${container#container-}" ]; then
      echo "${RELEASE_TEST_HEALTH:-running unhealthy}"
    elif [ ! -f "$RELEASE_TEST_STATE/$container" ]; then
      touch "$RELEASE_TEST_STATE/$container"
      echo 'running starting'
    else
      echo 'running healthy'
    fi
    ;;
  exec)
    tag="$RELEASE_TEST_TAG"
    if [ "${RELEASE_TEST_WRONG_VERSION:-}" = "${2#container-}" ]; then tag=v9.9.9; fi
    printf 'morning version %s go1.27.0 linux/%s\n' "$tag" "${2#container-}"
    ;;
  push) echo "$2" >> "$RELEASE_TEST_STATE/pushed" ;;
  tag|rm|logs) ;;
  *) exit 2 ;;
esac
TOOL
chmod +x "$T/tools/"*

publish_case() {
  local name="$1" want="$2" kind="$3" tag="$4" status=0
  rm -rf "$RELEASE_TEST_STATE"
  mkdir -p "$RELEASE_TEST_STATE/assets"
  if [ "$kind" = release ] && [ "${RELEASE_TEST_RELEASE_MISSING:-0}" = 0 ]; then
    for asset in "$T/assets"/morning_* "$T/assets"/install.ps1 "$T/assets"/SHA256SUMS* "$T/assets"/update-*.json; do
      printf 'previous release asset\n' > "$RELEASE_TEST_STATE/assets/${asset##*/}"
    done
  fi
  : > "$RELEASE_TEST_LOG"
  : > "$RELEASE_TEST_STATE/pushed"
  PATH="$T/tools:$PATH" RELEASE_TEST_TAG="$tag" "$BASH_BIN" "$T/repo/scripts/release-publish.sh" "$kind" "$tag" > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf 'FAIL %s: exit=%s, want=%s\n' "$name" "$status" "$want" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [ "$want" -ne 0 ] && { [ -s "$RELEASE_TEST_STATE/pushed" ] || [ -e "$RELEASE_TEST_STATE/release" ]; }; then
    printf 'FAIL %s: failed validation published artifacts\n' "$name" >&2
    FAILED=$((FAILED + 1))
    return 1
  fi
  printf 'ok   %s\n' "$name"
  PASSED=$((PASSED + 1))
}

for tag in v0.0.1-rc.1 v1.2.3-beta v1.2.3-alpha.2 v1.2 v01.2.3 1.2.3 v1.2.3+build \
  v1.02.3 v1.2.03 v1.2.3.4 v1.2.x v1.2.3suffix 'v1.2.3 ' ''; do
  for kind in verify release image image-stage image-latest; do
    if publish_case "$kind rejects tag $tag" 2 "$kind" "$tag"; then
      if [ -s "$RELEASE_TEST_LOG" ] || ! grep -Fq 'Invalid release tag:' "$T/output"; then
        printf 'FAIL %s tag %s: expected invalid-tag diagnostic without external calls\n' "$kind" "$tag" >&2
        FAILED=$((FAILED + 1))
      fi
    fi
  done
done

for tag in v0.0.1 v0.0.2; do
  for missing in 0 1; do
    export RELEASE_TEST_RELEASE_MISSING="$missing"
    if publish_case "release $tag missing=$missing" 0 release "$tag"; then
      if ! grep -Fxq -- '--prerelease=false' "$RELEASE_TEST_STATE/release" ||
        ! grep -Fxq -- '--latest=true' "$RELEASE_TEST_STATE/release" ||
        ! diff -u "$T/assets/SHA256SUMS" "$RELEASE_TEST_STATE/assets/SHA256SUMS" ||
        ! diff -u "$T/assets/SHA256SUMS.sig" "$RELEASE_TEST_STATE/assets/SHA256SUMS.sig" ||
        ! (cd "$RELEASE_TEST_STATE/assets" && "$RELEASE_TEST_SHASUM" -a 256 -c SHA256SUMS); then
        printf 'FAIL release %s: wrong prerelease/latest state or missing/changed assets\n' "$tag" >&2
        FAILED=$((FAILED + 1))
      fi
    fi
  done
  unset RELEASE_TEST_RELEASE_MISSING
  if publish_case "image $tag" 0 image "$tag"; then
    printf 'ghcr.io/vibeidle/morning:%s\nghcr.io/vibeidle/morning:latest\n' "$tag" > "$T/want-pushed"
    if ! diff -u "$T/want-pushed" "$RELEASE_TEST_STATE/pushed" ||
      ! grep -Fxq "docker tag ghcr.io/vibeidle/morning:$tag ghcr.io/vibeidle/morning:latest" "$RELEASE_TEST_LOG"; then
      printf 'FAIL image %s: expected version tag and latest from the same image\n' "$tag" >&2
      FAILED=$((FAILED + 1))
    fi
    if [ "$(grep -c '^docker buildx build ' "$RELEASE_TEST_LOG")" -ne 1 ] ||
      ! grep -Fxq "docker buildx build --platform linux/amd64,linux/arm64 --load --tag ghcr.io/vibeidle/morning:$tag ." "$RELEASE_TEST_LOG"; then
      printf 'FAIL image %s: expected one loaded multi-arch build\n' "$tag" >&2
      FAILED=$((FAILED + 1))
    fi
    for arch in amd64 arm64; do
      if ! cmp "$T/assets/linux_$arch/morning" "$T/repo/dist/linux_$arch/morning"; then
        printf 'FAIL image %s: %s input differs from this run\n' "$tag" "$arch" >&2
        FAILED=$((FAILED + 1))
      fi
      if ! grep -Fxq "docker run -d --pull=never --platform linux/$arch --tmpfs /data:rw,mode=0755 -e MORNING_PUBLIC_URL=http://127.0.0.1:5031 -e MORNING_ADMIN_KEY=release-smoke-only-admin-key ghcr.io/vibeidle/morning:$tag" "$RELEASE_TEST_LOG"; then
        printf 'FAIL image %s: smoke did not start the built %s image tag\n' "$tag" "$arch" >&2
        FAILED=$((FAILED + 1))
      fi
      if ! grep -Fxq "docker exec container-$arch morning version" "$RELEASE_TEST_LOG" ||
        ! grep -Fxq "docker rm -f container-$arch" "$RELEASE_TEST_LOG"; then
        printf 'FAIL image %s: missing %s smoke or cleanup\n' "$tag" "$arch" >&2
        FAILED=$((FAILED + 1))
      fi
    done
  fi
  if publish_case "image-stage $tag pushes only versioned tag" 0 image-stage "$tag"; then
    printf 'ghcr.io/vibeidle/morning:%s\n' "$tag" > "$T/want-pushed"
    if ! diff -u "$T/want-pushed" "$RELEASE_TEST_STATE/pushed" ||
      grep -Fq ':latest' "$RELEASE_TEST_LOG"; then
      printf 'FAIL image-stage %s: must push only versioned tag and never touch :latest\n' "$tag" >&2
      FAILED=$((FAILED + 1))
    fi
  fi
  if publish_case "image-latest $tag promotes manifest atomically" 0 image-latest "$tag"; then
    if ! grep -Fxq "docker buildx imagetools create -t ghcr.io/vibeidle/morning:latest ghcr.io/vibeidle/morning:$tag" "$RELEASE_TEST_LOG" ||
      grep -Fq 'docker buildx build' "$RELEASE_TEST_LOG" ||
      [ -s "$RELEASE_TEST_STATE/pushed" ]; then
      printf 'FAIL image-latest %s: expected only docker buildx imagetools create\n' "$tag" >&2
      FAILED=$((FAILED + 1))
    fi
  fi
done
rm -f "$T/repo/dist/LINUX_SHA256SUMS"
publish_case 'image-stage succeeds without LINUX_SHA256SUMS when binaries exist' 0 image-stage v0.0.2 || true
cp "$T/assets/LINUX_SHA256SUMS" "$T/repo/dist/LINUX_SHA256SUMS"
export RELEASE_TEST_PROMOTE_EXIT=5
publish_case 'image-latest propagates imagetools failure' 5 image-latest v0.0.2 || true
unset RELEASE_TEST_PROMOTE_EXIT

for arch in amd64 arm64; do
  export RELEASE_TEST_BAD_ARCH="$arch"
  for health in 'running unhealthy' 'exited unhealthy' 'running starting'; do
    export RELEASE_TEST_HEALTH="$health"
    publish_case "image rejects $arch $health" 1 image v1.2.3 || true
    if ! grep -Fxq "docker rm -f container-$arch" "$RELEASE_TEST_LOG"; then
      printf 'FAIL image failure did not clean up %s\n' "$arch" >&2
      FAILED=$((FAILED + 1))
    fi
  done
  unset RELEASE_TEST_BAD_ARCH RELEASE_TEST_HEALTH
  export RELEASE_TEST_WRONG_VERSION="$arch"
  publish_case "image rejects $arch version mismatch" 1 image v1.2.3 || true
  if ! grep -Fxq "docker rm -f container-$arch" "$RELEASE_TEST_LOG"; then
    printf 'FAIL version mismatch did not clean up %s\n' "$arch" >&2
    FAILED=$((FAILED + 1))
  fi
  unset RELEASE_TEST_WRONG_VERSION
done
export RELEASE_TEST_BUILD_EXIT=9
publish_case 'image build failure prevents publish' 9 image v1.2.3 || true
unset RELEASE_TEST_BUILD_EXIT
printf 'corrupt dmg\n' > "$T/repo/dist/morning_darwin_arm64.dmg"
publish_case 'release rejects checksum mismatch' 1 release v1.2.3 || true
printf 'corrupt linux binary\n' > "$T/repo/dist/linux_amd64/morning"
publish_case 'image rejects checksum mismatch' 1 image v1.2.3 || true
publish_case 'image-stage rejects checksum mismatch' 1 image-stage v1.2.3 || true

printf 'Release selftest: %s passed, %s failed (Bash %s)\n' "$PASSED" "$FAILED" "$("$BASH_BIN" -c 'printf %s "$BASH_VERSION"')"
[ "$FAILED" -eq 0 ]

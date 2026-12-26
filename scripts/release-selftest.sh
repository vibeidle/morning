#!/usr/bin/env bash
# Offline contracts: GitHub and build/runtime tools use synthetic fixtures.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASH_BIN="${1:-/bin/bash}"
export RELEASE_TEST_SHASUM="$(command -v shasum)"
T="$(mktemp -d "${TMPDIR:-/tmp}/release-selftest.XXXXXX")"
mkdir -p "$ROOT/.local"
KEYDIR="$(mktemp -d "$ROOT/.local/release-keys.XXXXXX")"
trap 'rm -rf "$T" "$KEYDIR"' EXIT
go build -o "$T/release-signer" ./internal/update/release
"$T/release-signer" keygen "$KEYDIR"
export MORNING_UPDATE_PRIVATE_KEY="$(cat "$KEYDIR/update.key")"
export RELEASE_TEST_SIGNER="$T/release-signer"
mkdir -p "$T/tools" "$T/repo/scripts" "$T/repo/web"
export RELEASE_TEST_LOG="$T/commands" RELEASE_TEST_RESPONSE="$T/response.json"
SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
LATER=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
FAILED=0
PASSED=0

cat > "$T/tools/gh" <<'TOOL'
#!/bin/bash
printf '%s\n' "$*" >> "$RELEASE_TEST_LOG"
cat "$RELEASE_TEST_RESPONSE"
exit "${RELEASE_TEST_API_EXIT:-0}"
TOOL
chmod +x "$T/tools/gh"

check_case() {
  local name="$1" want="$2" status=0
  : > "$RELEASE_TEST_LOG"
  PATH="$T/tools:$PATH" "$BASH_BIN" "$ROOT/scripts/release-check.sh" "$SHA" example/morning > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf 'FAIL %s: exit=%s, want=%s\n' "$name" "$status" "$want" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return
  fi
  if ! grep -Fxq "api --method GET --paginate --slurp repos/example/morning/actions/workflows/build.yml/runs -f head_sha=$SHA -f per_page=100" "$RELEASE_TEST_LOG"; then
    printf 'FAIL %s: query must target build.yml and the full SHA, including pagination\n' "$name" >&2
    FAILED=$((FAILED + 1))
    return
  fi
  if [ "$want" -eq 0 ]; then
    if ! grep -Fq "Verified build.yml success for $SHA" "$T/output"; then
      printf 'FAIL %s: missing success receipt\n' "$name" >&2
      FAILED=$((FAILED + 1))
      return
    fi
  elif grep -Fq 'Verified build.yml success' "$T/output"; then
    printf 'FAIL %s: rejected commit reported success\n' "$name" >&2
    FAILED=$((FAILED + 1))
    return
  fi
  printf 'ok   %s\n' "$name"
  PASSED=$((PASSED + 1))
}

printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'exact green SHA' 0
printf '[{"workflow_runs":[{"head_sha":"%s","event":"workflow_dispatch","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'lone workflow_dispatch success' 0
printf '[{"workflow_runs":[{"head_sha":"%s","event":"pull_request","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'pull_request success alone cannot pass' 1
printf '[{"workflow_runs":[{"head_sha":"%s","event":"pull_request","status":"completed","conclusion":"success"},{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'pull_request success with push success' 0
for conclusion in failure cancelled timed_out skipped neutral action_required stale; do
  printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"%s"}]}]\n' "$SHA" "$conclusion" > "$RELEASE_TEST_RESPONSE"
  check_case "$conclusion SHA" 1
done
for status in queued in_progress; do
  printf '[{"workflow_runs":[{"head_sha":"%s","event":"push","status":"%s","conclusion":null}]}]\n' "$SHA" "$status" > "$RELEASE_TEST_RESPONSE"
  check_case "$status SHA" 1
done
printf '[{"workflow_runs":[]}]\n' > "$RELEASE_TEST_RESPONSE"
check_case 'no run for SHA' 1
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}]\n' "$LATER" > "$RELEASE_TEST_RESPONSE"
check_case 'only a later commit is green' 1
printf '[{"workflow_runs":[{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"success"},{"head_sha":"%s","head_branch":"main","event":"push","status":"completed","conclusion":"cancelled"}]}]\n' "$LATER" "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'cancelled SHA with later green main' 1
printf '[{"workflow_runs":[{"head_sha":"%s","event":"push","status":"completed","conclusion":"cancelled"},{"head_sha":"%s","event":"workflow_dispatch","status":"completed","conclusion":"success"}]}]\n' "$SHA" "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'same page cancelled push then dispatch success' 0
printf '[{"workflow_runs":[{"head_sha":"%s","event":"workflow_dispatch","status":"completed","conclusion":"success"},{"head_sha":"%s","event":"push","status":"completed","conclusion":"cancelled"}]}]\n' "$SHA" "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'same page dispatch success then cancelled push' 0
printf '[{"workflow_runs":[{"head_sha":"%s","event":"push","status":"completed","conclusion":"failure"},{"head_sha":"%s","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'same page failed push then push success' 0
printf '[{"workflow_runs":[{"head_sha":"%s","event":"push","status":"completed","conclusion":"failure"}]},{"workflow_runs":[{"head_sha":"%s","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'one exact success on an older page is sufficient' 0
printf '[{"workflow_runs":[{"head_sha":"%s","event":"push","status":"in_progress","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
check_case 'incomplete run cannot pass even with a success conclusion' 1
printf '[{"workflow_runs":[{"head_sha":"%s","event":"push","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
export RELEASE_TEST_API_EXIT=17
check_case 'GitHub API failure' 17
unset RELEASE_TEST_API_EXIT
printf 'not JSON\n' > "$RELEASE_TEST_RESPONSE"
check_case 'malformed API response' 1

: > "$RELEASE_TEST_LOG"
status=0
PATH="$T/tools:$PATH" "$BASH_BIN" "$ROOT/scripts/release-check.sh" abc123 example/morning > "$T/output" 2>&1 || status=$?
if [ "$status" -eq 2 ] && [ ! -s "$RELEASE_TEST_LOG" ]; then
  printf 'ok   short SHA rejected before API call\n'
  PASSED=$((PASSED + 1))
else
  printf 'FAIL short SHA: exit=%s, want=2 without API call\n' "$status" >&2
  FAILED=$((FAILED + 1))
fi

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

cp "$ROOT/scripts/release-check.sh" "$T/repo/scripts/"
export RELEASE_TEST_SHA="$SHA"
cat > "$T/tools/git" <<'TOOL'
#!/bin/bash
printf 'git %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "$*" != 'rev-parse HEAD' ]; then exit 2; fi
printf '%s\n' "$RELEASE_TEST_SHA"
TOOL
chmod +x "$T/tools/git"
printf '[{"workflow_runs":[{"head_sha":"%s","status":"completed","conclusion":"success"}]}]\n' "$SHA" > "$RELEASE_TEST_RESPONSE"
printf 'sha=%s\n' "$SHA" > "$T/want-workflow-output"

workflow_verify_case() {
  local tag="$1" want="$2" status=0
  : > "$RELEASE_TEST_LOG"
  : > "$T/workflow-output"
  (
    cd "$T/repo" || exit 1
    PATH="$T/tools:$PATH" GITHUB_REF_NAME="$tag" GITHUB_REPOSITORY=example/morning \
      GITHUB_OUTPUT="$T/workflow-output" "$BASH_BIN" -e "$T/workflow-verify.sh"
  ) > "$T/output" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf 'FAIL workflow verify %s: exit=%s, want=%s\n' "$tag" "$status" "$want" >&2
    cat "$T/output" >&2
    FAILED=$((FAILED + 1))
    return
  fi
  if [ "$want" -eq 0 ]; then
    if ! diff -u "$T/want-workflow-output" "$T/workflow-output" ||
      ! grep -Fxq 'git rev-parse HEAD' "$RELEASE_TEST_LOG" ||
      ! grep -Fxq "api --method GET --paginate --slurp repos/example/morning/actions/workflows/build.yml/runs -f head_sha=$SHA -f per_page=100" "$RELEASE_TEST_LOG"; then
      printf 'FAIL workflow verify %s: expected checked SHA output and query\n' "$tag" >&2
      FAILED=$((FAILED + 1))
      return
    fi
  elif [ "$want" -eq 2 ]; then
    if [ -s "$RELEASE_TEST_LOG" ] || [ -s "$T/workflow-output" ] ||
      ! grep -Fq 'Invalid release tag:' "$T/output"; then
      printf 'FAIL workflow verify %s: must reject before SHA query or output\n' "$tag" >&2
      FAILED=$((FAILED + 1)); return
    fi
  elif [ -s "$T/workflow-output" ] || ! grep -Fq 'No completed successful build.yml run' "$T/output"; then
    printf 'FAIL workflow verify %s: failed verification exposed a publishable SHA\n' "$tag" >&2
    FAILED=$((FAILED + 1)); return
  fi
  printf 'ok   workflow verify %s\n' "$tag"
  PASSED=$((PASSED + 1))
}

workflow_verify_case v0.0.1 0
workflow_verify_case v0.0.1-rc.1 2
printf '[{"workflow_runs":[]}]\n' > "$RELEASE_TEST_RESPONSE"
workflow_verify_case v0.0.1 1
rm "$T/tools/git"

cp "$ROOT/scripts/build.sh" "$ROOT/scripts/install.ps1" "$T/repo/scripts/"
cat > "$T/tools/npm" <<'TOOL'
#!/bin/bash
printf 'npm %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "${RELEASE_TEST_NPM_FAIL:-0}" = 1 ]; then exit 7; fi
if [ "$*" = 'run build' ] && [ "${RELEASE_TEST_NO_WEB:-0}" != 1 ]; then
  mkdir -p ../internal/morning/webui/dist
  printf '<html>synthetic console</html>\n' > ../internal/morning/webui/dist/index.html
fi
TOOL
cat > "$T/tools/go" <<'TOOL'
#!/bin/bash
if [ "$1" = run ] && [ "$2" = ./internal/update/release ]; then
  shift 2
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
echo Darwin
TOOL
cat > "$T/tools/plutil" <<'TOOL'
#!/bin/bash
printf 'plutil %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "$1" = -create ]; then printf '<plist/>\n' > "$3"; fi
TOOL
cat > "$T/tools/codesign" <<'TOOL'
#!/bin/bash
printf 'codesign %s\n' "$*" >> "$RELEASE_TEST_LOG"
exit 0
TOOL
cat > "$T/tools/ditto" <<'TOOL'
#!/bin/bash
printf 'ditto %s\n' "$*" >> "$RELEASE_TEST_LOG"
if [ "$1" = -c ]; then
  # ditto -c -k --keepParent <src> <zip>
  printf 'synthetic notary zip\n' > "${@: -1}"
else
  # ditto --noclone <src> <dst>
  cp -R "$2" "$3"
fi
TOOL
cat > "$T/tools/hdiutil" <<'TOOL'
#!/bin/bash
printf 'hdiutil %s\n' "$*" >> "$RELEASE_TEST_LOG"
printf 'synthetic dmg image\n' > "${@: -1}"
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

build_case() {
  local name="$1" want="$2" status=0
  shift 2
  rm -rf "$T/repo/dist" "$T/repo/internal" "$T/repo/bin" "$T/repo/cmd"
  mkdir -p "$T/repo/internal/desktop/assets"
  printf 'synthetic icns\n' > "$T/repo/internal/desktop/assets/AppIcon.icns"
  printf 'synthetic ico\n' > "$T/repo/internal/desktop/assets/AppIcon.ico"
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
  buildx) exit "${RELEASE_TEST_BUILD_EXIT:-0}" ;;
  run)
    for input in MORNING_PUBLIC_URL=http://127.0.0.1:5031 MORNING_ADMIN_KEY=release-smoke-only-admin-key; do
      case "$*" in *"-e $input"*) ;; *) touch "$RELEASE_TEST_STATE/invalid-startup" ;; esac
    done
    case "$*" in *linux/amd64*) echo container-amd64 ;; *linux/arm64*) echo container-arm64 ;; *) exit 2 ;; esac
    ;;
  inspect)
    container="${@: -1}"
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
printf '#!/bin/bash\nexit 0\n' > "$T/tools/sleep"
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
  for kind in verify release image; do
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
done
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

printf 'Release selftest: %s passed, %s failed (Bash %s)\n' "$PASSED" "$FAILED" "$("$BASH_BIN" -c 'printf %s "$BASH_VERSION"')"
[ "$FAILED" -eq 0 ]

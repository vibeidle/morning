#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# Release build: embed the Web console, then compile the server and Agent session CLI into one binary; fail on missing output rather than serving an empty page.
# Usage:
#   bash scripts/build.sh [OUT]                  Host binary, defaults to bin/morning
#   bash scripts/build.sh linux [ARCH...]        Cross-compile dist/linux_<arch>/morning for runtime image COPY
#   bash scripts/build.sh windows [ARCH...]      Cross-compile dist/windows_<arch>/morning.exe with embedded morning.com and Win32 resources
#   bash scripts/build.sh target <os/arch>       Cross-compile one target without macOS packaging or Ed25519 private-key signing
#   bash scripts/build.sh package-macos          Package, sign, and notarize dist/darwin_arm64/morning into .app, .tar.gz, and .dmg on macOS
#   bash scripts/build.sh sign-release           Generate update-darwin-arm64.json, SHA256SUMS, and SHA256SUMS.sig for staged assets
#   bash scripts/build.sh release                darwin/arm64 (.app, .dmg, .tar.gz, update JSON), windows/amd64 (.exe, install.ps1), linux/{amd64,arm64} for Docker, and dist/SHA256SUMS
# Optional environment variables:
#   MORNING_BUILD_SKIP_WEB       set to 1 to skip npm ci / vite build and require prebuilt internal/morning/webui/dist/index.html
#   MORNING_BUILD_SKIP_TYPECHECK set to 1 to run vite build without tsc (defaults to 1 for target, 0 otherwise)
#   MORNING_REQUIRE_PUBLIC_KEY   set to 1 to fail target builds for darwin/arm64 or windows/amd64 when MORNING_UPDATE_PUBLIC_KEY is empty
#   MACOS_SIGN_IDENTITY          Developer ID Application identity (defaults to "-" ad-hoc for local builds)
#   MACOS_NOTARY_PROFILE         notarytool keychain profile name; enables notarization & stapling of .app and .dmg
#   MACOS_NOTARY_KEYCHAIN        optional keychain path passed to notarytool --keychain
#   MACOS_REQUIRE_NOTARIZATION   set to 1 in CI to refuse unsigned or unnotarized macOS releases
# linux defaults to the host Docker engine architecture (no image emulation), or the host Go architecture if Docker is unavailable.
VERSION="${MORNING_VERSION:-}"
PUBLIC_KEY="${MORNING_UPDATE_PUBLIC_KEY:-}"
SKIP_WEB="${MORNING_BUILD_SKIP_WEB:-0}"
SKIP_TYPECHECK="${MORNING_BUILD_SKIP_TYPECHECK:-0}"
SIGN_IDENTITY="${MACOS_SIGN_IDENTITY:--}"
NOTARY_PROFILE="${MACOS_NOTARY_PROFILE:-}"
NOTARY_KEYCHAIN="${MACOS_NOTARY_KEYCHAIN:-}"

cleanup_build_artifacts() {
  rm -f cmd/morning/rsrc_windows_*.syso internal/update/launcher-*.com
}
trap cleanup_build_artifacts EXIT

require_macos_notarization_config() {
  if [[ "$(uname -s)" != Darwin ]]; then
    echo 'Bundle release builds require macOS codesign' >&2
    exit 1
  fi
  if [[ "${MACOS_REQUIRE_NOTARIZATION:-0}" == "1" ]]; then
    if [[ -z "$SIGN_IDENTITY" || "$SIGN_IDENTITY" == "-" ]]; then
      echo 'MACOS_SIGN_IDENTITY is required when MACOS_REQUIRE_NOTARIZATION=1' >&2
      exit 1
    fi
    if [[ -z "$NOTARY_PROFILE" ]]; then
      echo 'MACOS_NOTARY_PROFILE is required when MACOS_REQUIRE_NOTARIZATION=1' >&2
      exit 1
    fi
  fi
}

if [[ "${1:-}" == release && "$#" -eq 1 ]]; then
  rm -f dist/SHA256SUMS dist/SHA256SUMS.sig dist/LINUX_SHA256SUMS dist/update-*.json dist/morning_darwin_*.dmg dist/morning_darwin_*.tar.gz
  if [[ -z "${MORNING_UPDATE_PRIVATE_KEY:-}" ]]; then
    echo 'MORNING_UPDATE_PRIVATE_KEY is required for a release' >&2
    exit 1
  fi
  PUBLIC_KEY="$(go run ./internal/update/release public-key)"
  require_macos_notarization_config
fi
LDFLAGS="-X github.com/egoist/mygo.production=1 -X github.com/egoist/mygo.packageName=morning -X github.com/egoist/mygo.packageIdentifier=com.vibeidle.morning"
if [[ -n "$VERSION" ]]; then
  LDFLAGS="$LDFLAGS -X github.com/vibeidle/morning/pkg/version.Version=$VERSION -X github.com/egoist/mygo.packageVersion=$VERSION"
fi

bundle_plist_version() {
  local raw="${VERSION#v}"
  if [[ -z "$raw" ]]; then
    raw="0.0.0"
  fi
  printf '%s\n' "$raw"
}

notarize_and_staple() {
  local submit_path="$1" staple_path="$2" label="$3"
  local notary_args=(notarytool submit "$submit_path" --keychain-profile "$NOTARY_PROFILE" --wait --output-format json)
  if [[ -n "$NOTARY_KEYCHAIN" ]]; then
    notary_args+=(--keychain "$NOTARY_KEYCHAIN")
  fi
  local output status=0
  output="$(xcrun "${notary_args[@]}" 2>&1)" || status=$?
  if [[ "$status" -ne 0 ]] || ! printf '%s\n' "$output" | grep -Eq '"status"[[:space:]]*:[[:space:]]*"Accepted"'; then
    printf 'Notarization failed for %s:\n%s\n' "$label" "$output" >&2
    local sub_id
    sub_id="$(printf '%s\n' "$output" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
    if [[ -n "$sub_id" ]]; then
      local log_args=(notarytool log "$sub_id" --keychain-profile "$NOTARY_PROFILE")
      if [[ -n "$NOTARY_KEYCHAIN" ]]; then
        log_args+=(--keychain "$NOTARY_KEYCHAIN")
      fi
      xcrun "${log_args[@]}" >&2 || true
    fi
    return 1
  fi
  local attempt stapled=0
  for attempt in 1 2 3; do
    if xcrun stapler staple "$staple_path"; then
      stapled=1
      break
    fi
    if [[ "$attempt" -lt 3 ]]; then
      sleep 5
    fi
  done
  if [[ "$stapled" -ne 1 ]]; then
    printf 'Stapling failed for %s\n' "$label" >&2
    return 1
  fi
  if ! xcrun stapler validate "$staple_path"; then
    printf 'Staple validation failed for %s\n' "$label" >&2
    return 1
  fi
  echo "Notarized and stapled $label"
}

make_bundle() {
  local binary="$1" bundle="$2" plist plist_ver
  plist_ver="$(bundle_plist_version)"
  # A case-insensitive volume would otherwise keep the name of an earlier bundle.
  rm -rf "$bundle"
  mkdir -p "$bundle/Contents/MacOS" "$bundle/Contents/Resources"
  cp "$binary" "$bundle/Contents/MacOS/morning"
  cp "$ROOT/internal/desktop/assets/AppIcon.icns" "$bundle/Contents/Resources/AppIcon.icns"
  plist="$bundle/Contents/Info.plist"
  plutil -create xml1 "$plist"
  plutil -insert CFBundleExecutable -string morning "$plist"
  plutil -insert CFBundleIdentifier -string com.vibeidle.morning "$plist"
  plutil -insert CFBundleName -string morning "$plist"
  plutil -insert CFBundleDisplayName -string morning "$plist"
  plutil -insert CFBundleIconFile -string AppIcon "$plist"
  plutil -insert CFBundlePackageType -string APPL "$plist"
  plutil -insert CFBundleShortVersionString -string "$plist_ver" "$plist"
  plutil -insert CFBundleVersion -string "$plist_ver" "$plist"
  plutil -insert LSMinimumSystemVersion -string 13.0 "$plist"
  plutil -insert CFBundleDevelopmentRegion -string en "$plist"
  plutil -insert CFBundleLocalizations -xml '<array><string>en</string><string>zh-Hans</string></array>' "$plist"
  plutil -insert NSHighResolutionCapable -bool YES "$plist"
  plutil -insert NSAppTransportSecurity -xml '<dict><key>NSAllowsLocalNetworking</key><true/><key>NSAllowsArbitraryLoadsInWebContent</key><true/></dict>' "$plist"
  xattr -cr "$bundle" 2>/dev/null || true
  if [[ "$SIGN_IDENTITY" != "-" ]]; then
    codesign --force --options runtime --timestamp --sign "$SIGN_IDENTITY" "$bundle"
    codesign --verify --strict "$bundle"
    echo "Built $bundle (signed with $SIGN_IDENTITY)"
  else
    codesign --force --sign - "$bundle"
    codesign --verify --strict "$bundle"
    echo "Built $bundle (ad-hoc signed)"
  fi
  if [[ -n "$NOTARY_PROFILE" ]]; then
    local notary_dir notary_zip notary_status=0
    notary_dir="$(mktemp -d "${TMPDIR:-/tmp}/morning-notary-app.XXXXXX")"
    notary_zip="$notary_dir/morning.zip"
    if ! ditto -c -k --keepParent "$bundle" "$notary_zip"; then
      rm -rf "$notary_dir"
      exit 1
    fi
    notarize_and_staple "$notary_zip" "$bundle" "morning.app" || notary_status=$?
    rm -rf "$notary_dir"
    if [[ "$notary_status" -ne 0 ]]; then
      exit "$notary_status"
    fi
  fi
}

make_tarball() {
  local bundle_dir="$1" out="$2"
  rm -f "$out"
  # COPYFILE_DISABLE prevents macOS BSD tar from adding AppleDouble (._*) entries that break bundle signatures.
  COPYFILE_DISABLE=1 tar -czf "$out" -C "$bundle_dir" morning.app
  if tar -tzf "$out" | grep -Eq '(^|/)\._'; then
    echo "macOS update archive contains AppleDouble metadata entries: $out" >&2
    exit 1
  fi
  echo "Built $out"
}

make_dmg() {
  local bundle="$1" out="$2"
  local work src attempt dmg_created=0
  work="$(mktemp -d "${TMPDIR:-/tmp}/morning-dmg.XXXXXX")"
  src="$work/src"
  mkdir -p "$src"
  ditto --noclone "$bundle" "$src/morning.app"
  ln -s /Applications "$src/Applications"
  for attempt in 1 2 3; do
    rm -f "$out"
    if hdiutil create -volname morning -srcfolder "$src" -ov -format UDZO "$out"; then
      dmg_created=1
      break
    fi
    if [[ "$attempt" -lt 3 ]]; then
      sleep 5
    fi
  done
  rm -rf "$work"
  if [[ "$dmg_created" -ne 1 ]]; then
    echo "Failed to create DMG: $out" >&2
    exit 1
  fi
  if [[ "$SIGN_IDENTITY" != "-" ]]; then
    codesign --force --timestamp --sign "$SIGN_IDENTITY" "$out"
    codesign --verify --strict "$out"
  fi
  if [[ -n "$NOTARY_PROFILE" ]]; then
    local dmg_notary_status=0
    notarize_and_staple "$out" "$out" "$(basename "$out")" || dmg_notary_status=$?
    if [[ "$dmg_notary_status" -ne 0 ]]; then
      exit "$dmg_notary_status"
    fi
  fi
  echo "Built $out"
}

update_flags() {
  local os="$1" arch="$2"
  TARGET_LDFLAGS="$LDFLAGS"
  TARGET_TAGS=""
  if [[ "$os" == "windows" ]]; then
    TARGET_LDFLAGS="$TARGET_LDFLAGS -s -w -H=windowsgui"
    TARGET_TAGS="comlauncher"
    if [[ -n "$PUBLIC_KEY" ]]; then
      TARGET_LDFLAGS="$TARGET_LDFLAGS -X github.com/vibeidle/morning/internal/update.PublicKey=$PUBLIC_KEY"
    fi
    return
  fi
  if [[ "$os" == "darwin" && "$arch" == "arm64" && -n "$PUBLIC_KEY" ]]; then
    TARGET_LDFLAGS="$TARGET_LDFLAGS -X github.com/vibeidle/morning/internal/update.PublicKey=$PUBLIC_KEY -X github.com/egoist/mygo.packageUpdateKey=$PUBLIC_KEY -X github.com/egoist/mygo.packageUpdateFeed=https://github.com/vibeidle/morning/releases/latest/download/update-$os-$arch.json"
    TARGET_TAGS="mygo_updates"
  fi
}

prepare_windows_target() {
  local arch="$1"
  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath -buildvcs=false -ldflags="-s -w" -o "internal/update/launcher-$arch.com" ./cmd/morning-com
  go run ./scripts/winres -icon internal/desktop/assets/AppIcon.ico -version "${VERSION:-0.0.0}" -out "cmd/morning/rsrc_windows_$arch.syso"
}

build_web() {
  if [[ "${SKIP_WEB:-0}" != "1" ]]; then
    if [[ "${SKIP_TYPECHECK:-0}" == "1" ]]; then
      (unset MORNING_UPDATE_PRIVATE_KEY && cd web && npm ci --no-audit --no-fund && npx vite build)
    else
      (unset MORNING_UPDATE_PRIVATE_KEY && cd web && npm ci && npm run build)
    fi
  fi
  if [[ ! -f internal/morning/webui/dist/index.html ]]; then
    echo "Web console build did not produce internal/morning/webui/dist/index.html" >&2
    exit 1
  fi
}

default_linux_arch() {
  local arch
  arch="$(docker version --format '{{.Server.Arch}}' 2>/dev/null || true)"
  if [[ -z "$arch" ]]; then
    arch="$(go env GOHOSTARCH)"
  fi
  printf '%s\n' "$arch"
}

build_targets() {
  local targets=("$@") target os arch out
  local supported build_args
  supported="$(go tool dist list)"
  for target in "${targets[@]}"; do
    case $'\n'"$supported"$'\n' in
    *$'\n'"$target"$'\n'*) ;;
    *)
      echo "Unsupported target: $target" >&2
      exit 2
      ;;
    esac
  done
  # Build the frontend once and reuse the embedded output across architectures.
  build_web
  for target in "${targets[@]}"; do
    os="${target%/*}"
    arch="${target#*/}"
    out="dist/${os}_$arch/morning"
    if [[ "$os" == "windows" ]]; then
      out="$out.exe"
      prepare_windows_target "$arch"
    fi
    mkdir -p "$(dirname "$out")"
    update_flags "$os" "$arch"
    build_args=(-trimpath -ldflags "$TARGET_LDFLAGS")
    if [[ -n "$TARGET_TAGS" ]]; then
      build_args+=(-tags "$TARGET_TAGS")
    fi
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build "${build_args[@]}" -o "$out" ./cmd/morning
    if [[ "$os" == "windows" ]]; then
      cleanup_build_artifacts
    fi
    echo "Built $out"
  done
}

if [[ "${1:-}" == "target" ]]; then
  unset MORNING_UPDATE_PRIVATE_KEY
  if [[ "$#" -ne 2 ]]; then
    echo 'Usage: bash scripts/build.sh target <os/arch>' >&2
    exit 2
  fi
  target="$2"
  SKIP_TYPECHECK="${MORNING_BUILD_SKIP_TYPECHECK:-1}"
  if [[ "${MORNING_REQUIRE_PUBLIC_KEY:-0}" == "1" ]]; then
    case "$target" in
      darwin/arm64|windows/amd64)
        if [[ -z "$PUBLIC_KEY" ]]; then
          echo "MORNING_UPDATE_PUBLIC_KEY is required when MORNING_REQUIRE_PUBLIC_KEY=1 for $target" >&2
          exit 1
        fi
        ;;
    esac
  fi
  build_targets "$target"
  if [[ "$target" == "windows/amd64" ]]; then
    cp dist/windows_amd64/morning.exe dist/morning_windows_amd64.exe
    cp scripts/install.ps1 dist/install.ps1
  fi
  exit 0
fi

if [[ "${1:-}" == "package-macos" ]]; then
  unset MORNING_UPDATE_PRIVATE_KEY
  if [[ "$#" -ne 1 ]]; then
    echo 'Usage: bash scripts/build.sh package-macos' >&2
    exit 2
  fi
  rm -f dist/morning_darwin_arm64.dmg dist/morning_darwin_arm64.tar.gz
  require_macos_notarization_config
  if [[ ! -x dist/darwin_arm64/morning ]]; then
    echo 'Missing executable dist/darwin_arm64/morning' >&2
    exit 1
  fi
  if [[ -n "$VERSION" ]]; then
    actual_version="$(dist/darwin_arm64/morning version)"
    case "$actual_version" in
      "morning version $VERSION "*) ;;
      *)
        printf 'Unexpected darwin/arm64 version: %s\n' "$actual_version" >&2
        exit 1
        ;;
    esac
  fi
  make_bundle "dist/darwin_arm64/morning" "dist/darwin_arm64/morning.app"
  make_tarball "dist/darwin_arm64" "dist/morning_darwin_arm64.tar.gz"
  make_dmg "dist/darwin_arm64/morning.app" "dist/morning_darwin_arm64.dmg"
  exit 0
fi

if [[ "${1:-}" == "sign-release" ]]; then
  if [[ "$#" -ne 1 ]]; then
    echo 'Usage: bash scripts/build.sh sign-release' >&2
    exit 2
  fi
  rm -f dist/SHA256SUMS dist/SHA256SUMS.sig dist/update-*.json
  if [[ -z "${MORNING_UPDATE_PRIVATE_KEY:-}" ]]; then
    echo 'MORNING_UPDATE_PRIVATE_KEY is required for sign-release' >&2
    exit 1
  fi
  if [[ -z "$VERSION" ]]; then
    echo 'MORNING_VERSION is required for sign-release' >&2
    exit 1
  fi
  if [[ -n "$PUBLIC_KEY" ]]; then
    derived_pub="$(go run ./internal/update/release public-key)"
    if [[ "$derived_pub" != "$PUBLIC_KEY" ]]; then
      echo 'MORNING_UPDATE_PUBLIC_KEY does not match MORNING_UPDATE_PRIVATE_KEY' >&2
      exit 1
    fi
  fi
  for asset in dist/morning_darwin_arm64.dmg dist/morning_darwin_arm64.tar.gz dist/morning_windows_amd64.exe dist/install.ps1; do
    if [[ ! -s "$asset" ]]; then
      echo "Missing release asset for signing: $asset" >&2
      exit 1
    fi
  done
  go run ./internal/update/release sign dist "$VERSION"
  exit 0
fi

if [[ "${1:-}" == "linux" ]]; then
  shift
  if [[ "$#" -eq 0 ]]; then set -- "$(default_linux_arch)"; fi
  targets=()
  for arch in "$@"; do targets+=("linux/$arch"); done
  build_targets "${targets[@]}"
  exit 0
fi

if [[ "${1:-}" == "windows" ]]; then
  shift
  if [[ "$#" -eq 0 ]]; then set -- amd64; fi
  targets=()
  for arch in "$@"; do targets+=("windows/$arch"); done
  build_targets "${targets[@]}"
  exit 0
fi

if [[ "${1:-}" == "release" ]]; then
  if [[ "$#" -ne 1 ]]; then
    echo 'Usage: bash scripts/build.sh release' >&2
    exit 2
  fi
  # A failed rebuild must not leave a manifest that looks ready for publication.
  rm -f dist/SHA256SUMS dist/LINUX_SHA256SUMS
  build_targets linux/amd64 linux/arm64 darwin/arm64 windows/amd64
  # Record internal Linux image binary checksums separately; GitHub Releases only ship desktop/CLI assets.
  (cd dist && shasum -a 256 linux_amd64/morning linux_arm64/morning > LINUX_SHA256SUMS)
  cp dist/windows_amd64/morning.exe dist/morning_windows_amd64.exe
  cp scripts/install.ps1 dist/install.ps1
  make_bundle "dist/darwin_arm64/morning" "dist/darwin_arm64/morning.app"
  make_tarball "dist/darwin_arm64" "dist/morning_darwin_arm64.tar.gz"
  make_dmg "dist/darwin_arm64/morning.app" "dist/morning_darwin_arm64.dmg"
  go run ./internal/update/release sign dist "$VERSION"
  exit 0
fi

OUT="${1:-bin/morning}"
build_web
HOST_OS="$(go env GOOS)"
HOST_ARCH="$(go env GOARCH)"
if [[ "$HOST_OS" == "windows" ]]; then
  prepare_windows_target "$HOST_ARCH"
fi
update_flags "$HOST_OS" "$HOST_ARCH"
build_args=(-ldflags "$TARGET_LDFLAGS")
if [[ -n "$TARGET_TAGS" ]]; then
  build_args+=(-tags "$TARGET_TAGS")
fi
CGO_ENABLED=0 go build "${build_args[@]}" -o "$OUT" ./cmd/morning
if [[ "$HOST_OS" == "windows" ]]; then
  cleanup_build_artifacts
fi
echo "Built $OUT"
if [[ "$HOST_OS" == "darwin" && "$(uname -s)" == "Darwin" ]]; then
  make_bundle "$OUT" "$(dirname "$OUT")/morning.app"
fi

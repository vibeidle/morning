#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo 'Usage: bash scripts/release-publish.sh <verify|release|image|image-stage|image-latest> <vMAJOR.MINOR.PATCH>' >&2
  exit 2
fi
KIND="$1"
TAG="$2"
case "$KIND" in verify|release|image|image-stage|image-latest) ;; *) exit 2 ;; esac
if [[ ! "$TAG" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  printf 'Invalid release tag: %s; expected vMAJOR.MINOR.PATCH (digits only, no leading zeros, suffix or build metadata)\n' "$TAG" >&2
  exit 2
fi
if [ "$KIND" = verify ]; then exit 0; fi
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if [ "$KIND" = release ]; then
  ASSETS=(dist/morning_darwin_arm64.dmg dist/morning_darwin_arm64.tar.gz dist/update-darwin-arm64.json dist/morning_windows_amd64.exe dist/install.ps1 dist/SHA256SUMS dist/SHA256SUMS.sig)
  for asset in "${ASSETS[@]}"; do
    if [[ ! -s "$asset" ]]; then echo "Missing release asset: $asset" >&2; exit 1; fi
  done
  (cd dist && shasum -a 256 -c SHA256SUMS)
  if gh release view "$TAG" > /dev/null 2>&1; then
    gh release upload "$TAG" "${ASSETS[@]}" --clobber
    gh release edit "$TAG" --prerelease=false --latest=true --draft=false
  else
    gh release create "$TAG" "${ASSETS[@]}" --verify-tag --title "$TAG" \
      --generate-notes --prerelease=false --latest=true
  fi
  exit 0
fi

IMAGE=ghcr.io/vibeidle/morning

if [ "$KIND" = image-latest ]; then
  docker buildx imagetools create -t "$IMAGE:latest" "$IMAGE:$TAG"
  exit 0
fi

for asset in dist/linux_amd64/morning dist/linux_arm64/morning; do
  if [[ ! -s "$asset" ]]; then echo "Missing image asset: $asset" >&2; exit 1; fi
done
if [ "$KIND" = image ]; then
  if [[ ! -s dist/LINUX_SHA256SUMS ]]; then echo "Missing image asset: dist/LINUX_SHA256SUMS" >&2; exit 1; fi
  (cd dist && shasum -a 256 -c LINUX_SHA256SUMS)
elif [[ -e dist/LINUX_SHA256SUMS ]]; then
  if [[ ! -s dist/LINUX_SHA256SUMS ]]; then echo "Empty image checksum file: dist/LINUX_SHA256SUMS" >&2; exit 1; fi
  (cd dist && shasum -a 256 -c LINUX_SHA256SUMS)
fi

# The CI Docker engine uses the containerd image store to load both platforms.
docker buildx build --platform linux/amd64,linux/arm64 --load --tag "$IMAGE:$TAG" .
container=""
cleanup() {
  if [ -n "$container" ]; then docker rm -f "$container"; fi
}
trap cleanup EXIT
for arch in amd64 arm64; do
  container="$(docker run -d --pull=never --platform "linux/$arch" \
    --tmpfs /data:rw,mode=0755 -e MORNING_PUBLIC_URL=http://127.0.0.1:5031 \
    -e MORNING_ADMIN_KEY=release-smoke-only-admin-key "$IMAGE:$TAG")"
  state=""
  for ((attempt = 0; attempt < 90; attempt++)); do
    state="$(docker inspect --format '{{.State.Status}} {{.State.Health.Status}}' "$container")"
    case "$state" in
      'running healthy') break ;;
      'running starting') sleep 2 ;;
      *) break ;;
    esac
  done
  if [ "$state" != 'running healthy' ]; then
    printf 'Image %s linux/%s did not become healthy: %s\n' "$TAG" "$arch" "$state" >&2
    docker logs "$container" >&2
    exit 1
  fi
  version="$(docker exec "$container" morning version)"
  case "$version" in
    "morning version $TAG "*) ;;
    *) printf 'Unexpected image version: %s\n' "$version" >&2; exit 1 ;;
  esac
  cleanup
  container=""
done

# Push the exact multi-platform image that passed both smoke tests; do not rebuild.
docker push "$IMAGE:$TAG"
if [ "$KIND" = image ]; then
  docker tag "$IMAGE:$TAG" "$IMAGE:latest"
  docker push "$IMAGE:latest"
fi

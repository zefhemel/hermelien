#!/usr/bin/env bash
# Builds release binaries with the PWA embedded (-tags embedui) and the version
# stamped in (internal/buildinfo), into dist/hermelien-<os>-<arch>, plus
# dist/checksums.txt.
#
#   scripts/build-release.sh                       # this machine's platform
#   scripts/build-release.sh linux/amd64 darwin/arm64
#
# web/dist must be built first (cd web && pnpm build); without it the embed
# fails to compile. CGO is off, so every target cross-compiles from anywhere.
set -euo pipefail

cd "$(dirname "$0")/.."

if [[ ! -f web/dist/index.html || ! -f web/dist/sw.js ]]; then
  echo "build-release: web/dist is missing or incomplete; run 'pnpm build' in web/ first" >&2
  exit 1
fi

commit="${HERMELIEN_COMMIT:-$(git rev-parse HEAD)}"
version="${commit:0:7}"
built="${HERMELIEN_BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
out="${OUT:-dist}"

targets=("$@")
if [[ ${#targets[@]} -eq 0 ]]; then
  targets=("$(go env GOOS)/$(go env GOARCH)")
fi

pkg=hermelien/internal/buildinfo
ldflags="-s -w -X ${pkg}.Version=${version} -X ${pkg}.Commit=${commit} -X ${pkg}.BuildTime=${built}"

mkdir -p "$out"
for t in "${targets[@]}"; do
  os="${t%/*}"
  arch="${t#*/}"
  bin="$out/hermelien-${os}-${arch}"
  echo "build-release: $bin ($version, $built)"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    go build -trimpath -tags embedui -ldflags "$ldflags" -o "$bin" ./cmd/hermelien
done

(
  cd "$out"
  if command -v sha256sum >/dev/null; then
    sha256sum hermelien-* >checksums.txt
  else
    shasum -a 256 hermelien-* >checksums.txt
  fi
)
echo "build-release: $out/checksums.txt"

#!/usr/bin/env bash
# Uruchamiany WEWNĄTRZ kontenera buildera (patrz Makefile).
# Zmienne: VERSION, ARCHES (domyślnie "amd64 arm64"), FORMATS (domyślnie "deb rpm").
set -euo pipefail
cd "$(dirname "$0")/.."

ARCHES=${ARCHES:-"amd64 arm64"}
FORMATS=${FORMATS:-"deb rpm"}
RAW_VERSION=${VERSION:-0.0.0-dev}

# git describe -> wersja akceptowana przez dpkg i rpm (bez myślników).
VERSION=$(printf '%s' "$RAW_VERSION" \
  | sed -E 's/^v//; s/-([0-9]+)-g([0-9a-f]+)/+\1.g\2/; s/-dirty$/.dirty/; s/-/./g')
case "$VERSION" in
  [0-9]*) ;;
  *) VERSION="0.0.0+$VERSION" ;;
esac
export VERSION
echo ">> wersja paczek: $VERSION"

if [ -z "${SKIP_TESTS:-}" ]; then
  echo ">> go vet + go test"
  go vet ./...
  go test -count=1 ./...
fi

rm -rf dist && mkdir -p dist

for arch in $ARCHES; do
  echo ">> build linux/$arch"
  mkdir -p "dist/bin/$arch"
  for cmd in podhost-agent podhost-panel; do
    GOOS=linux GOARCH=$arch go build -trimpath \
      -ldflags "-s -w -X main.version=$VERSION" \
      -o "dist/bin/$arch/$cmd" "./cmd/$cmd"
  done

  # nfpm czyta binaria ze stałej ścieżki dist/stage/
  rm -rf dist/stage && mkdir -p dist/stage
  cp "dist/bin/$arch/"* dist/stage/

  for fmt in $FORMATS; do
    echo ">> nfpm $fmt/$arch"
    GOARCH=$arch nfpm package -f packaging/nfpm.yaml -p "$fmt" -t dist/
  done
done

rm -rf dist/stage
( cd dist && sha256sum -- *.deb *.rpm 2>/dev/null > SHA256SUMS || true )

echo ">> gotowe:"
ls -1 dist/*.deb dist/*.rpm 2>/dev/null || true

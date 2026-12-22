#!/usr/bin/env bash
# Instaluje zbudowane paczki w czystych kontenerach docelowych dystrybucji.
# Uruchamiany na hoście (potrzebuje dockera); testuje paczki w natywnej
# architekturze hosta.
#
# Uwaga: Quadlet wymaga podmana >= 4.4, więc Debian 12 (podman 4.3) odpada.
set -euo pipefail
cd "$(dirname "$0")/.."
DOCKER=${DOCKER:-docker}
DEB_IMAGES=${DEB_IMAGES:-"debian:trixie ubuntu:24.04"}
RPM_IMAGES=${RPM_IMAGES:-"rockylinux:9 almalinux:9"}

run() { # <format> <image>
  echo "=== $1 @ $2"
  $DOCKER run --rm -e PKG="$1" \
    -v "$PWD/dist":/dist:ro \
    -v "$PWD/scripts/in-container-test.sh":/t.sh:ro \
    "$2" sh /t.sh
}

for i in $DEB_IMAGES; do run deb "$i"; done
for i in $RPM_IMAGES; do run rpm "$i"; done
echo "OK: wszystkie testy instalacji przeszły"

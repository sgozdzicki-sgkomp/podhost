#!/usr/bin/env bash
# Install built packages in clean containers for the target distributions.
# Run on the host (requires Docker); tests packages for the host's native
# architecture.
#
# Note: Quadlet requires Podman >= 4.4, so Debian 12 (Podman 4.3) is not supported.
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
echo "OK: all installation tests passed"

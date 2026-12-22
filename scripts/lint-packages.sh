#!/usr/bin/env bash
# Uruchamiany w kontenerze buildera: lintian dla deb, listing zawartości rpm.
set -euo pipefail
cd "$(dirname "$0")/.."
shopt -s nullglob
for f in dist/*.deb; do
  echo "== $f"
  dpkg-deb -I "$f" | sed -n '1,25p'
  dpkg-deb -c "$f"
  lintian --no-tag-display-limit --fail-on error "$f" || { echo "lintian: błędy w $f"; exit 1; }
done
for f in dist/*.rpm; do
  echo "== $f"
  rpm -qpi "$f"
  rpm -qpl "$f"
  rpm -qp --requires "$f"
done

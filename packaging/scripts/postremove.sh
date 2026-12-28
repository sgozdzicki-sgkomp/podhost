#!/bin/sh
# The "podhost" user and /var/lib/podhost are intentionally retained; customer
# data lives in their own home directories and is never removed by the package.
set -e
if [ -d /run/systemd/system ]; then
  systemctl daemon-reload || true
fi
exit 0

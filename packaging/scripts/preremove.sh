#!/bin/sh
# deb: $1=remove|upgrade|...   rpm: $1=0 (remove) / 1 (upgrade)
set -e
case "${1:-}" in
  remove|0)
    if [ -d /run/systemd/system ]; then
      systemctl disable --now podhost-panel.service podhost-agent.service || true
    fi
    ;;
esac
exit 0

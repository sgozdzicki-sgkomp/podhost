#!/bin/sh
# deb: $1=configure, $2=poprzednia wersja (pusta przy świeżej instalacji)
# rpm: $1=1 (instalacja) / 2 (aktualizacja)
set -e
fresh=0
case "${1:-}" in
  configure) [ -z "${2:-}" ] && fresh=1 ;;
  1) fresh=1 ;;
esac

if [ -d /run/systemd/system ]; then
  systemctl daemon-reload || true
  if [ "$fresh" = 1 ]; then
    systemctl enable --now podhost-agent.service podhost-panel.service || true
  else
    systemctl try-restart podhost-agent.service podhost-panel.service || true
  fi
fi
exit 0

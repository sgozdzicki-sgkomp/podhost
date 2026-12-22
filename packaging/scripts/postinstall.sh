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
if [ "$fresh" = 1 ]; then
  cat <<'MSG'

podhost zainstalowany. Panel nasłuchuje na http://127.0.0.1:8080
Aby zalogować się jako administrator, dodaj swoje konto systemowe do grupy:

    sudo usermod -aG podhost-admin TWOJ_LOGIN

i zaloguj się swoim hasłem systemowym. Zdalnie: ssh -L 8080:127.0.0.1:8080 TWOJ_LOGIN@serwer

MSG
fi
exit 0

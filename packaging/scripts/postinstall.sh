#!/bin/sh
# deb: $1=configure, $2=previous version (empty on a fresh install)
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

podhost installed. The panel is listening on http://127.0.0.1:8080
To sign in as an administrator, add your system account to the group:

    sudo usermod -aG podhost-admin TWOJ_LOGIN

Then sign in with your system password. For remote access: ssh -L 8080:127.0.0.1:8080 YOUR_LOGIN@SERVER

MSG
fi
exit 0

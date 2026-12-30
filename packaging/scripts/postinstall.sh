#!/bin/sh
# deb: $1=configure, $2=previous version (empty on a fresh install)
# rpm: $1=1 (install) / 2 (upgrade)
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

    sudo usermod -aG podhost-admin YOUR_LOGIN

Then sign in with your system password.

For a first-time installation with an interactive reverse-proxy choice,
use the release's install-podhost.sh helper before installing the package.
Direct package installs remain non-interactive. See PROXY-README.md for
manual proxy setup and public application access.

MSG
fi
exit 0

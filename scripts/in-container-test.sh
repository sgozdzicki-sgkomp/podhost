#!/bin/sh
# Run inside a target distribution container.
set -eu

case "$PKG" in
  deb)
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    arch=$(dpkg --print-architecture)
    apt-get install -y -qq /dist/podhost_*_"$arch".deb
    ;;
  rpm)
    arch=$(uname -m)
    dnf install -y -q /dist/podhost-*."$arch".rpm
    ;;
  *) echo "unknown PKG=$PKG" >&2; exit 2 ;;
esac

echo "-- checking installation"
test -x /usr/bin/podhost-panel
test -x /usr/libexec/podhost/podhost-agent
test -f /usr/lib/systemd/system/podhost-agent.service
test -f /usr/lib/systemd/system/podhost-panel.service
test -f /etc/podhost/agent.env
test -f /etc/podhost/panel.env
getent passwd podhost >/dev/null
getent group podhost >/dev/null
test -d /var/lib/podhost
podhost-panel --version
/usr/libexec/podhost/podhost-agent --version
podman --version

echo "-- removing"
case "$PKG" in
  deb) apt-get remove -y -qq podhost ;;
  rpm) dnf remove -y -q podhost ;;
esac
test ! -e /usr/bin/podhost-panel
test ! -e /usr/libexec/podhost/podhost-agent
# The system user is intentionally kept after package removal.
getent passwd podhost >/dev/null
echo "-- OK"

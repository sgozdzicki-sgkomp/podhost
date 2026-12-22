#!/bin/sh
set -e
getent group podhost >/dev/null || groupadd --system podhost
getent group podhost-admin >/dev/null || groupadd --system podhost-admin
getent passwd podhost >/dev/null || useradd --system --gid podhost \
  --home-dir /var/lib/podhost --no-create-home \
  --shell /usr/sbin/nologin --comment "Podhost panel" podhost
exit 0

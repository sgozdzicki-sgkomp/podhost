#!/bin/sh
# Użytkownik "podhost" i /var/lib/podhost zostają celowo – dane klientów
# żyją w ich własnych katalogach domowych i nigdy nie są usuwane przez paczkę.
set -e
if [ -d /run/systemd/system ]; then
  systemctl daemon-reload || true
fi
exit 0

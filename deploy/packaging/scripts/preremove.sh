#!/bin/sh
# $1: 0 when the package is erased, 1 when an upgrade removes the old one.
set -e
if [ "${1:-0}" -eq 0 ] && [ -d /run/systemd/system ]; then
  systemctl --no-reload disable --now hangar.service >/dev/null 2>&1 || :
fi
exit 0

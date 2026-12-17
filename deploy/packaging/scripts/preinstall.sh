#!/bin/sh
# The hangar system user and group, before the files owned by them land.
set -e
getent group hangar >/dev/null || groupadd --system hangar
getent passwd hangar >/dev/null ||
  useradd --system --gid hangar --home-dir /var/lib/hangar --shell /sbin/nologin \
    --comment "Hangar registry" hangar
exit 0

#!/bin/sh
# Configuration, the hangar user and /var/lib/hangar (blobs) are kept.
set -e
if [ -d /run/systemd/system ]; then
  systemctl daemon-reload >/dev/null 2>&1 || :
fi
exit 0

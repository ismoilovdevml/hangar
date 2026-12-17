#!/bin/sh
# $1: 1 on install, 2 or more on upgrade (rpm).
set -e
env_file=/etc/hangar/hangar.env

# Keys the server needs and nobody should have to invent: generated once,
# kept across upgrades (the file is %config(noreplace)).
key() { head -c "$1" /dev/urandom | base64 -w0; }
if ! grep -q '^HANGAR_SECRET_KEY=' "$env_file"; then
  printf 'HANGAR_SECRET_KEY=%s\n' "$(key 32)" >>"$env_file"
fi
if ! grep -q '^HANGAR_DOCKER_TOKEN_KEY=' "$env_file"; then
  printf 'HANGAR_DOCKER_TOKEN_KEY=%s\n' "$(key 48)" >>"$env_file"
fi

if [ -d /run/systemd/system ]; then
  systemctl daemon-reload >/dev/null 2>&1 || :
  if [ "${1:-1}" -ge 2 ]; then
    # Upgrade: restart a running service on the new binary.
    systemctl try-restart hangar.service >/dev/null 2>&1 || :
  fi
fi

if [ "${1:-1}" -eq 1 ]; then
  cat <<'MSG'
Hangar is installed. Next:
  1. Set HANGAR_DATABASE_URL (and the first admin) in /etc/hangar/hangar.env
  2. Set server.base_url in /etc/hangar/hangar.yaml
  3. systemctl enable --now hangar && curl -fsS http://127.0.0.1:8080/readyz
MSG
fi
exit 0

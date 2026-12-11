#!/usr/bin/env bash
# Back up a Hangar installation: a PostgreSQL dump first, then the blob store.
#
#   BACKUP_DIR=/srv/backups/hangar \
#   HANGAR_DATABASE_URL=postgres://hangar:...@db:5432/hangar \
#   BLOB_SOURCE=fs:/var/lib/hangar/blobs \
#     deploy/scripts/backup.sh
#
# Compose stack installed by install.sh (data directory /srv/hangar; blobs
# on the filesystem):
#
#   HANGAR_COMPOSE_FILE=/srv/hangar/compose.yaml BLOB_SOURCE=fs:/srv/hangar/blobs \
#   BACKUP_DIR=/srv/backups/hangar deploy/scripts/backup.sh
#
# Writes BACKUP_DIR/hangar-<UTC timestamp>/ with db.dump (pg_dump custom
# format), blobs/, secrets/ (when there is a secrets directory) and MANIFEST,
# and prints that path. Hangar keeps running.
#
# Why this order is consistent: blobs are content-addressed and never change.
# A blob referenced by the dump is only deleted by blob GC after it has been
# unreferenced for storage.gc.grace_period (default 48h), so copying the blobs
# after the dump, and within that period, captures every blob the dump needs.
# Extra blobs in the copy are harmless (GC removes them after a restore).
#
# Options (environment): see lib.sh for database and blob store access.
#   BACKUP_DIR       parent directory for backups (default ./backups)
#   BACKUP_KEEP      number of backups to keep; older ones are deleted (default 0 = keep all)
#   HANGAR_URL       optional; records the running Hangar version in MANIFEST
#   SECRETS_DIR      directory of key files to keep with the backup (the
#                    compose stack's secrets/, found next to HANGAR_COMPOSE_FILE
#                    when unset); security.secret_key decrypts the credentials
#                    stored in the database. "none" skips it.

set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=deploy/scripts/lib.sh
. "$here/lib.sh"

BACKUP_DIR=${BACKUP_DIR:-./backups}
BLOB_SOURCE=${BLOB_SOURCE:-none}
BACKUP_KEEP=${BACKUP_KEEP:-0}
[[ "$BACKUP_KEEP" =~ ^[0-9]+$ ]] || die "BACKUP_KEEP must be a number"

umask 077
mkdir -p "$BACKUP_DIR"
stamp=$(date -u +%Y%m%dT%H%M%SZ)
dest="$BACKUP_DIR/hangar-$stamp"
[[ -e "$dest" ]] && die "$dest already exists"
partial="$dest.partial"
rm -rf "$partial"
mkdir -p "$partial/blobs"
trap 'log "backup failed; partial files left in $partial"' ERR

previous=$(find "$BACKUP_DIR" -mindepth 1 -maxdepth 1 -type d -name 'hangar-*' ! -name '*.partial' | sort | tail -n 1)

log "dumping database ($(db_mode))"
db_dump "$partial/db.dump"
[[ -s "$partial/db.dump" ]] || die "database dump is empty"

secrets=${SECRETS_DIR:-}
if [[ -z "$secrets" && -n "${HANGAR_COMPOSE_FILE:-}" && -d "$(dirname "$HANGAR_COMPOSE_FILE")/secrets" ]]; then
	secrets=$(dirname "$HANGAR_COMPOSE_FILE")/secrets
fi
if [[ -n "$secrets" && "$secrets" != none ]]; then
	[[ -d "$secrets" ]] || die "SECRETS_DIR $secrets is not a directory"
	log "copying secrets from $secrets"
	mkdir -p "$partial/secrets"
	cp -Rp "$secrets/." "$partial/secrets/"
	chmod 700 "$partial/secrets"
else
	secrets=none
fi

log "copying blobs from $BLOB_SOURCE"
blobs_copy "$BLOB_SOURCE" "$partial/blobs" backup "${previous:+$(cd "$previous" && pwd)/blobs}"

version=unknown
if [[ -n "${HANGAR_URL:-}" ]] && command -v curl >/dev/null 2>&1; then
	version=$(curl -fsS --max-time 10 "${HANGAR_URL%/}/api/v1/system/status" |
		sed -n 's/.*"version":"\([^"]*\)".*/\1/p' | head -n 1) || version=unknown
fi
blob_count=$(find "$partial/blobs" -type f | wc -l | tr -d ' ')
cat >"$partial/MANIFEST" <<EOF
created_at=$stamp
hangar_version=${version:-unknown}
db_mode=$(db_mode)
db_dump_sha256=$(sha256 "$partial/db.dump")
blob_source=$BLOB_SOURCE
blob_files=$blob_count
secrets_source=$secrets
EOF

mv "$partial" "$dest"
trap - ERR
log "backup complete: $dest ($blob_count blob files)"

if ((BACKUP_KEEP > 0)); then
	backups=$(find "$BACKUP_DIR" -mindepth 1 -maxdepth 1 -type d -name 'hangar-*' ! -name '*.partial' | sort)
	total=$(printf '%s\n' "$backups" | grep -c .)
	printf '%s\n' "$backups" | awk -v n=$((total - BACKUP_KEEP)) 'NR <= n' | while read -r old; do
		log "removing old backup $old"
		rm -rf "$old"
	done
fi
echo "$dest"

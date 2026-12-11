#!/usr/bin/env bash
# Tests for deploy/scripts/backup.sh and restore.sh without Docker or
# PostgreSQL: a fake docker answers `compose exec postgres pg_dump` with a
# fixed dump and records what pg_restore receives. Blobs use a filesystem
# store (rsync).
#
#   bash deploy/tests/backup_test.sh

set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
pass=0 fail=0

setup() {
	T=$(mktemp -d)
	mkdir -p "$T/bin" "$T/stack/secrets" "$T/blobs/sha256/ab" "$T/backups"
	cat >"$T/bin/docker" <<'EOF'
#!/usr/bin/env bash
case "$*" in
*" exec -T postgres pg_dump "*) printf 'PGDMP-fake-dump' ;;
*" exec -T postgres pg_restore "*) cat >"$FAKE_RESTORED" ;;
*) echo "unexpected docker $*" >&2; exit 1 ;;
esac
EOF
	chmod +x "$T/bin/docker"
	: >"$T/stack/compose.yaml"
	printf 'key-one' >"$T/stack/secrets/security.secret_key"
	printf 'pg' >"$T/stack/secrets/postgres-password"
	chmod 600 "$T/stack/secrets/"*
	printf 'blob' >"$T/blobs/sha256/ab/abcd"
	export PATH="$T/bin:$PATH" FAKE_RESTORED="$T/restored.dump"
	export HANGAR_COMPOSE_FILE="$T/stack/compose.yaml" BLOB_SOURCE="fs:$T/blobs" BACKUP_DIR="$T/backups"
	unset SECRETS_DIR
}

check() {
	local name=$1
	shift
	if "$@"; then
		pass=$((pass + 1))
	else
		fail=$((fail + 1))
		echo "FAIL: $name" >&2
	fi
}

# The compose stack's secrets/ is kept with the dump and the blobs.
setup
out=$(bash "$ROOT/deploy/scripts/backup.sh" 2>"$T/backup.log")
check "backup succeeds" test -d "$out"
check "dump written" grep -q PGDMP-fake-dump "$out/db.dump"
check "blob copied" test -f "$out/blobs/sha256/ab/abcd"
check "secret key copied" cmp -s "$T/stack/secrets/security.secret_key" "$out/secrets/security.secret_key"
check "secrets kept private" test "$(stat -c %a "$out/secrets" 2>/dev/null || stat -f %Lp "$out/secrets")" = 700
check "manifest names the secrets" grep -q "^secrets_source=$T/stack/secrets$" "$out/MANIFEST"

# Restore puts back a missing key file and never replaces an existing one.
rm "$T/stack/secrets/security.secret_key"
printf 'changed' >"$T/stack/secrets/postgres-password"
check "restore succeeds" env RESTORE_YES=1 bash "$ROOT/deploy/scripts/restore.sh" "$out" 2>"$T/restore.log"
check "database restored" grep -q PGDMP-fake-dump "$T/restored.dump"
check "missing key restored" cmp -s "$out/secrets/security.secret_key" "$T/stack/secrets/security.secret_key"
check "existing file kept" grep -q changed "$T/stack/secrets/postgres-password"
check "difference reported" grep -q "postgres-password differs from the backup" "$T/restore.log"
rm -rf "$T"

# SECRETS_DIR=none leaves them out.
setup
out=$(SECRETS_DIR=none bash "$ROOT/deploy/scripts/backup.sh" 2>"$T/backup.log")
check "no secrets copied" test ! -e "$out/secrets"
check "manifest says none" grep -q '^secrets_source=none$' "$out/MANIFEST"
rm -rf "$T"

echo "backup tests: $pass passed, $fail failed"
((fail == 0))
